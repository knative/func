package k8s

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	fn "knative.dev/func/pkg/functions"
)

// Messages the precheck gives for each missing subsystem.
const (
	servingMissing   = "Knative Serving is not installed on the cluster"
	eventingMissing  = "Knative Eventing is not installed on the cluster"
	kedaMissing      = "KEDA is not installed on the cluster"
	httpAddOnMissing = "the KEDA HTTP add-on is not installed on the cluster"
)

// fakeCluster is a cluster which serves the given subsystems and has the
// given brokers in namespace "ns".
func fakeCluster(t *testing.T, subsystems []subsystem, brokers ...string) (*fakediscovery.FakeDiscovery, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	disc := &fakediscovery.FakeDiscovery{Fake: &clienttesting.Fake{}}
	for _, s := range subsystems {
		list := &metav1.APIResourceList{GroupVersion: s.groupVersion}
		for _, r := range s.resources {
			list.APIResources = append(list.APIResources, metav1.APIResource{Name: r, Namespaced: true})
		}
		disc.Resources = append(disc.Resources, list)
	}
	var objs []runtime.Object
	for _, name := range brokers {
		b := &unstructured.Unstructured{}
		b.SetAPIVersion("eventing.knative.dev/v1")
		b.SetKind("Broker")
		b.SetNamespace("ns")
		b.SetName(name)
		objs = append(objs, b)
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{brokerGVR: "BrokerList"}, objs...)
	return disc, dyn
}

func subscribed(brokers ...string) fn.Function {
	f := fn.Function{Name: "f"}
	for _, b := range brokers {
		f.Deploy.Subscriptions = append(f.Deploy.Subscriptions, fn.KnativeSubscription{Source: b})
	}
	return f
}

func kedaTriggers(f fn.Function, types ...string) fn.Function {
	f.Scale = &fn.ScaleOptions{KEDA: &fn.KEDAScaleOptions{}}
	for _, t := range types {
		f.Scale.KEDA.Triggers = append(f.Scale.KEDA.Triggers, fn.KEDATrigger{Type: t})
	}
	return f
}

