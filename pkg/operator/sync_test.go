package operator

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	fakediscovery "k8s.io/client-go/discovery/fake"
	fakeclientset "k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1alpha1 "github.com/functions-dev/func-operator/api/v1alpha1"
)

func newScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(s)
	return s
}

func fakeDiscoveryWithCRD() *fakediscovery.FakeDiscovery {
	cs := fakeclientset.NewSimpleClientset()
	fd := cs.Discovery().(*fakediscovery.FakeDiscovery)
	fd.Resources = []*metav1.APIResourceList{
		{
			GroupVersion: v1alpha1.GroupVersion.String(),
			APIResources: []metav1.APIResource{
				{Name: "functions", Kind: "Function"},
			},
		},
	}
	return fd
}

func fakeDiscoveryWithoutCRD() *fakediscovery.FakeDiscovery {
	cs := fakeclientset.NewSimpleClientset()
	return cs.Discovery().(*fakediscovery.FakeDiscovery)
}

func TestSyncFunctionCR_CreateNew(t *testing.T) {
	scheme := newScheme()
	cl := fake.NewClientBuilder().WithScheme(scheme).Build()
	disc := fakeDiscoveryWithCRD()

	cfg := SyncConfig{
		FunctionName: "my-func",
		Namespace:    "default",
		RepoURL:      "https://github.com/alice/my-func.git",
		RepoRevision: "main",
		RepoDir:      ".",
	}

	err := syncFunctionCR(context.Background(), cl, disc, cfg)
	if err != nil {
		t.Fatal(err)
	}

	var fn v1alpha1.Function
	err = cl.Get(context.Background(), ctrlclient.ObjectKey{
		Name:      "my-func",
		Namespace: "default",
	}, &fn)
	if err != nil {
		t.Fatalf("expected Function CR to be created: %v", err)
	}
	if fn.Spec.Repository.URL != "https://github.com/alice/my-func.git" {
		t.Fatalf("expected repo URL, got %q", fn.Spec.Repository.URL)
	}
	if fn.Spec.Repository.Revision != "main" {
		t.Fatalf("expected revision 'main', got %q", fn.Spec.Repository.Revision)
	}
	if fn.Spec.Repository.Dir != "." {
		t.Fatalf("expected dir '.', got %q", fn.Spec.Repository.Dir)
	}
}

func TestSyncFunctionCR_UpdateExistingByMetadataName(t *testing.T) {
	scheme := newScheme()
	existing := &v1alpha1.Function{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "my-func",
			Namespace: "default",
		},
		Spec: v1alpha1.FunctionSpec{
			Repository: v1alpha1.FunctionSpecRepository{
				URL:      "https://github.com/old/repo.git",
				Revision: "old-branch",
			},
		},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existing).Build()
	disc := fakeDiscoveryWithCRD()

	cfg := SyncConfig{
		FunctionName: "my-func",
		Namespace:    "default",
		RepoURL:      "https://github.com/alice/my-func.git",
		RepoRevision: "main",
		RepoDir:      "subfolder",
	}

	err := syncFunctionCR(context.Background(), cl, disc, cfg)
	if err != nil {
		t.Fatal(err)
	}

	var fn v1alpha1.Function
	err = cl.Get(context.Background(), ctrlclient.ObjectKey{
		Name:      "my-func",
		Namespace: "default",
	}, &fn)
	if err != nil {
		t.Fatal(err)
	}
	ts, ok := fn.Annotations["functions.knative.dev/last-deployed"]
	if !ok {
		t.Fatal("expected last-deployed annotation to be set")
	}
	if _, err := time.Parse(time.RFC3339, ts); err != nil {
		t.Fatalf("expected valid RFC3339 timestamp, got %q: %v", ts, err)
	}
	if fn.Spec.Repository.URL != "https://github.com/alice/my-func.git" {
		t.Fatalf("expected spec to be updated, but URL was %q", fn.Spec.Repository.URL)
	}
	if fn.Spec.Repository.Revision != "main" {
		t.Fatalf("expected revision to be updated, but got %q", fn.Spec.Repository.Revision)
	}
}

