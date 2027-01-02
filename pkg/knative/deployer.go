package knative

import (
	"bytes"
	"context"
	"encoding/json"
	stdErrors "errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/docker/cli/cli/config"
	"github.com/docker/cli/cli/config/configfile"
	"github.com/docker/cli/cli/config/credentials"
	"github.com/docker/cli/cli/config/types"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	v1 "k8s.io/client-go/kubernetes/typed/core/v1"
	clienteventingv1 "knative.dev/client/pkg/eventing/v1"
	"knative.dev/client/pkg/flags"
	servingclientlib "knative.dev/client/pkg/serving"
	clientservingv1 "knative.dev/client/pkg/serving/v1"
	"knative.dev/client/pkg/wait"
	eventingv1 "knative.dev/eventing/pkg/apis/eventing/v1"
	fnhttp "knative.dev/func/pkg/http"
	duckv1 "knative.dev/pkg/apis/duck/v1"
	"knative.dev/serving/pkg/apis/autoscaling"
	servingv1 "knative.dev/serving/pkg/apis/serving/v1"

	"knative.dev/func/pkg/deployer"
	"knative.dev/func/pkg/deployers"
	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/k8s"
)

const (
	KnativeDeployerName = deployers.Knative

	knativeTriggerManagedByAnnotation = "func.knative.dev/managed-by"
	knativeTriggerManagedByValue      = "func-knative-deployer"
)

var errPrivateRegistry = stdErrors.New("your function image is unreachable. It is possible that your docker registry is private. If so, make sure you have set up pull secrets https://knative.dev/docs/developer/serving/deploying-from-private-registry")

type DeployerOpt func(*Deployer)

type Deployer struct {
	// verbose logging enablement flag.
	verbose bool

	decorator deployer.DeployDecorator
}

func NewDeployer(opts ...DeployerOpt) *Deployer {
	d := &Deployer{}

	for _, opt := range opts {
		opt(d)
	}

	return d
}

func WithDeployerVerbose(verbose bool) DeployerOpt {
	return func(d *Deployer) {
		d.verbose = verbose
	}
}

func WithDeployerDecorator(decorator deployer.DeployDecorator) DeployerOpt {
	return func(d *Deployer) {
		d.decorator = decorator
	}
}

// Checks the status of the "user-container" for the ImagePullBackOff reason meaning that
// the container image is not reachable probably because a private registry is being used.
func (d *Deployer) isImageInPrivateRegistry(ctx context.Context, client clientservingv1.KnServingClient, f fn.Function) bool {
	ksvc, err := client.GetService(ctx, f.Name)
	if err != nil {
		return false
	}
	k8sClient, err := k8s.NewKubernetesClientset()
	if err != nil {
		return false
	}
	list, err := k8sClient.CoreV1().Pods(f.Deploy.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "serving.knative.dev/revision=" + ksvc.Status.LatestCreatedRevisionName + ",serving.knative.dev/service=" + f.Name,
		FieldSelector: "status.phase=Pending",
	})
	if err != nil {
		return false
	}
	if len(list.Items) != 1 {
		return false
	}

	for _, cont := range list.Items[0].Status.ContainerStatuses {
		if cont.Name == "user-container" {
			return cont.State.Waiting != nil && cont.State.Waiting.Reason == "ImagePullBackOff"
		}
	}
	return false
}

func onClusterFix(f fn.Function) fn.Function {
	// This only exists because of a bootstrapping problem with On-Cluster
	// builds:  It appears that, when sending a function to be built on-cluster
	// the target namespace is not being transmitted in the pipeline
	// configuration.  We should figure out how to transmit this information
	// to the pipeline run for initial builds.  This is a new problem because
	// earlier versions of this logic relied entirely on the current
	// kubernetes context.
	if f.Namespace == "" && f.Deploy.Namespace == "" {
		f.Namespace, _ = k8s.GetDefaultNamespace()
	}
	return f
}