// TestPrechecker_Check ensures each deploy is checked for the subsystems it
// needs, passes when the cluster has them, and fails with a message naming
// what to install when it does not.
func TestPrechecker_Check(t *testing.T) {
	all := []subsystem{knativeServing, knativeEventing, kedaCore, kedaHTTPAddOn}

	tests := []struct {
		name     string
		f        fn.Function
		deployer string
		served   []subsystem
		brokers  []string
		wantErrs []string // substrings; none means the check passes
	}{
		// knative: Knative Serving
		{name: "knative with Serving", deployer: "knative", served: []subsystem{knativeServing}},
		{name: "knative without Serving", deployer: "knative", served: []subsystem{knativeEventing, kedaCore, kedaHTTPAddOn},
			wantErrs: []string{servingMissing, "serving.knative.dev/v1 services", "Install Knative Serving"}},
		{name: "knative with Serving's group but not its services", deployer: "knative",
			served:   []subsystem{{groupVersion: "serving.knative.dev/v1", resources: []string{"routes"}}},
			wantErrs: []string{servingMissing}},

		// raw: nothing
		{name: "raw on a bare cluster", deployer: "raw"},

		// keda: KEDA, and the HTTP add-on for an http trigger
		{name: "keda http (default trigger) with KEDA and the add-on", deployer: "keda", served: []subsystem{kedaCore, kedaHTTPAddOn}},
		{name: "keda http (default trigger) without the add-on", deployer: "keda", served: []subsystem{kedaCore},
			wantErrs: []string{httpAddOnMissing, "http.keda.sh/v1alpha1 httpscaledobjects", "Install the KEDA HTTP add-on"}},
		{name: "keda http (explicit trigger) without the add-on", f: kedaTriggers(fn.Function{}, "http"), deployer: "keda", served: []subsystem{kedaCore},
			wantErrs: []string{httpAddOnMissing}},
		{name: "keda http with only scale.kpa, so the default trigger", f: fn.Function{Scale: &fn.ScaleOptions{KPA: &fn.KPAScaleOptions{}}},
			deployer: "keda", served: []subsystem{kedaCore}, wantErrs: []string{httpAddOnMissing}},
		{name: "keda without KEDA or the add-on", deployer: "keda", served: []subsystem{knativeServing},
			wantErrs: []string{kedaMissing, "keda.sh/v1alpha1 scaledobjects", "Install KEDA", httpAddOnMissing}},
		{name: "keda kafka with KEDA, no add-on needed", f: kedaTriggers(fn.Function{}, "kafka"), deployer: "keda", served: []subsystem{kedaCore}},
		{name: "keda kafka without KEDA", f: kedaTriggers(fn.Function{}, "kafka"), deployer: "keda", served: []subsystem{kedaHTTPAddOn},
			wantErrs: []string{kedaMissing}},

		// subscriptions: Knative Eventing, and the brokers
		{name: "subscription with Eventing and its broker", f: subscribed("default"), deployer: "raw",
			served: []subsystem{knativeEventing}, brokers: []string{"default"}},
		{name: "subscription without Eventing", f: subscribed("default"), deployer: "raw",
			wantErrs: []string{eventingMissing, "eventing.knative.dev/v1 brokers or triggers", "Install Knative Eventing"}},
		{name: "subscription with Eventing's group but not its triggers", f: subscribed("default"), deployer: "raw",
			served:   []subsystem{{groupVersion: "eventing.knative.dev/v1", resources: []string{"brokers"}}},
			brokers:  []string{"default"},
			wantErrs: []string{eventingMissing, "eventing.knative.dev/v1 triggers."}},
		{name: "subscription to a missing broker", f: subscribed("default"), deployer: "raw", served: []subsystem{knativeEventing},
			wantErrs: []string{`broker "default" not found in namespace "ns"`, "Create the broker"}},
		{name: "subscriptions to missing brokers, each named once", f: subscribed("a", "present", "b", "a"), deployer: "raw",
			served: []subsystem{knativeEventing}, brokers: []string{"present"},
			wantErrs: []string{`brokers "a", "b" not found in namespace "ns"`}},
		{name: "subscription on knative checks Serving and Eventing", f: subscribed("default"), deployer: "knative",
			wantErrs: []string{servingMissing, eventingMissing}},
		{name: "subscription on keda with everything", f: subscribed("default"), deployer: "keda", served: all, brokers: []string{"default"}},

		{name: "unknown deployer needs nothing", deployer: "unknown"},
		{name: "everything installed", f: subscribed("default"), deployer: "knative", served: all, brokers: []string{"default"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			disc, dyn := fakeCluster(t, tt.served, tt.brokers...)
			err := NewPrechecker(disc, dyn).Check(context.Background(), tt.f, tt.deployer, "ns")
			if len(tt.wantErrs) == 0 {
				if err != nil {
					t.Fatalf("expected the precheck to pass, got: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected the precheck to fail with %q", tt.wantErrs)
			}
			for _, want := range tt.wantErrs {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("expected the error to contain %q, got:\n%v", want, err)
				}
			}
		})
	}
}

// TestPrechecker_ReportsOnlyWhatIsMissing ensures a subsystem the cluster
// serves is not reported alongside one it does not.
func TestPrechecker_ReportsOnlyWhatIsMissing(t *testing.T) {
	disc, dyn := fakeCluster(t, []subsystem{kedaCore})
	err := NewPrechecker(disc, dyn).Check(context.Background(), fn.Function{}, "keda", "ns")
	if err == nil || !strings.Contains(err.Error(), httpAddOnMissing) {
		t.Fatalf("expected the HTTP add-on to be reported, got: %v", err)
	}
	if strings.Contains(err.Error(), kedaMissing) {
		t.Errorf("KEDA is served but was reported missing:\n%v", err)
	}
}

// TestPrechecker_SkipsWhenDiscoveryFails ensures that when discovery is
// denied, or fails, the precheck passes rather than block the deploy, and
// asks only once rather than once per check.
func TestPrechecker_SkipsWhenDiscoveryFails(t *testing.T) {
	gr := schema.GroupResource{Resource: "resource"}
	for name, discErr := range map[string]error{
		"forbidden":    apierrors.NewForbidden(gr, "", errors.New("discovery denied")),
		"unauthorized": apierrors.NewUnauthorized("no credentials"),
		"unreachable":  errors.New("dial tcp 127.0.0.1:6443: connect: connection refused"),
		"server error": apierrors.NewInternalError(errors.New("boom")),
	} {
		t.Run(name, func(t *testing.T) {
			disc, dyn := fakeCluster(t, nil)
			disc.PrependReactor("get", "resource", func(clienttesting.Action) (bool, runtime.Object, error) {
				return true, nil, discErr
			})
			// keda http with subscriptions needs three group versions.
			f := subscribed("default")
			if err := NewPrechecker(disc, dyn).Check(context.Background(), f, "keda", "ns"); err != nil {
				t.Fatalf("expected the precheck to be skipped, got: %v", err)
			}
			if n := len(disc.Actions()); n != 1 {
				t.Errorf("expected discovery to be asked once, then skipped, but it was asked %d times", n)
			}
			if n := len(dyn.Actions()); n != 0 {
				t.Errorf("expected no broker read without an answer from discovery, got %d", n)
			}
		})
	}
}

