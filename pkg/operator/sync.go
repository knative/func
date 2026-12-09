package operator

import (
	"context"
	"fmt"
	"os"
	"time"

	v1alpha1 "github.com/functions-dev/func-operator/api/v1alpha1"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/discovery"
	restclient "k8s.io/client-go/rest"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"knative.dev/func/pkg/k8s"
)

// SyncConfig holds the parameters for creating/updating a Function CR.
type SyncConfig struct {
	FunctionName string
	Namespace    string
	RepoURL      string
	RepoRevision string
	RepoDir      string
	// If set, SyncFunctionCR creates or updates this Secret and names it in
	// the Function CR's .spec.registry.authSecretRef. If nil, it removes that
	// reference only when it names func's own Secret (k8s.RegistrySecretName).
	RegistrySecret *v1.Secret
}

// lastDeployedAnnotation holds the time func last deployed the function.
const lastDeployedAnnotation = "functions.knative.dev/last-deployed"

// ensureSecret creates or updates a Secret.
// Defaults to k8s.EnsureSecretExist; overridden in tests.
var ensureSecret = k8s.EnsureSecretExist

// SyncFunctionCR creates or updates a Function CR for the given function.
// It sets up Kubernetes clients, checks if the Function CRD exists on the
// cluster, and creates or updates the CR accordingly. It changes only the
// fields func manages, and leaves the rest of the spec, and the status, to
// the user and the operator.
func SyncFunctionCR(ctx context.Context, cfg SyncConfig) error {
	cl, disc, err := newClients()
	if err != nil {
		return err
	}
	return syncFunctionCR(ctx, cl, disc, cfg)
}

// RemoveFunctionCR deletes the Function CR of the given function, if the
// Function CRD exists on the cluster and the function has a CR.
func RemoveFunctionCR(ctx context.Context, name, namespace string) error {
	cl, disc, err := newClients()
	if err != nil {
		return err
	}
	return removeFunctionCR(ctx, cl, disc, name, namespace)
}

// newClients returns a client for Function CRs and a discovery client, to
// check that the Function CRD exists.
func newClients() (ctrlclient.Client, discovery.DiscoveryInterface, error) {
	restCfg, err := k8s.GetClientConfig().ClientConfig()
	if err != nil {
		return nil, nil, fmt.Errorf("getting kubernetes config: %w", err)
	}
	// Show API server warnings, such as fields the CRD does not know and
	// drops. Left unset, controller-runtime logs them through a logger func
	// never sets, so the warning is lost and a stack trace is printed.
	restCfg.WarningHandler = restclient.NewWarningWriter(os.Stderr, restclient.WarningWriterOptions{Deduplicate: true})

	disc, err := discovery.NewDiscoveryClientForConfig(restCfg)
	if err != nil {
		return nil, nil, fmt.Errorf("creating discovery client: %w", err)
	}

	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return nil, nil, fmt.Errorf("registering Function scheme: %w", err)
	}

	cl, err := ctrlclient.New(restCfg, ctrlclient.Options{Scheme: scheme})
	if err != nil {
		return nil, nil, fmt.Errorf("creating kubernetes client: %w", err)
	}

	return cl, disc, nil
}

func syncFunctionCR(ctx context.Context, cl ctrlclient.Client, disc discovery.DiscoveryInterface, cfg SyncConfig) error {
	hasCRD, err := hasFunctionCRD(disc)
	if err != nil {
		return fmt.Errorf("checking for Function CRD: %w", err)
	}
	if !hasCRD {
		return nil
	}

	if cfg.RepoURL == "" {
		return nil
	}

	if cfg.RegistrySecret != nil {
		if err := ensureSecret(ctx, *cfg.RegistrySecret, cfg.Namespace); err != nil {
			return fmt.Errorf("creating registry secret: %w", err)
		}
	}

	existing, err := findExistingCR(ctx, cl, cfg.FunctionName, cfg.Namespace)
	if err != nil {
		return fmt.Errorf("looking up existing Function CR: %w", err)
	}

	if existing == nil {
		fn := &v1alpha1.Function{
			ObjectMeta: metav1.ObjectMeta{Name: cfg.FunctionName, Namespace: cfg.Namespace},
		}
		setManagedFields(fn, cfg)
		if err := cl.Create(ctx, fn); err != nil {
			return fmt.Errorf("creating Function CR: %w", err)
		}
		fmt.Fprintf(os.Stderr, "Function CR %q created in namespace %q\n", cfg.FunctionName, cfg.Namespace)
		return nil
	}

	// Send only what changed, as a merge patch. It holds no resourceVersion,
	// so a write in between, such as the operator's to the status, does not
	// make it fail, and it cannot undo another field changed in between.
	base := existing.DeepCopy()
	setManagedFields(existing, cfg)
	if err := cl.Patch(ctx, existing, ctrlclient.MergeFrom(base)); err != nil {
		return fmt.Errorf("updating Function CR: %w", err)
	}
	fmt.Fprintf(os.Stderr, "Function CR %q updated in namespace %q\n", existing.Name, cfg.Namespace)
	return nil
}