func (d *Deployer) Deploy(ctx context.Context, f fn.Function) (fn.DeploymentResult, error) {
	f = onClusterFix(f)

	// Kafka is consumed by the runtime sidecar, which is injected by the raw
	// (Kubernetes) and keda deployers; the in-process path that once let any
	// deployer run a Kafka function is retired. The knative deployer does not
	// (yet) inject the sidecar, so reject run.kafka here rather than silently
	// deploy a function that never receives records. Injecting the sidecar
	// into the Knative Service is tracked as separate work.
	//
	// The remediation notes undeploy-first because an already-deployed function
	// cannot change its deployer in place: Client.Deploy's switch gate refuses
	// that and expects the function to be deleted first.
	if f.Run.Kafka != nil {
		return fn.DeploymentResult{}, fmt.Errorf("run.kafka is not supported on the knative deployer; the Kafka runtime sidecar is injected only by the raw and keda deployers. Set deployer: keda with a kafka trigger under scale.keda.triggers, which scales on consumer lag (without one, keda scales on HTTP traffic), or deployer: raw, and redeploy; if this function is already deployed, undeploy it first (func delete), since the deployer cannot be changed in place")
	}

	// Choosing f.Namespace vs f.Deploy.Namespace:
	// This is minimal logic currently required of all deployer impls.
	// If f.Namespace is defined, this is the (possibly new) target
	// namespace.  Otherwise use the last deployed namespace.  Error if
	// neither are set.  The logic which arbitrates between current k8s context,
	// flags, environment variables and global defaults to determine the
	// effective namespace is not logic for the deployer implementation, which
	// should have a minimum of logic.  In this case limited to "new ns or
	// existing namespace?
	namespace := f.Namespace
	if namespace == "" {
		namespace = f.Deploy.Namespace
	}
	if namespace == "" {
		return fn.DeploymentResult{}, fmt.Errorf("deployer requires either a target namespace or that the function be already deployed")
	}

	// Choosing an image to deploy:
	// If the service has not been deployed before, but there exists a
	// build image, this build image should be used for the deploy.
	// TODO: test/consider the case where it HAS been deployed, and the
	// build image has been updated /since/ deployment:  do we need a
	// timestamp? Incrementation?
	if f.Deploy.Image == "" {
		f.Deploy.Image = f.Build.Image
	}

	// Clients
	client, err := NewServingClient(namespace)
	if err != nil {
		return fn.DeploymentResult{}, wrapDeployerClientError(err)
	}
	eventingClient, err := NewEventingClient(namespace)
	if err != nil {
		return fn.DeploymentResult{}, wrapDeployerClientError(err)
	}
	// check if 'dapr-system' namespace exists
	daprInstalled := false
	k8sClient, err := k8s.NewKubernetesClientset()
	if err != nil {
		return fn.DeploymentResult{}, wrapDeployerClientError(err)
	}
	_, err = k8sClient.CoreV1().Namespaces().Get(ctx, "dapr-system", metav1.GetOptions{})
	if err == nil {
		daprInstalled = true
	}

	t := fnhttp.NewRoundTripper(fnhttp.WithOpenShiftServiceCA(), fnhttp.WithInsecureSkipVerify(f.RegistryInsecure))
	defer func(t fnhttp.RoundTripCloser) {
		_ = t.Close()
	}(t)
	if err = checkPullPermissions(ctx, k8sClient.CoreV1(), t, f.Deploy.Image, namespace, f.Deploy.ImagePullSecret, f.RegistryInsecure); err != nil {
		msg := fmt.Sprintf("warning: error while checking pull secrets: %v", err)
		switch {
		case stdErrors.Is(err, errPullSecretNotFound):
			msg = `warning: pull secrets not detected, the cluster **may** fail to pull the image
consider using the --image-pull-secret flag, or setting up pull secrets manually:
  $ func deploy --image-pull-secret <SECRET_NAME>
  or:
  $ kubectl create secret docker-registry sample-secret --docker-server <REG> --docker-username <UNAME> --docker-password <PWD>
  $ kubectl patch serviceaccount default -p '{"imagePullSecrets": [{"name": "sample-secret"}]}'`
		case stdErrors.Is(err, errOnlyIncorrectPullSecretFound):
			msg = `warning: pull secrets found, but they seem invalid (possibly expired)`
		}
		_, _ = fmt.Fprintln(os.Stderr, msg)
	}

	var outBuff k8s.SynchronizedBuffer
	var out io.Writer = &outBuff

	if d.verbose {
		out = os.Stderr
	}
	since := time.Now()
	deployCtx, cancelDeploy := context.WithCancel(ctx)
	logsDone := make(chan struct{})
	go func() {
		defer close(logsDone)
		_ = GetKServiceLogs(deployCtx, LogsOptions{
			Name:      f.Name,
			Namespace: namespace,
			Image:     f.Deploy.Image,
			Since:     &since,
			Follow:    true,
		}, out)
	}()
	// Stop the log follower before Deploy returns. Cancel first: Follow blocks
	// until the context is done, and waiting without cancelling would deadlock.
	defer func() {
		cancelDeploy()
		<-logsDone
	}()

	previousService, err := client.GetService(ctx, f.Name)
	if err != nil {
		if wrappedErr := wrapK8sConnectionError(err); wrappedErr != nil {
			return fn.DeploymentResult{}, wrappedErr
		}
		if errors.IsNotFound(err) {

			referencedSecrets := sets.New[string]()
			referencedConfigMaps := sets.New[string]()
			referencedPVCs := sets.New[string]()

			service, err := generateNewService(f, d.decorator, daprInstalled, &referencedSecrets, &referencedConfigMaps, &referencedPVCs)
			if err != nil {
				err = fmt.Errorf("knative deployer failed to generate the Knative Service: %v", err)
				return fn.DeploymentResult{}, err
			}

			err = k8s.CheckResourcesArePresent(ctx, namespace, &referencedSecrets, &referencedConfigMaps, &referencedPVCs, f.Deploy.ServiceAccountName, f.Deploy.ImagePullSecret)
			if err != nil {
				err = fmt.Errorf("knative deployer failed to generate the Knative Service: %v", err)
				return fn.DeploymentResult{}, err
			}

			err = client.CreateService(ctx, service)
			if err != nil {
				err = fmt.Errorf("knative deployer failed to deploy the Knative Service: %v", err)
				return fn.DeploymentResult{}, err
			}

			if d.verbose {
				fmt.Println("Waiting for Knative Service to become ready")
			}
			waitForService := func(ctx context.Context) error {
				err, _ := client.WaitForService(ctx, f.Name,
					clientservingv1.WaitConfig{Timeout: k8s.DefaultWaitingTimeout, ErrorWindow: k8s.DefaultErrorWindowTimeout},
					wait.NoopMessageCallback())
				return err
			}
			isPrivateRegistry := func(ctx context.Context) bool {
				return d.isImageInPrivateRegistry(ctx, client, f)
			}

			err = waitForReadyOrPrivateRegistry(deployCtx, waitForService, isPrivateRegistry, 5*time.Second)
			if err != nil {
				if stdErrors.Is(err, errPrivateRegistry) {
					return fn.DeploymentResult{}, err
				}
				err = fmt.Errorf("knative deployer failed to wait for the Knative Service to become ready: %v", err)
				if !d.verbose {
					fmt.Fprintln(os.Stderr, "\nService output:")
					_, _ = io.Copy(os.Stderr, &outBuff)
					fmt.Fprintln(os.Stderr)
				}
				return fn.DeploymentResult{}, err
			}

			route, err := client.GetRoute(ctx, f.Name)
			if err != nil {
				err = fmt.Errorf("knative deployer failed to get the Route: %v", err)
				return fn.DeploymentResult{}, err
			}

			err = createTriggers(ctx, f, client, eventingClient, namespace)
			if err != nil {
				return fn.DeploymentResult{}, err
			}

			if d.verbose {
				fmt.Printf("Function deployed in namespace %q at URL:\n%s\n", namespace, route.Status.URL.String())
			}
			return fn.DeploymentResult{
				Status:    fn.Deployed,
				URL:       route.Status.URL.String(),
				Namespace: namespace,
				Deployer:  KnativeDeployerName,
			}, nil

		} else {
			err = fmt.Errorf("knative deployer failed to get the Knative Service: %v", err)
			return fn.DeploymentResult{}, err
		}
	} else {
		// Update the existing Service
		referencedSecrets := sets.New[string]()
		referencedConfigMaps := sets.New[string]()
		referencedPVCs := sets.New[string]()

		newEnv, newEnvFrom, err := k8s.ProcessEnvs(f.Run.Envs, &referencedSecrets, &referencedConfigMaps)
		if err != nil {
			return fn.DeploymentResult{}, err
		}

		newVolumes, newVolumeMounts, err := k8s.ProcessVolumes(f.Run.Volumes, &referencedSecrets, &referencedConfigMaps, &referencedPVCs)
		if err != nil {
			return fn.DeploymentResult{}, err
		}

		err = k8s.CheckResourcesArePresent(ctx, namespace, &referencedSecrets, &referencedConfigMaps, &referencedPVCs, f.Deploy.ServiceAccountName, f.Deploy.ImagePullSecret)
		if err != nil {
			err = fmt.Errorf("knative deployer failed to update the Knative Service: %v", err)
			return fn.DeploymentResult{}, err
		}

		_, err = client.UpdateServiceWithRetry(ctx, f.Name, updateService(f, previousService, newEnv, newEnvFrom, newVolumes, newVolumeMounts, d.decorator, daprInstalled), 3)
		if err != nil {
			err = fmt.Errorf("knative deployer failed to update the Knative Service: %v", err)
			return fn.DeploymentResult{}, err
		}

		err, _ = client.WaitForService(ctx, f.Name,
			clientservingv1.WaitConfig{Timeout: k8s.DefaultWaitingTimeout, ErrorWindow: k8s.DefaultErrorWindowTimeout},
			wait.NoopMessageCallback())
		if err != nil {
			if !d.verbose {
				fmt.Fprintln(os.Stderr, "\nService output:")
				_, _ = io.Copy(os.Stderr, &outBuff)
				fmt.Fprintln(os.Stderr)
			}
			return fn.DeploymentResult{}, err
		}

		route, err := client.GetRoute(ctx, f.Name)
		if err != nil {
			err = fmt.Errorf("knative deployer failed to get the Route: %v", err)
			return fn.DeploymentResult{}, err
		}

		err = createTriggers(ctx, f, client, eventingClient, namespace)
		if err != nil {
			return fn.DeploymentResult{}, err
		}

		return fn.DeploymentResult{
			Status:    fn.Updated,
			URL:       route.Status.URL.String(),
			Namespace: namespace,
			Deployer:  KnativeDeployerName,
		}, nil
	}
}