// TestPrechecker_ReportsWhatWasEstablishedBeforeDiscoveryFailed ensures that a
// subsystem discovery said is missing is reported even if discovery then
// fails for a later check, which is skipped.
func TestPrechecker_ReportsWhatWasEstablishedBeforeDiscoveryFailed(t *testing.T) {
	disc, dyn := fakeCluster(t, nil)
	asked := 0
	disc.PrependReactor("get", "resource", func(clienttesting.Action) (bool, runtime.Object, error) {
		asked++
		if asked == 1 {
			return false, nil, nil // first answer from the cluster: nothing served
		}
		return true, nil, errors.New("connection reset by peer")
	})
	err := NewPrechecker(disc, dyn).Check(context.Background(), subscribed("default"), "knative", "ns")
	if err == nil || !strings.Contains(err.Error(), servingMissing) {
		t.Fatalf("expected Serving to be reported missing, got: %v", err)
	}
	if strings.Contains(err.Error(), eventingMissing) {
		t.Errorf("Eventing could not be checked but was reported missing:\n%v", err)
	}
}

// TestPrechecker_SkipsBrokersWhenReadFails ensures a broker read that is
// denied, or fails, skips the broker check rather than block the deploy.
func TestPrechecker_SkipsBrokersWhenReadFails(t *testing.T) {
	for name, readErr := range map[string]error{
		"forbidden":    apierrors.NewForbidden(brokerGVR.GroupResource(), "default", errors.New("denied")),
		"server error": apierrors.NewInternalError(errors.New("boom")),
	} {
		t.Run(name, func(t *testing.T) {
			disc, dyn := fakeCluster(t, []subsystem{knativeEventing})
			dyn.PrependReactor("get", "brokers", func(clienttesting.Action) (bool, runtime.Object, error) {
				return true, nil, readErr
			})
			if err := NewPrechecker(disc, dyn).Check(context.Background(), subscribed("default", "other"), "raw", "ns"); err != nil {
				t.Fatalf("expected the broker check to be skipped, got: %v", err)
			}
			if n := len(dyn.Actions()); n != 1 {
				t.Errorf("expected the broker check to stop at the first failed read, got %d reads", n)
			}
		})
	}
}

// TestPrechecker_BrokersReadInNamespace ensures brokers are looked for in the
// namespace given, and not looked for without one.
func TestPrechecker_BrokersReadInNamespace(t *testing.T) {
	disc, dyn := fakeCluster(t, []subsystem{knativeEventing}, "default") // in "ns"

	err := NewPrechecker(disc, dyn).Check(context.Background(), subscribed("default"), "raw", "other")
	if err == nil || !strings.Contains(err.Error(), `broker "default" not found in namespace "other"`) {
		t.Fatalf("expected the broker to be looked for in namespace %q, got: %v", "other", err)
	}

	dyn.ClearActions()
	if err := NewPrechecker(disc, dyn).Check(context.Background(), subscribed("default"), "raw", ""); err != nil {
		t.Fatalf("expected the broker check to be skipped without a namespace, got: %v", err)
	}
	if n := len(dyn.Actions()); n != 0 {
		t.Errorf("expected no broker read without a namespace, got %d", n)
	}
}

// TestPrechecker_AsksDiscoveryOncePerGroupVersion ensures the discovery
// answers are cached: each group version is asked once, however many checks
// need it, and a second check with the same Prechecker asks nothing.
func TestPrechecker_AsksDiscoveryOncePerGroupVersion(t *testing.T) {
	disc, dyn := fakeCluster(t, []subsystem{kedaCore, kedaHTTPAddOn, knativeEventing}, "a", "b")
	p := NewPrechecker(disc, dyn)
	f := subscribed("a", "b") // eventing is needed for its subsystem check and its broker check

	if err := p.Check(context.Background(), f, "keda", "ns"); err != nil {
		t.Fatal(err)
	}
	// keda.sh, http.keda.sh and eventing.knative.dev
	if n := len(disc.Actions()); n != 3 {
		t.Errorf("expected 3 discovery requests, one per group version, got %d", n)
	}

	disc.ClearActions()
	if err := p.Check(context.Background(), f, "keda", "ns"); err != nil {
		t.Fatal(err)
	}
	if n := len(disc.Actions()); n != 0 {
		t.Errorf("expected cached answers, got %d more discovery requests", n)
	}
}