func TestSyncFunctionCR_UpdateExistingByStatusName(t *testing.T) {
	scheme := newScheme()
	existing := &v1alpha1.Function{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "different-cr-name",
			Namespace: "default",
		},
		Spec: v1alpha1.FunctionSpec{
			Repository: v1alpha1.FunctionSpecRepository{
				URL: "https://github.com/old/repo.git",
			},
		},
		Status: v1alpha1.FunctionStatus{
			Name: "my-func",
		},
	}
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(existing).
		WithStatusSubresource(existing).
		Build()
	disc := fakeDiscoveryWithCRD()

	cfg := SyncConfig{
		FunctionName: "my-func",
		Namespace:    "default",
		RepoURL:      "https://github.com/alice/my-func.git",
		RepoRevision: "main",
		RepoDir:      ".",
	}

	err := syncFunctionCR(context.Background(), cl, disc, cfg)
	if err != nil {
		t.Fatal(err)
	}

	var fn v1alpha1.Function
	err = cl.Get(context.Background(), ctrlclient.ObjectKey{
		Name:      "different-cr-name",
		Namespace: "default",
	}, &fn)
	if err != nil {
		t.Fatal(err)
	}
	ts, ok := fn.Annotations["functions.knative.dev/last-deployed"]
	if !ok {
		t.Fatal("expected last-deployed annotation to be set")
	}
	if _, err := time.Parse(time.RFC3339, ts); err != nil {
		t.Fatalf("expected valid RFC3339 timestamp, got %q: %v", ts, err)
	}
}

func TestSyncFunctionCR_NoCRD_SkipSilently(t *testing.T) {
	scheme := newScheme()
	cl := fake.NewClientBuilder().WithScheme(scheme).Build()
	disc := fakeDiscoveryWithoutCRD()

	cfg := SyncConfig{
		FunctionName: "my-func",
		Namespace:    "default",
		RepoURL:      "https://github.com/alice/my-func.git",
		RepoRevision: "main",
		RepoDir:      ".",
	}

	err := syncFunctionCR(context.Background(), cl, disc, cfg)
	if err != nil {
		t.Fatalf("expected no error when CRD missing, got: %v", err)
	}
}

func TestSyncFunctionCR_WithRegistrySecret(t *testing.T) {
	var ensured []v1.Secret
	original := ensureSecret
	ensureSecret = func(_ context.Context, secret v1.Secret, _ string) error {
		ensured = append(ensured, secret)
		return nil
	}
	t.Cleanup(func() { ensureSecret = original })

	scheme := newScheme()
	cl := fake.NewClientBuilder().WithScheme(scheme).Build()
	disc := fakeDiscoveryWithCRD()

	secret := v1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "my-func-registry-auth"},
		Type:       v1.SecretTypeDockerConfigJson,
		Data:       map[string][]byte{v1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
	}
	cfg := SyncConfig{
		FunctionName:   "my-func",
		Namespace:      "default",
		RepoURL:        "https://github.com/alice/my-func.git",
		RepoRevision:   "main",
		RepoDir:        ".",
		RegistrySecret: &secret,
	}

	err := syncFunctionCR(context.Background(), cl, disc, cfg)
	if err != nil {
		t.Fatal(err)
	}

	if len(ensured) != 1 || !equality.Semantic.DeepEqual(ensured[0], secret) {
		t.Fatalf("expected the registry secret to be ensured as given, got %+v", ensured)
	}

	var fn v1alpha1.Function
	err = cl.Get(context.Background(), ctrlclient.ObjectKey{
		Name:      "my-func",
		Namespace: "default",
	}, &fn)
	if err != nil {
		t.Fatalf("expected Function CR to be created: %v", err)
	}
	if fn.Spec.Registry.AuthSecretRef == nil {
		t.Fatal("expected registry authSecretRef to be set")
	}
	if fn.Spec.Registry.AuthSecretRef.Name != "my-func-registry-auth" {
		t.Fatalf("expected secret name 'my-func-registry-auth', got %q", fn.Spec.Registry.AuthSecretRef.Name)
	}
}

func getFunction(t *testing.T, cl ctrlclient.Client, name string) v1alpha1.Function {
	t.Helper()
	var fn v1alpha1.Function
	if err := cl.Get(t.Context(), ctrlclient.ObjectKey{Name: name, Namespace: "default"}, &fn); err != nil {
		t.Fatal(err)
	}
	return fn
}