func createTriggers(ctx context.Context, f fn.Function, client clientservingv1.KnServingClient, eventingClient clienteventingv1.KnEventingClient, namespace string) error {
	ksvc, err := client.GetService(ctx, f.Name)
	if err != nil {
		err = fmt.Errorf("knative deployer failed to get the Service for Trigger: %v", err)
		return err
	}

	fmt.Fprintf(os.Stderr, "🎯 Creating Triggers on the cluster\n")

	desiredTriggers := make(map[string]*eventingv1.Trigger, len(f.Deploy.Subscriptions))
	for i, sub := range f.Deploy.Subscriptions {
		trigger := newKnativeTrigger(ksvc, sub, i)
		desiredTriggers[trigger.Name] = trigger
	}

	err = syncKnativeTriggers(ctx, eventingClient, ksvc, desiredTriggers)
	return ignoreTriggerSyncForbidden(err, len(f.Deploy.Subscriptions) > 0, namespace)
}

// ignoreTriggerSyncForbidden lets a function with no subscriptions deploy
// when the caller cannot list triggers. The on-cluster deploy account is
// often only knative-serving-namespaced-admin, and listing triggers is
// unconditional so that removing the last subscription can delete orphans.
// A function that declares subscriptions still fails closed.
func ignoreTriggerSyncForbidden(err error, hasSubscriptions bool, namespace string) error {
	if err == nil || hasSubscriptions || !errors.IsForbidden(err) {
		return err
	}
	fmt.Fprintf(os.Stderr, "Warning: cannot sync eventing triggers (permission denied) - skipping; "+
		"grant access to triggers.eventing.knative.dev in namespace %q to manage function subscriptions; "+
		"if you are not using func subscriptions, you can safely ignore this message\n", namespace)
	return nil
}

func newKnativeTrigger(ksvc *servingv1.Service, sub fn.KnativeSubscription, index int) *eventingv1.Trigger {
	attributes := make(map[string]string)
	for key, value := range sub.Filters {
		attributes[key] = value
	}

	return &eventingv1.Trigger{
		ObjectMeta: metav1.ObjectMeta{
			Name: knativeTriggerName(ksvc.GetName(), index),
			Annotations: map[string]string{
				knativeTriggerManagedByAnnotation: knativeTriggerManagedByValue,
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: ksvc.APIVersion,
					Kind:       ksvc.Kind,
					Name:       ksvc.GetName(),
					UID:        ksvc.GetUID(),
				},
			},
		},
		Spec: eventingv1.TriggerSpec{
			Broker: sub.Source,
			Subscriber: duckv1.Destination{
				Ref: &duckv1.KReference{
					APIVersion: ksvc.APIVersion,
					Kind:       ksvc.Kind,
					Name:       ksvc.GetName(),
				},
			},
			Filter: &eventingv1.TriggerFilter{
				Attributes: attributes,
			},
		},
	}
}