// setManagedFields sets the fields of fn that func manages to what this
// deploy declares: the repository it deployed, the registry Secret when it
// has a login, and the time of the deploy. A field the deploy has no value
// for, as an empty revision, is cleared, and a value set by hand is
// overwritten. The one exception is the registry Secret reference when func
// has no login: it goes only if it names func's own Secret. A user can name a
// Secret of their own for a login func cannot put in its Secret, such as a
// --token one, and the operator needs it to push its rebuilds. Every other
// field stays as it is.
func setManagedFields(fn *v1alpha1.Function, cfg SyncConfig) {
	fn.Spec.Repository.URL = cfg.RepoURL
	fn.Spec.Repository.Revision = cfg.RepoRevision
	fn.Spec.Repository.Dir = cfg.RepoDir

	switch ref := fn.Spec.Registry.AuthSecretRef; {
	case cfg.RegistrySecret != nil:
		fn.Spec.Registry.AuthSecretRef = &v1.LocalObjectReference{Name: cfg.RegistrySecret.Name}
	case ref != nil && ref.Name == k8s.RegistrySecretName(cfg.FunctionName):
		fn.Spec.Registry.AuthSecretRef = nil
	}

	if fn.Annotations == nil {
		fn.Annotations = map[string]string{}
	}
	fn.Annotations[lastDeployedAnnotation] = time.Now().UTC().Format(time.RFC3339)
}

// removeFunctionCR deletes the CR that syncFunctionCR would update for the
// function, so it does not outlive the function.
func removeFunctionCR(ctx context.Context, cl ctrlclient.Client, disc discovery.DiscoveryInterface, name, namespace string) error {
	hasCRD, err := hasFunctionCRD(disc)
	if err != nil {
		return fmt.Errorf("checking for Function CRD: %w", err)
	}
	if !hasCRD {
		return nil
	}

	existing, err := findExistingCR(ctx, cl, name, namespace)
	if err != nil {
		return fmt.Errorf("looking up existing Function CR: %w", err)
	}
	if existing == nil {
		return nil
	}

	if err := cl.Delete(ctx, existing); ctrlclient.IgnoreNotFound(err) != nil {
		return fmt.Errorf("deleting Function CR: %w", err)
	}
	fmt.Fprintf(os.Stderr, "Function CR %q deleted from namespace %q\n", existing.Name, namespace)
	return nil
}

func hasFunctionCRD(disc discovery.DiscoveryInterface) (bool, error) {
	resources, err := disc.ServerResourcesForGroupVersion(v1alpha1.GroupVersion.String())
	if err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("querying API resources: %w", err)
	}
	for _, r := range resources.APIResources {
		if r.Kind == "Function" {
			return true, nil
		}
	}
	return false, nil
}

func findExistingCR(ctx context.Context, cl ctrlclient.Client, funcName, namespace string) (*v1alpha1.Function, error) {
	var list v1alpha1.FunctionList
	if err := cl.List(ctx, &list, ctrlclient.InNamespace(namespace)); err != nil {
		return nil, err
	}

	// Status.Name takes priority over metadata name, so we must scan the
	// full list before falling back to a metadata name match.
	var byName *v1alpha1.Function
	for i := range list.Items {
		if list.Items[i].Status.Name == funcName {
			return &list.Items[i], nil
		}
		if byName == nil && list.Items[i].Name == funcName {
			byName = &list.Items[i]
		}
	}
	return byName, nil
}