// TestSyncFunctionCR_KeepsFieldsFuncDoesNotManage ensures an update changes
// only the fields func manages: the repository url, revision and dir, the
// registry Secret, and its annotation. The fields the user set, and the
// status the operator set, stay.
func TestSyncFunctionCR_KeepsFieldsFuncDoesNotManage(t *testing.T) {
	existing := &v1alpha1.Function{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "my-func",
			Namespace: "default",
			Annotations: map[string]string{
				"note":                 "kept",
				lastDeployedAnnotation: "2020-01-01T00:00:00Z",
			},
		},
		Spec: v1alpha1.FunctionSpec{
			Repository: v1alpha1.FunctionSpecRepository{
				URL:           "https://github.com/old/repo.git",
				Revision:      "dev",
				Dir:           "old",
				AuthSecretRef: &v1.LocalObjectReference{Name: "git-auth"},
			},
			Registry: v1alpha1.FunctionSpecRegistry{
				AuthSecretRef: &v1.LocalObjectReference{Name: "user-registry-auth"},
			},
			AutoUpdateMiddleware: ptr.To(false),
		},
		Status: v1alpha1.FunctionStatus{Name: "my-func"},
	}
	cl := fake.NewClientBuilder().
		WithScheme(newScheme()).
		WithObjects(existing).
		WithStatusSubresource(existing).
		Build()

	for _, revision := range []string{"main", ""} {
		err := syncFunctionCR(t.Context(), cl, fakeDiscoveryWithCRD(), SyncConfig{
			FunctionName: "my-func",
			Namespace:    "default",
			RepoURL:      "https://github.com/alice/my-func.git",
			RepoRevision: revision,
			RepoDir:      "fn",
		})
		if err != nil {
			t.Fatal(err)
		}

		fn := getFunction(t, cl, "my-func")
		want := v1alpha1.FunctionSpec{
			Repository: v1alpha1.FunctionSpecRepository{
				URL:           "https://github.com/alice/my-func.git",
				Revision:      revision,
				Dir:           "fn",
				AuthSecretRef: &v1.LocalObjectReference{Name: "git-auth"},
			},
			// With no login, a registry Secret the user named stays.
			Registry: v1alpha1.FunctionSpecRegistry{
				AuthSecretRef: &v1.LocalObjectReference{Name: "user-registry-auth"},
			},
			AutoUpdateMiddleware: ptr.To(false),
		}
		if !equality.Semantic.DeepEqual(fn.Spec, want) {
			t.Errorf("revision %q: got spec %+v, want %+v", revision, fn.Spec, want)
		}
		if fn.Annotations["note"] != "kept" {
			t.Errorf("revision %q: expected the user's annotation to stay, got %v", revision, fn.Annotations)
		}
		if ts := fn.Annotations[lastDeployedAnnotation]; ts == "2020-01-01T00:00:00Z" {
			t.Errorf("revision %q: expected the last-deployed annotation to change, got %q", revision, ts)
		}
		if fn.Status.Name != "my-func" {
			t.Errorf("revision %q: expected the status to stay, got %+v", revision, fn.Status)
		}
	}
}