func syncKnativeTriggers(ctx context.Context, eventingClient clienteventingv1.KnEventingClient, ksvc *servingv1.Service, desiredTriggers map[string]*eventingv1.Trigger) error {
	existingTriggers, err := eventingClient.ListTriggers(ctx)
	if err != nil {
		if errors.IsNotFound(err) || isEventingUnavailable(err) {
			return nil
		}
		return fmt.Errorf("knative deployer failed to list triggers for cleanup: %w", err)
	}
	if existingTriggers == nil {
		return nil
	}

	// list → delete (stale and broker-changed) → create missing → update changed.
	// A broker change cannot be an update: Eventing v0.51.0
	// Trigger.CheckImmutableFields rejects spec.broker. Create does not
	// ignore AlreadyExists. A broker reconciler can still hold the name
	// with a finalizer, and swallowing 409 reports success while the
	// trigger then finishes terminating and disappears.
	owned := make(map[string]eventingv1.Trigger, len(existingTriggers.Items))
	for _, trigger := range existingTriggers.Items {
		if isOwnedKnativeTrigger(trigger, ksvc) {
			owned[trigger.Name] = trigger
		}
	}

	replaced := make(map[string]struct{})
	for name, trigger := range owned {
		desiredTrigger, ok := desiredTriggers[name]
		if !ok {
			fmt.Fprintf(os.Stderr, "Deleting stale trigger: %s\n", name)
			if err := deleteKnativeTrigger(ctx, eventingClient, name); err != nil {
				return err
			}
			delete(owned, name)
			continue
		}
		if trigger.Spec.Broker != desiredTrigger.Spec.Broker {
			fmt.Fprintf(os.Stderr, "Replacing trigger %s: spec.broker is immutable\n", name)
			if err := deleteKnativeTrigger(ctx, eventingClient, name); err != nil {
				return err
			}
			delete(owned, name)
			replaced[name] = struct{}{}
		}
	}

	for name, desiredTrigger := range desiredTriggers {
		if _, stillThere := owned[name]; stillThere {
			continue
		}
		if _, wasReplaced := replaced[name]; wasReplaced {
			if err := waitTriggerGone(ctx, eventingClient, name); err != nil {
				return err
			}
		}
		if err := eventingClient.CreateTrigger(ctx, desiredTrigger); err != nil {
			return fmt.Errorf("knative deployer failed to create trigger %s: %w", name, err)
		}
	}

	for name, trigger := range owned {
		desiredTrigger := desiredTriggers[name]
		if !triggerNeedsUpdate(trigger, desiredTrigger, ksvc) {
			continue
		}
		if err := eventingClient.UpdateTrigger(ctx, applyOwnedTriggerFields(trigger, desiredTrigger)); err != nil {
			return fmt.Errorf("knative deployer failed to update trigger %s: %w", name, err)
		}
	}
	return nil
}

func isEventingUnavailable(err error) bool {
	return strings.HasPrefix(err.Error(), "no or newer Knative Eventing API found on the backend")
}

func knativeTriggerName(serviceName string, index int) string {
	return fmt.Sprintf("%s-function-trigger-%d", serviceName, index)
}