// TestPrechecker_ChangesNothing ensures the precheck only reads.
func TestPrechecker_ChangesNothing(t *testing.T) {
	disc, dyn := fakeCluster(t, []subsystem{knativeServing, knativeEventing}, "present")
	_ = NewPrechecker(disc, dyn).Check(context.Background(), subscribed("present", "missing"), "knative", "ns")
	for _, a := range append(disc.Actions(), dyn.Actions()...) {
		if v := a.GetVerb(); v != "get" {
			t.Errorf("expected only reads, got a %q of %v", v, a.GetResource())
		}
	}
}

// TestPrecheckDeploy_RealClient ensures PrecheckDeploy reads the answers of a
// real API server as intended: a group version it does not serve (404) is
// missing, one it serves is installed, and a denied request (403) skips.
func TestPrecheckDeploy_RealClient(t *testing.T) {
	served := map[string]string{
		"/apis/keda.sh/v1alpha1":                                      `{"kind":"APIResourceList","groupVersion":"keda.sh/v1alpha1","resources":[{"name":"scaledobjects","namespaced":true,"kind":"ScaledObject","verbs":["get"]}]}`,
		"/apis/eventing.knative.dev/v1":                               `{"kind":"APIResourceList","groupVersion":"eventing.knative.dev/v1","resources":[{"name":"brokers","namespaced":true,"kind":"Broker","verbs":["get"]},{"name":"triggers","namespaced":true,"kind":"Trigger","verbs":["get"]}]}`,
		"/apis/eventing.knative.dev/v1/namespaces/ns/brokers/default": `{"apiVersion":"eventing.knative.dev/v1","kind":"Broker","metadata":{"name":"default","namespace":"ns"}}`,
	}
	var denied bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if denied {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`)
			return
		}
		if body, ok := served[r.URL.Path]; ok {
			fmt.Fprint(w, body)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`)
	}))
	defer srv.Close()

	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(kubeconfig, []byte(fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- cluster: {server: %q}
  name: c
contexts:
- context: {cluster: c, namespace: ns, user: u}
  name: c
current-context: c
users:
- name: u
  user: {token: t}
`, srv.URL)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", kubeconfig)
	ctx := context.Background()

	// Namespace from the kubeconfig; KEDA and Eventing served, the broker found.
	if err := PrecheckDeploy(ctx, kedaTriggers(subscribed("default"), "kafka"), "keda"); err != nil {
		t.Errorf("expected the precheck to pass, got: %v", err)
	}
	// Serving and the HTTP add-on are not served.
	err := PrecheckDeploy(ctx, fn.Function{}, "knative")
	if err == nil || !strings.Contains(err.Error(), servingMissing) {
		t.Errorf("expected Serving to be reported missing, got: %v", err)
	}
	err = PrecheckDeploy(ctx, fn.Function{}, "keda")
	if err == nil || !strings.Contains(err.Error(), httpAddOnMissing) || strings.Contains(err.Error(), kedaMissing) {
		t.Errorf("expected only the HTTP add-on to be reported missing, got: %v", err)
	}
	// A broker missing from the namespace f deploys to.
	f := subscribed("default")
	f.Namespace = "elsewhere"
	err = PrecheckDeploy(ctx, f, "raw")
	if err == nil || !strings.Contains(err.Error(), `broker "default" not found in namespace "elsewhere"`) {
		t.Errorf("expected the broker to be reported missing, got: %v", err)
	}

	denied = true
	if err := PrecheckDeploy(ctx, subscribed("default"), "knative"); err != nil {
		t.Errorf("expected a denied precheck to be skipped, got: %v", err)
	}
}

// TestPrecheckDeploy_NoKubeconfig ensures the precheck is skipped when there
// is no cluster to ask.
func TestPrecheckDeploy_NoKubeconfig(t *testing.T) {
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "nonexistent"))
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	if err := PrecheckDeploy(context.Background(), subscribed("default"), "knative"); err != nil {
		t.Fatalf("expected the precheck to be skipped, got: %v", err)
	}
}