// TestSyncFunctionCR_ManagesRegistrySecret ensures a sync with a login names
// func's registry Secret, whoever set the reference, and one without a login
// removes only a reference to func's own Secret.
func TestSyncFunctionCR_ManagesRegistrySecret(t *testing.T) {
	original := ensureSecret
	ensureSecret = func(context.Context, v1.Secret, string) error { return nil }
	t.Cleanup(func() { ensureSecret = original })

	funcSecret := &v1.LocalObjectReference{Name: "my-func-registry-auth"}
	userSecret := &v1.LocalObjectReference{Name: "user-registry-auth"}
	tests := []struct {
		name     string
		existing *v1.LocalObjectReference
		login    bool
		want     *v1.LocalObjectReference
	}{
		{name: "login sets func's Secret", existing: nil, login: true, want: funcSecret},
		{name: "login replaces one set by hand", existing: userSecret, login: true, want: funcSecret},
		{name: "no login removes func's Secret", existing: funcSecret, login: false, want: nil},
		{name: "no login keeps one set by hand", existing: userSecret, login: false, want: userSecret},
		{name: "no login with none sets none", existing: nil, login: false, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			existing := &v1alpha1.Function{
				ObjectMeta: metav1.ObjectMeta{Name: "my-func", Namespace: "default"},
				Spec: v1alpha1.FunctionSpec{
					Repository: v1alpha1.FunctionSpecRepository{URL: "https://github.com/alice/my-func.git"},
					Registry:   v1alpha1.FunctionSpecRegistry{AuthSecretRef: tt.existing},
				},
			}
			cl := fake.NewClientBuilder().WithScheme(newScheme()).WithObjects(existing).Build()

			cfg := SyncConfig{
				FunctionName: "my-func",
				Namespace:    "default",
				RepoURL:      "https://github.com/alice/my-func.git",
				RepoDir:      ".",
			}
			if tt.login {
				cfg.RegistrySecret = &v1.Secret{ObjectMeta: metav1.ObjectMeta{Name: funcSecret.Name}}
			}
			if err := syncFunctionCR(t.Context(), cl, fakeDiscoveryWithCRD(), cfg); err != nil {
				t.Fatal(err)
			}

			if got := getFunction(t, cl, "my-func").Spec.Registry.AuthSecretRef; !equality.Semantic.DeepEqual(got, tt.want) {
				t.Errorf("got registry Secret %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestSyncFunctionCR_OperatorWritesInBetween ensures an update succeeds when
// the operator writes the CR's status after the sync read it.
func TestSyncFunctionCR_OperatorWritesInBetween(t *testing.T) {
	existing := &v1alpha1.Function{
		ObjectMeta: metav1.ObjectMeta{Name: "my-func", Namespace: "default"},
		Spec: v1alpha1.FunctionSpec{
			Repository: v1alpha1.FunctionSpecRepository{URL: "https://github.com/old/repo.git"},
		},
	}
	cl := fake.NewClientBuilder().
		WithScheme(newScheme()).
		WithObjects(existing).
		WithStatusSubresource(existing).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
				operator := &v1alpha1.Function{}
				if err := c.Get(ctx, ctrlclient.ObjectKeyFromObject(obj), operator); err != nil {
					return err
				}
				operator.Status.Name = "my-func"
				if err := c.Status().Update(ctx, operator); err != nil {
					return err
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		}).
		Build()

	err := syncFunctionCR(t.Context(), cl, fakeDiscoveryWithCRD(), SyncConfig{
		FunctionName: "my-func",
		Namespace:    "default",
		RepoURL:      "https://github.com/alice/my-func.git",
		RepoRevision: "main",
		RepoDir:      ".",
	})
	if err != nil {
		t.Fatal(err)
	}

	fn := getFunction(t, cl, "my-func")
	if fn.Spec.Repository.URL != "https://github.com/alice/my-func.git" {
		t.Errorf("expected the repository url to be updated, got %q", fn.Spec.Repository.URL)
	}
	if fn.Status.Name != "my-func" {
		t.Errorf("expected the operator's status to stay, got %+v", fn.Status)
	}
}

func TestSyncFunctionCR_NoRepoURL_SkipsWithMessage(t *testing.T) {
	scheme := newScheme()
	cl := fake.NewClientBuilder().WithScheme(scheme).Build()
	disc := fakeDiscoveryWithCRD()

	cfg := SyncConfig{
		FunctionName: "my-func",
		Namespace:    "default",
		RepoURL:      "",
		RepoRevision: "main",
		RepoDir:      ".",
	}

	err := syncFunctionCR(context.Background(), cl, disc, cfg)
	if err != nil {
		t.Fatalf("expected no error when repo URL empty, got: %v", err)
	}

	// Verify no CR was created
	var list v1alpha1.FunctionList
	if err := cl.List(context.Background(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 0 {
		t.Fatalf("expected no Function CRs, got %d", len(list.Items))
	}
}

// TestSyncFunctionCR_PrintsServerWarnings ensures a warning the API server
// returns for the CR, such as a field the cluster's CRD drops, is printed to
// stderr rather than lost.
func TestSyncFunctionCR_PrintsServerWarnings(t *testing.T) {
	const warning = `unknown field "spec.repository.branch"`
	gv := v1alpha1.GroupVersion.String()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api":
			_ = json.NewEncoder(w).Encode(metav1.APIVersions{})
		case r.URL.Path == "/apis":
			version := metav1.GroupVersionForDiscovery{GroupVersion: gv, Version: v1alpha1.GroupVersion.Version}
			_ = json.NewEncoder(w).Encode(metav1.APIGroupList{Groups: []metav1.APIGroup{{
				Name:             v1alpha1.GroupVersion.Group,
				Versions:         []metav1.GroupVersionForDiscovery{version},
				PreferredVersion: version,
			}}})
		case r.URL.Path == "/apis/"+gv:
			_ = json.NewEncoder(w).Encode(metav1.APIResourceList{
				GroupVersion: gv,
				APIResources: []metav1.APIResource{{Name: "functions", Kind: "Function", Namespaced: true}},
			})
		case r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"apiVersion":"`+gv+`","kind":"FunctionList","items":[]}`)
		case r.Method == http.MethodPost:
			w.Header().Set("Warning", "299 - "+strconv.Quote(warning))
			w.WriteHeader(http.StatusCreated)
			_, _ = io.Copy(w, r.Body)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	err := os.WriteFile(kubeconfig, []byte(`apiVersion: v1
kind: Config
clusters:
- name: test
  cluster:
    server: `+srv.URL+`
contexts:
- name: test
  context:
    cluster: test
current-context: test
`), 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", kubeconfig)

	old := os.Stderr
	r, w, _ := os.Pipe()
	os.Stderr = w

	err = SyncFunctionCR(context.Background(), SyncConfig{
		FunctionName: "my-func",
		Namespace:    "default",
		RepoURL:      "https://github.com/alice/my-func.git",
		RepoRevision: "main",
		RepoDir:      ".",
	})

	w.Close()
	os.Stderr = old
	if err != nil {
		t.Fatal(err)
	}

	output, _ := io.ReadAll(r)
	if !strings.Contains(string(output), "Warning: "+warning) {
		t.Fatalf("expected server warning on stderr, got:\n%s", output)
	}
}

func TestRemoveFunctionCR_DeletesFunctionCR(t *testing.T) {
	tests := []struct {
		name     string
		existing *v1alpha1.Function
	}{
		{
			name: "by metadata name",
			existing: &v1alpha1.Function{
				ObjectMeta: metav1.ObjectMeta{Name: "my-func", Namespace: "default"},
			},
		},
		{
			name: "by status name",
			existing: &v1alpha1.Function{
				ObjectMeta: metav1.ObjectMeta{Name: "different-cr-name", Namespace: "default"},
				Status:     v1alpha1.FunctionStatus{Name: "my-func"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			other := &v1alpha1.Function{
				ObjectMeta: metav1.ObjectMeta{Name: "other-func", Namespace: "default"},
			}
			cl := fake.NewClientBuilder().
				WithScheme(newScheme()).
				WithObjects(tt.existing, other).
				WithStatusSubresource(tt.existing).
				Build()

			err := removeFunctionCR(context.Background(), cl, fakeDiscoveryWithCRD(), "my-func", "default")
			if err != nil {
				t.Fatal(err)
			}

			err = cl.Get(context.Background(), ctrlclient.ObjectKeyFromObject(tt.existing), &v1alpha1.Function{})
			if !apierrors.IsNotFound(err) {
				t.Fatalf("expected the Function CR to be deleted, got: %v", err)
			}
			err = cl.Get(context.Background(), ctrlclient.ObjectKeyFromObject(other), &v1alpha1.Function{})
			if err != nil {
				t.Fatalf("expected the CR of another function to stay: %v", err)
			}
		})
	}
}

func TestRemoveFunctionCR_NoCR(t *testing.T) {
	cl := fake.NewClientBuilder().WithScheme(newScheme()).Build()

	err := removeFunctionCR(context.Background(), cl, fakeDiscoveryWithCRD(), "my-func", "default")
	if err != nil {
		t.Fatalf("expected no error when the function has no CR, got: %v", err)
	}
}

func TestRemoveFunctionCR_NoCRD_SkipSilently(t *testing.T) {
	existing := &v1alpha1.Function{
		ObjectMeta: metav1.ObjectMeta{Name: "my-func", Namespace: "default"},
	}
	cl := fake.NewClientBuilder().WithScheme(newScheme()).WithObjects(existing).Build()

	err := removeFunctionCR(context.Background(), cl, fakeDiscoveryWithoutCRD(), "my-func", "default")
	if err != nil {
		t.Fatalf("expected no error when CRD missing, got: %v", err)
	}
	err = cl.Get(context.Background(), ctrlclient.ObjectKeyFromObject(existing), &v1alpha1.Function{})
	if err != nil {
		t.Fatalf("expected the CR to be left alone when CRD missing: %v", err)
	}
}