// isKnativeFunctionTriggerName reports whether name is exactly the
// index-based trigger this deployer creates for serviceName. A prefix
// match is not enough: the trigger for a function named
// "foo-function-trigger-extra" starts with "foo-function-trigger-".
func isKnativeFunctionTriggerName(serviceName, name string) bool {
	if serviceName == "" {
		return false
	}
	rest, ok := strings.CutPrefix(name, serviceName+"-function-trigger-")
	if !ok || rest == "" {
		return false
	}
	// %d never writes leading zeros, so "01" is not one of ours.
	if len(rest) > 1 && rest[0] == '0' {
		return false
	}
	for _, r := range rest {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// isOwnedKnativeTrigger reports whether this deployer may update or
// delete the trigger. The managed-by annotation is the same on every
// function's triggers, so it is not ownership by itself, and an empty
// Service UID must not match every owner ref.
func isOwnedKnativeTrigger(trigger eventingv1.Trigger, ksvc *servingv1.Service) bool {
	if ksvc == nil || !isKnativeFunctionTriggerName(ksvc.GetName(), trigger.Name) {
		return false
	}
	// Another Service already owns this object. Leave it alone even
	// when the name and annotation look like ours.
	if hasOtherServiceOwner(trigger, ksvc) {
		return false
	}
	if serviceOwnerNameMatches(trigger, ksvc) {
		return true
	}
	return trigger.Annotations[knativeTriggerManagedByAnnotation] == knativeTriggerManagedByValue
}

// serviceOwnerNameMatches reports whether an owner ref names this
// Knative Service. The UID may differ after the Service is recreated,
// so this is ownership, not "the ref is current". An empty UID on
// either side is not a match.
func serviceOwnerNameMatches(trigger eventingv1.Trigger, ksvc *servingv1.Service) bool {
	if ksvc.GetName() == "" || ksvc.GetUID() == "" {
		return false
	}
	for _, owner := range trigger.OwnerReferences {
		if owner.APIVersion == ksvc.APIVersion && owner.Kind == ksvc.Kind &&
			owner.Name == ksvc.GetName() && owner.UID != "" {
			return true
		}
	}
	return false
}

func hasOtherServiceOwner(trigger eventingv1.Trigger, ksvc *servingv1.Service) bool {
	for _, owner := range trigger.OwnerReferences {
		if owner.APIVersion != ksvc.APIVersion || owner.Kind != ksvc.Kind {
			continue
		}
		if owner.Name != ksvc.GetName() {
			return true
		}
	}
	return false
}

// ownerRefUIDCurrent reports whether an owner ref points at this
// Service's current UID. A recreated Service still matches
// serviceOwnerNameMatches and needs an update to refresh the UID.
func ownerRefUIDCurrent(trigger eventingv1.Trigger, ksvc *servingv1.Service) bool {
	if ksvc.GetUID() == "" {
		return false
	}
	for _, owner := range trigger.OwnerReferences {
		if owner.APIVersion == ksvc.APIVersion && owner.Kind == ksvc.Kind &&
			owner.Name == ksvc.GetName() && owner.UID == ksvc.GetUID() {
			return true
		}
	}
	return false
}

func deleteKnativeTrigger(ctx context.Context, eventingClient clienteventingv1.KnEventingClient, name string) error {
	if err := eventingClient.DeleteTrigger(ctx, name); err != nil && !errors.IsNotFound(err) {
		return fmt.Errorf("knative deployer failed to delete stale trigger %s: %w", name, err)
	}
	return nil
}

// waitTriggerGone polls until name is gone. A broker reconciler can
// hold a finalizer, so the object stays Terminating and a create of
// the same name returns AlreadyExists. That error is not ignored.
func waitTriggerGone(ctx context.Context, eventingClient clienteventingv1.KnEventingClient, name string) error {
	deadline := time.NewTimer(k8s.DefaultWaitingTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		_, err := eventingClient.GetTrigger(ctx, name)
		if errors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("knative deployer failed to get trigger %s after delete: %w", name, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("knative deployer timed out waiting for trigger %s to be deleted", name)
		case <-ticker.C:
		}
	}
}

// applyOwnedTriggerFields copies only the fields this deployer writes
// onto the existing object. Broker is left alone (it is immutable).
// Server-defaulted Delivery and subscriber Ref.Namespace stay.
func applyOwnedTriggerFields(existing eventingv1.Trigger, desired *eventingv1.Trigger) *eventingv1.Trigger {
	updated := existing.DeepCopy()
	if updated.Annotations == nil {
		updated.Annotations = map[string]string{}
	}
	updated.Annotations[knativeTriggerManagedByAnnotation] = knativeTriggerManagedByValue
	updated.OwnerReferences = desired.OwnerReferences
	setOwnedFilter(updated, desired)
	setOwnedSubscriberRef(updated, desired)
	return updated
}

func setOwnedFilter(updated *eventingv1.Trigger, desired *eventingv1.Trigger) {
	var attributes map[string]string
	if desired.Spec.Filter != nil && len(desired.Spec.Filter.Attributes) > 0 {
		attributes = make(map[string]string, len(desired.Spec.Filter.Attributes))
		for key, value := range desired.Spec.Filter.Attributes {
			attributes[key] = value
		}
	}
	if len(attributes) == 0 {
		if updated.Spec.Filter != nil {
			updated.Spec.Filter.Attributes = nil
		}
		return
	}
	if updated.Spec.Filter == nil {
		updated.Spec.Filter = &eventingv1.TriggerFilter{}
	}
	updated.Spec.Filter.Attributes = attributes
}

func setOwnedSubscriberRef(updated *eventingv1.Trigger, desired *eventingv1.Trigger) {
	want := desired.Spec.Subscriber.Ref
	if want == nil {
		return
	}
	if updated.Spec.Subscriber.Ref == nil {
		updated.Spec.Subscriber.Ref = &duckv1.KReference{}
	}
	ref := updated.Spec.Subscriber.Ref
	ref.APIVersion = want.APIVersion
	ref.Kind = want.Kind
	ref.Name = want.Name
}

// triggerNeedsUpdate reports whether an in-place update is required.
// Only the fields this deployer writes are compared. The API server
// defaults others (subscriber.ref.namespace, delivery), and a full
// Spec deep-equal would update every trigger on every deploy.
func triggerNeedsUpdate(existing eventingv1.Trigger, desired *eventingv1.Trigger, ksvc *servingv1.Service) bool {
	return knativeTriggerSpecDrift(existing, desired) ||
		existing.Annotations[knativeTriggerManagedByAnnotation] != knativeTriggerManagedByValue ||
		!ownerRefUIDCurrent(existing, ksvc)
}

func knativeTriggerSpecDrift(existing eventingv1.Trigger, desired *eventingv1.Trigger) bool {
	if existing.Spec.Broker != desired.Spec.Broker {
		return true
	}
	if !ownedSubscriberEqual(existing.Spec.Subscriber, desired.Spec.Subscriber) {
		return true
	}
	return !filterAttributesEqual(existing.Spec.Filter, desired.Spec.Filter)
}

func ownedSubscriberEqual(existing, desired duckv1.Destination) bool {
	got, want := existing.Ref, desired.Ref
	if want == nil {
		return got == nil
	}
	if got == nil {
		return false
	}
	return got.APIVersion == want.APIVersion && got.Kind == want.Kind && got.Name == want.Name
}

func filterAttributesEqual(existing, desired *eventingv1.TriggerFilter) bool {
	var got, want map[string]string
	if existing != nil {
		got = existing.Attributes
	}
	if desired != nil {
		want = desired.Attributes
	}
	if len(got) == 0 && len(want) == 0 {
		return true
	}
	if len(got) != len(want) {
		return false
	}
	for key, value := range got {
		if want[key] != value {
			return false
		}
	}
	return true
}

func generateNewService(f fn.Function, decorator deployer.DeployDecorator, daprInstalled bool, referencedSecrets, referencedConfigMaps, referencedPVCs *sets.Set[string]) (*servingv1.Service, error) {
	container := corev1.Container{
		Image: f.Deploy.Image,
	}

	k8s.SetSecurityContext(&container)
	k8s.SetHealthEndpoints(f, &container)

	newEnv, newEnvFrom, err := k8s.ProcessEnvs(f.Run.Envs, referencedSecrets, referencedConfigMaps)
	if err != nil {
		return nil, err
	}
	container.Env = newEnv
	container.EnvFrom = newEnvFrom

	newVolumes, newVolumeMounts, err := k8s.ProcessVolumes(f.Run.Volumes, referencedSecrets, referencedConfigMaps, referencedPVCs)
	if err != nil {
		return nil, err
	}
	container.VolumeMounts = newVolumeMounts

	labels, err := deployer.GenerateCommonLabels(f, decorator)
	if err != nil {
		return nil, err
	}

	annotations := generateServiceAnnotations(f, decorator, nil, daprInstalled)

	// we need to create a separate map for Annotations specified in a Revision,
	// in case we will need to specify autoscaling annotations -> these could be only in a Revision not in a Service
	revisionAnnotations := make(map[string]string)
	for k, v := range annotations {
		revisionAnnotations[k] = v
	}

	service := &servingv1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:        f.Name,
			Labels:      labels,
			Annotations: annotations,
		},
		Spec: servingv1.ServiceSpec{
			ConfigurationSpec: servingv1.ConfigurationSpec{
				Template: servingv1.RevisionTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{
						Labels:      labels,
						Annotations: revisionAnnotations,
					},
					Spec: servingv1.RevisionSpec{
						PodSpec: corev1.PodSpec{
							Containers: []corev1.Container{
								container,
							},
							ServiceAccountName: f.Deploy.ServiceAccountName,
							ImagePullSecrets:   k8s.ImagePullSecrets(f.Deploy.ImagePullSecret),
							Volumes:            newVolumes,
						},
					},
				},
			},
		},
	}

	err = setServiceOptions(&service.Spec.Template, f.Scale, f.Deploy.Options)
	if err != nil {
		return service, err
	}

	return service, nil
}

