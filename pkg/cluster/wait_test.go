package cluster

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// These tests check that each install step waits on workloads, not on
// pods, right after the apply: kubectl apply creates the workloads before
// it returns, but not their pods.

// serveReleases points the release URLs that start from baseURL at a test
// server that answers the given paths with a small manifest, and others
// with 404.
func serveReleases(t *testing.T, baseURL *string, paths ...string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !slices.Contains(paths, r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: test\n")
	}))
	t.Cleanup(srv.Close)

	orig := *baseURL
	*baseURL = srv.URL
	t.Cleanup(func() { *baseURL = orig })
}

// assertKubectlCalls checks the args of the recorded kubectl calls.
func assertKubectlCalls(t *testing.T, logDir string, want [][]string) {
	t.Helper()
	calls := readRecordedKubectlCalls(t, logDir)
	if len(calls) != len(want) {
		t.Fatalf("expected %d kubectl calls, got %d: %+v", len(want), len(calls), calls)
	}
	for i := range want {
		if !reflect.DeepEqual(calls[i].Args, want[i]) {
			t.Errorf("kubectl call %d args = %v, want %v", i, calls[i].Args, want[i])
		}
	}
}

func waitDeploymentsArgs(namespace, timeout string) []string {
	return []string{"wait", "deployment", "--all", "--for=condition=Available", "-n", namespace, "--timeout=" + timeout}
}

func waitRolloutArgs(namespace, workload, timeout string) []string {
	return []string{"rollout", "status", workload, "-n", namespace, "--timeout=" + timeout}
}

func TestInstallLoadBalancer_WaitsOnWorkloads(t *testing.T) {
	cfg, logDir := fakeKubectl(t)
	cfg.Name = "test"
	cfg.ContainerEngineOverride = cfg.KubectlOverride
	t.Setenv("FUNC_TEST_FAKE_STDOUT", `[{"NetworkSettings":{"Networks":{"kind":{"IPAddress":"172.18.0.2"}}}}]`)

	var out bytes.Buffer
	if err := installLoadBalancer(context.Background(), cfg, &out); err != nil {
		t.Fatalf("installLoadBalancer() error = %v\noutput:\n%s", err, out.String())
	}

	url := "https://raw.githubusercontent.com/metallb/metallb/" + metalLBVersion + "/config/manifests/metallb-native.yaml"
	assertKubectlCalls(t, logDir, [][]string{
		{"apply", "-f", url},
		waitDeploymentsArgs("metallb-system", "300s"),
		waitRolloutArgs("metallb-system", "daemonset/speaker", "300s"),
		{"container", "inspect", cfg.controlPlaneContainer()}, // the container engine
		{"apply", "-f", "-"},                                  // address pool
	})
}

func TestInstallServing_WaitsOnDeployments(t *testing.T) {
	serveReleases(t, &knativeReleaseBaseURL, "/serving/releases/download/knative-"+servingVersion+"/serving-core.yaml")
	cfg, logDir := fakeKubectl(t)

	var out bytes.Buffer
	if err := installServing(context.Background(), cfg, &out); err != nil {
		t.Fatalf("installServing() error = %v\noutput:\n%s", err, out.String())
	}

	assertKubectlCalls(t, logDir, [][]string{
		{"apply", "--filename", knativeReleaseBaseURL + "/serving/releases/download/knative-" + servingVersion + "/serving-crds.yaml"},
		{"wait", "--for=condition=Established", "--all", "crd", "--timeout=5m"},
		{"apply", "-f", "-"}, // serving core
		waitDeploymentsArgs("knative-serving", "10m"),
		{"get", "pod", "-A"},
	})
}

func TestInstallNetworking_WaitsOnWorkloads(t *testing.T) {
	serveReleases(t, &knativeReleaseBaseURL, "/net-contour/releases/download/knative-"+contourVersion+"/contour.yaml")
	cfg, logDir := fakeKubectl(t)

	var out bytes.Buffer
	if err := installNetworking(context.Background(), cfg, &out); err != nil {
		t.Fatalf("installNetworking() error = %v\noutput:\n%s", err, out.String())
	}

	assertKubectlCalls(t, logDir, [][]string{
		{"apply", "-f", "-"}, // contour
		waitDeploymentsArgs("contour-external", "10m"),
		waitRolloutArgs("contour-external", "daemonset/envoy", "10m"),
		{"patch", "-n", "contour-external", "svc/envoy", "--type", "merge", "--patch", `{"spec":{"ipFamilyPolicy":"PreferDualStack"}}`},
		waitDeploymentsArgs("contour-external", "10m"),
		waitRolloutArgs("contour-external", "daemonset/envoy", "10m"),
		{"apply", "-f", knativeReleaseBaseURL + "/net-contour/releases/download/knative-" + contourVersion + "/net-contour.yaml"},
		waitDeploymentsArgs("knative-serving", "10m"),
		{"patch", "configmap/config-network", "--namespace", "knative-serving", "--type", "merge", "--patch", `{"data":{"ingress-class":"contour.ingress.networking.knative.dev"}}`},
		{"patch", "-n", "knative-serving", "cm/config-network", "--patch", `{"data":{"domain-template":"{{.Name}}-{{.Namespace}}-ksvc.{{.Domain}}"}}`},
		waitDeploymentsArgs("knative-serving", "10m"),
	})
}