// generateServiceAnnotations creates a final map of service annotations.
// It uses the common annotation generator and adds Knative-specific annotations.
func generateServiceAnnotations(f fn.Function, d deployer.DeployDecorator, previousService *servingv1.Service, daprInstalled bool) (aa map[string]string) {
	// Start with common annotations (includes Dapr, user annotations, and decorator)
	aa = deployer.GenerateCommonAnnotations(f, d, daprInstalled, KnativeDeployerName)

	// Set correct creator if we are updating a function (Knative-specific)
	// This annotation is immutable and must be preserved when updating
	if previousService != nil {
		knativeCreatorAnnotation := "serving.knative.dev/creator"
		if val, ok := previousService.Annotations[knativeCreatorAnnotation]; ok {
			aa[knativeCreatorAnnotation] = val
		}
	}

	return
}

func updateService(f fn.Function, previousService *servingv1.Service, newEnv []corev1.EnvVar, newEnvFrom []corev1.EnvFromSource, newVolumes []corev1.Volume, newVolumeMounts []corev1.VolumeMount, decorator deployer.DeployDecorator, daprInstalled bool) func(service *servingv1.Service) (*servingv1.Service, error) {
	return func(service *servingv1.Service) (*servingv1.Service, error) {
		// Removing the name so the k8s server can fill it in with generated name,
		// this prevents conflicts in Revision name when updating the KService from multiple places.
		service.Spec.Template.Name = ""

		annotations := generateServiceAnnotations(f, decorator, previousService, daprInstalled)

		// we need to create a separate map for Annotations specified in a Revision,
		// in case we will need to specify autoscaling annotations -> these could be only in a Revision not in a Service
		revisionAnnotations := make(map[string]string)
		for k, v := range annotations {
			revisionAnnotations[k] = v
		}

		service.Annotations = annotations
		service.Spec.Template.Annotations = revisionAnnotations

		// I hate that we have to do this. Users should not see these values.
		// It is an implementation detail. These health endpoints should not be
		// a part of func.yaml since the user can only mess things up by changing
		// them. Ultimately, this information is determined by the language pack.
		// Which is another reason to consider having a global config to store
		// some metadata which is fairly static. For example, a .config/func/global.yaml
		// file could contain information about all known language packs. As new
		// language packs are discovered through use of the --repository flag when
		// creating a function, this information could be extracted from
		// language-pack.yaml for each template and written to the local global
		// config. At runtime this configuration file could be consulted. I don't
		// know what this would mean for developers using the func library directly.
		cp := &service.Spec.Template.Spec.Containers[0]
		k8s.SetHealthEndpoints(f, cp)

		err := setServiceOptions(&service.Spec.Template, f.Scale, f.Deploy.Options)
		if err != nil {
			return service, err
		}

		labels, err := deployer.GenerateCommonLabels(f, decorator)
		if err != nil {
			return nil, err
		}

		service.Labels = labels
		service.Spec.Template.Labels = labels

		err = flags.UpdateImage(&service.Spec.Template.Spec.PodSpec, f.Deploy.Image)
		if err != nil {
			return service, err
		}

		cp.Env = newEnv
		cp.EnvFrom = newEnvFrom
		cp.VolumeMounts = newVolumeMounts
		service.Spec.Template.Spec.Volumes = newVolumes
		service.Spec.Template.Spec.ServiceAccountName = f.Deploy.ServiceAccountName
		service.Spec.Template.Spec.ImagePullSecrets = k8s.ImagePullSecrets(f.Deploy.ImagePullSecret)
		return service, nil
	}
}

// setServiceOptions sets annotations on Service Revision Template or in the Service Spec
// from values specified in function configuration options and scale config.
func setServiceOptions(template *servingv1.RevisionTemplateSpec, scale *fn.ScaleOptions, options fn.Options) error {
	toRemove := []string{}
	toUpdate := map[string]string{}

	if scale != nil {
		if scale.Min != nil {
			toUpdate[autoscaling.MinScaleAnnotationKey] = fmt.Sprintf("%d", *scale.Min)
		} else {
			toRemove = append(toRemove, autoscaling.MinScaleAnnotationKey)
		}

		if scale.Max != nil {
			toUpdate[autoscaling.MaxScaleAnnotationKey] = fmt.Sprintf("%d", *scale.Max)
		} else {
			toRemove = append(toRemove, autoscaling.MaxScaleAnnotationKey)
		}

		var metric *string
		var target *float64
		var utilization *float64
		if scale.KPA != nil {
			metric = scale.KPA.Metric
			target = scale.KPA.Target
			utilization = scale.KPA.Utilization
		}

		if metric != nil {
			toUpdate[autoscaling.MetricAnnotationKey] = *metric
		} else {
			toRemove = append(toRemove, autoscaling.MetricAnnotationKey)
		}

		if target != nil {
			toUpdate[autoscaling.TargetAnnotationKey] = strconv.FormatFloat(*target, 'f', -1, 64)
		} else {
			toRemove = append(toRemove, autoscaling.TargetAnnotationKey)
		}

		if utilization != nil {
			toUpdate[autoscaling.TargetUtilizationPercentageKey] = strconv.FormatFloat(*utilization, 'f', -1, 64)
		} else {
			toRemove = append(toRemove, autoscaling.TargetUtilizationPercentageKey)
		}

	}

	// in the container always set Requests/Limits & Concurrency values based on the contents of config
	template.Spec.Containers[0].Resources.Requests = nil
	template.Spec.Containers[0].Resources.Limits = nil
	template.Spec.ContainerConcurrency = nil

	if options.Resources != nil {
		if options.Resources.Requests != nil {
			template.Spec.Containers[0].Resources.Requests = corev1.ResourceList{}

			if options.Resources.Requests.CPU != nil {
				value, err := resource.ParseQuantity(*options.Resources.Requests.CPU)
				if err != nil {
					return err
				}
				template.Spec.Containers[0].Resources.Requests[corev1.ResourceCPU] = value
			}

			if options.Resources.Requests.Memory != nil {
				value, err := resource.ParseQuantity(*options.Resources.Requests.Memory)
				if err != nil {
					return err
				}
				template.Spec.Containers[0].Resources.Requests[corev1.ResourceMemory] = value
			}
		}

		if options.Resources.Limits != nil {
			template.Spec.Containers[0].Resources.Limits = corev1.ResourceList{}

			if options.Resources.Limits.CPU != nil {
				value, err := resource.ParseQuantity(*options.Resources.Limits.CPU)
				if err != nil {
					return err
				}
				template.Spec.Containers[0].Resources.Limits[corev1.ResourceCPU] = value
			}

			if options.Resources.Limits.Memory != nil {
				value, err := resource.ParseQuantity(*options.Resources.Limits.Memory)
				if err != nil {
					return err
				}
				template.Spec.Containers[0].Resources.Limits[corev1.ResourceMemory] = value
			}

			if options.Resources.Limits.Concurrency != nil {
				template.Spec.ContainerConcurrency = options.Resources.Limits.Concurrency
			}
		}
	}

	return servingclientlib.UpdateRevisionTemplateAnnotations(template, toUpdate, toRemove)
}

func UsesKnativeDeployer(annotations map[string]string) bool {
	deployer, ok := annotations[deployer.DeployerNameAnnotation]

	// annotation is not set (which defines for backwards compatibility the knative deployer)
	// or the deployer is set explicitly to the knative deployer
	return !ok || deployer == KnativeDeployerName
}

func checkPullPermissions(ctx context.Context, core v1.CoreV1Interface, trans http.RoundTripper, img, ns, imagePullSecret string, insecure bool) error {
	var nameOpts []name.Option
	if insecure {
		nameOpts = append(nameOpts, name.Insecure)
	}
	ref, err := name.ParseReference(img, nameOpts...)
	if err != nil {
		return fmt.Errorf("failed to parse image %q: %w", img, err)
	}

	// first we try anonymous access
	_, err = remote.Head(ref, remote.WithContext(ctx), remote.WithTransport(trans), remote.WithAuth(authn.Anonymous))
	if err == nil {
		return nil // image is public
	}
	if !isUnauthorized(err) {
		return err
	}

	var incorrectCredentialsFound bool

	// check function-level image pull secret first
	if imagePullSecret != "" {
		sc, err := core.Secrets(ns).Get(ctx, imagePullSecret, metav1.GetOptions{})
		if err == nil {
			cf, err := secretToConfigFile(sc)
			if err == nil {
				_, err = remote.Head(ref,
					remote.WithContext(ctx),
					remote.WithTransport(trans),
					remote.WithAuthFromKeychain(configFileKeychain{cf: cf}),
				)
				if err == nil {
					return nil
				}
				if !isUnauthorized(err) && !stdErrors.Is(err, errPullSecretNotFound) {
					return err
				}
				incorrectCredentialsFound = true
			}
		}
	}

	// fall back to default ServiceAccount's image pull secrets
	sa, err := core.ServiceAccounts(ns).Get(ctx, "default", metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("failed to get default ServiceAccount: %w", err)
	}
	for _, secret := range sa.ImagePullSecrets {
		sc, err := core.Secrets(ns).Get(ctx, secret.Name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("failed to get secret: %w", err)
		}

		cf, err := secretToConfigFile(sc)
		if err != nil {
			return err
		}

		_, err = remote.Head(ref,
			remote.WithContext(ctx),
			remote.WithTransport(trans),
			remote.WithAuthFromKeychain(configFileKeychain{cf: cf}),
		)

		if err == nil {
			return nil // found credentials
		}
		if stdErrors.Is(err, errPullSecretNotFound) {
			continue
		}
		if !isUnauthorized(err) {
			return err
		}
		incorrectCredentialsFound = true
	}

	if incorrectCredentialsFound {
		return errOnlyIncorrectPullSecretFound
	}

	return errPullSecretNotFound
}