func TestInstallEventing_WaitsOnWorkloads(t *testing.T) {
	base := "/eventing/releases/download/knative-" + eventingVersion
	serveReleases(t, &knativeReleaseBaseURL, base+"/eventing-core.yaml", base+"/in-memory-channel.yaml", base+"/mt-channel-broker.yaml")
	cfg, logDir := fakeKubectl(t)
	cfg.Domain = "localtest.me"

	var out bytes.Buffer
	if err := installEventing(context.Background(), cfg, &out); err != nil {
		t.Fatalf("installEventing() error = %v\noutput:\n%s", err, out.String())
	}

	assertKubectlCalls(t, logDir, [][]string{
		{"apply", "-f", knativeReleaseBaseURL + "/eventing/releases/download/knative-" + eventingVersion + "/eventing-crds.yaml"},
		{"wait", "--for=condition=Established", "--all", "crd", "--timeout=5m"},
		{"apply", "-f", "-"}, // eventing core
		waitDeploymentsArgs("knative-eventing", "10m"),
		waitRolloutArgs("knative-eventing", "statefulset/request-reply", "10m"),
		{"apply", "-f", "-"}, // in-memory channel
		waitDeploymentsArgs("knative-eventing", "10m"),
		{"apply", "-f", "-"}, // mt-channel-broker
		waitDeploymentsArgs("knative-eventing", "10m"),
		{"apply", "-f", "-"}, // broker ingress
	})
}

func TestInstallTekton_WaitsOnDeployments(t *testing.T) {
	cfg, logDir := fakeKubectl(t)
	cfg.Namespace = "default"

	var out bytes.Buffer
	if err := installTekton(context.Background(), cfg, &out); err != nil {
		t.Fatalf("installTekton() error = %v\noutput:\n%s", err, out.String())
	}

	url := "https://storage.googleapis.com/tekton-releases/pipeline/previous/" + tektonVersion + "/release.yaml"
	assertKubectlCalls(t, logDir, [][]string{
		{"apply", "-f", url},
		{"wait", "deployment/tekton-pipelines-controller", "deployment/tekton-pipelines-webhook",
			"--for=condition=Available", "-n", "tekton-pipelines", "--timeout=10m"},
		{"apply", "-f", "-"}, // three role bindings
		{"apply", "-f", "-"},
		{"apply", "-f", "-"},
		{"apply", "-f", "-"}, // func-keda-scaler role and binding
	})
}

func TestInstallPAC_WaitsOnDeployments(t *testing.T) {
	cfg, logDir := fakeKubectl(t)
	cfg.PacHost = "pac.localtest.me"

	var out bytes.Buffer
	if err := installPAC(context.Background(), cfg, &out); err != nil {
		t.Fatalf("installPAC() error = %v\noutput:\n%s", err, out.String())
	}

	url := "https://raw.githubusercontent.com/openshift-pipelines/pipelines-as-code/release-" + pacVersion + "/release.k8s.yaml"
	assertKubectlCalls(t, logDir, [][]string{
		{"apply", "-f", url},
		waitDeploymentsArgs("pipelines-as-code", "10m"),
		{"apply", "-f", "-"}, // ingress
	})
}

func TestInstallKeda_WaitsOnDeployments(t *testing.T) {
	num := strings.TrimPrefix(kedaVersion, "v")
	serveReleases(t, &kedaReleaseBaseURL,
		"/"+kedaVersion+"/keda-"+num+".yaml",
		"/"+kedaVersion+"/keda-"+num+"-core.yaml")
	cfg, logDir := fakeKubectl(t)

	var out bytes.Buffer
	if err := installKeda(context.Background(), cfg, &out); err != nil {
		t.Fatalf("installKeda() error = %v\noutput:\n%s", err, out.String())
	}

	assertKubectlCalls(t, logDir, [][]string{
		{"apply", "--server-side", "-f", "-"}, // keda
		{"apply", "--server-side", "-f", "-"}, // keda core
		waitDeploymentsArgs("keda", "10m"),
		{"get", "pod", "-n", "keda"},
	})
}

func TestInstallRegistry_WaitsOnDeployment(t *testing.T) {
	cfg, logDir := fakeKubectl(t)
	cfg.SkipRegistryConfig = true // keeps the test off the host's docker and podman config

	var out bytes.Buffer
	if err := installRegistry(context.Background(), cfg, &out); err != nil {
		t.Fatalf("installRegistry() error = %v\noutput:\n%s", err, out.String())
	}

	assertKubectlCalls(t, logDir, [][]string{
		{"apply", "-f", "-"}, // deployment, service, ingress
		{"wait", "--for=condition=Available", "deployment/registry", "-n", "default", "--timeout=10m"},
		{"apply", "-f", "-"}, // local-registry-hosting config map
	})
}