func secretToConfigFile(sc *corev1.Secret) (*configfile.ConfigFile, error) {
	var cf *configfile.ConfigFile
	switch sc.Type {
	case corev1.SecretTypeDockerConfigJson:
		var err error
		cf, err = config.LoadFromReader(bytes.NewReader(sc.Data[corev1.DockerConfigJsonKey]))
		if err != nil {
			return nil, fmt.Errorf("cannot load config: %w", err)
		}
	case corev1.SecretTypeDockercfg:
		cf = &configfile.ConfigFile{}
		if err := json.Unmarshal(sc.Data[corev1.DockerConfigKey], &cf.AuthConfigs); err != nil {
			return nil, fmt.Errorf("cannot unmarshal config: %w", err)
		}
	default:
		return &configfile.ConfigFile{}, nil
	}
	canonicalizeDockerHubAuth(cf)
	return cf, nil
}

// canonicalizeDockerHubAuth copies a Docker Hub entry that a pull secret
// stores under another spelling, such as "docker.io" or
// "https://index.docker.io", to authn.DefaultAuthKey
// ("https://index.docker.io/v1/"). Since v29.5, docker/cli looks up Docker
// Hub only under that key; older versions also matched the other spellings
// by hostname. Entries without credentials are skipped. An entry already
// under authn.DefaultAuthKey wins. Otherwise an "index.docker.io" host goes
// before a "docker.io" host, and keys with the same host go in sorted order.
func canonicalizeDockerHubAuth(cf *configfile.ConfigFile) {
	auths := cf.GetAuthConfigs()
	if hasCredentials(auths[authn.DefaultAuthKey]) {
		return
	}
	keys := slices.Sorted(maps.Keys(auths))
	for _, host := range []string{name.DefaultRegistry, "docker.io"} {
		for _, key := range keys {
			if credentials.ConvertToHostname(key) == host && hasCredentials(auths[key]) {
				auths[authn.DefaultAuthKey] = auths[key]
				return
			}
		}
	}
}

// hasCredentials reports whether ac holds a username, password or token.
// ServerAddress does not count: config.LoadFromReader sets it on every
// entry, even an empty one.
func hasCredentials(ac types.AuthConfig) bool {
	return ac.Username != "" || ac.Password != "" || ac.Auth != "" ||
		ac.IdentityToken != "" || ac.RegistryToken != ""
}

type configFileKeychain struct {
	cf *configfile.ConfigFile
}

func (k configFileKeychain) Resolve(target authn.Resource) (authn.Authenticator, error) {
	var err error

	// Following piece of code is mostly copied form the defaultKeychain from the go-containerregistry library
	var cfg types.AuthConfig
	keys := []string{
		target.String(),
		target.RegistryStr(),
	}
	if target.RegistryStr() == name.DefaultRegistry {
		keys = append(keys, "docker.io")
	}
	for _, key := range keys {

		cfg, err = k.cf.GetAuthConfig(key)
		if err != nil {
			return nil, err
		}
		if hasCredentials(cfg) {
			break
		}
	}
	if !hasCredentials(cfg) {
		return nil, errPullSecretNotFound
	}
	return authn.FromConfig(authn.AuthConfig{
		Username:      cfg.Username,
		Password:      cfg.Password,
		Auth:          cfg.Auth,
		IdentityToken: cfg.IdentityToken,
		RegistryToken: cfg.RegistryToken,
	}), nil
}

var errOnlyIncorrectPullSecretFound = stdErrors.New("only incorrect pull secrets found")
var errPullSecretNotFound = stdErrors.New("pull secret not found")

func isUnauthorized(err error) bool {
	var transportErr *transport.Error
	if stdErrors.As(err, &transportErr) && (transportErr.StatusCode == 401 || transportErr.StatusCode == 403) {
		return true
	}
	return false
}

// wrapDeployerClientError wraps Kubernetes client creation errors with typed errors
func wrapDeployerClientError(err error) error {
	if err == nil {
		return nil
	}

	errMsg := err.Error()

	// Missing kubeconfig file
	if strings.Contains(errMsg, "kubeconfig file does not exist at path") {
		return fmt.Errorf("%w: %v", fn.ErrInvalidKubeconfig, err)
	}

	// Empty config or cluster not accessible
	if strings.Contains(errMsg, "no configuration has been provided") ||
		strings.Contains(errMsg, "invalid configuration") {
		return fmt.Errorf("%w: %v", fn.ErrClusterNotAccessible, err)
	}

	return err
}

// wrapK8sConnectionError wraps connection errors during API calls
func wrapK8sConnectionError(err error) error {
	if err == nil {
		return nil
	}

	errMsg := err.Error()

	// Connection errors (refused, timeout, certificate issues)
	if strings.Contains(errMsg, "connection refused") ||
		strings.Contains(errMsg, "dial tcp") ||
		strings.Contains(errMsg, "i/o timeout") ||
		strings.Contains(errMsg, "x509:") {
		return fmt.Errorf("%w: %v", fn.ErrClusterNotAccessible, err)
	}

	return nil
}

// waitForReadyOrPrivateRegistry handles polling for a private registry image pull error
// or successfully waiting for the service to become ready.
func waitForReadyOrPrivateRegistry(
	ctx context.Context,
	waitForService func(context.Context) error,
	isPrivateRegistry func(context.Context) bool,
	pollInterval time.Duration,
) error {
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	cherr := make(chan error, 1)
	waitDone := make(chan struct{})
	go func() {
		defer close(waitDone)
		cherr <- waitForService(waitCtx)
	}()

	var err error
loop:
	for {
		select {
		case <-ctx.Done():
			err = ctx.Err()
			break loop
		case err = <-cherr:
			break loop
		case <-ticker.C:
			if isPrivateRegistry(waitCtx) {
				err = errPrivateRegistry
				break loop
			}
		}
	}
	// Cancel before joining. Otherwise a WaitForService that blocks on
	// waitCtx never closes waitDone, and this wait deadlocks.
	cancel()
	<-waitDone
	return err
}
