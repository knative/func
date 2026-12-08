package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A trimmed release manifest of the Strimzi operator: namespaced to
// "myproject", with a RoleBinding subject in it, as the real one is.
const testStrimziOperatorManifest = `apiVersion: v1
kind: ServiceAccount
metadata:
  name: strimzi-cluster-operator
  namespace: myproject
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: strimzi-cluster-operator
  namespace: myproject
subjects:
  - kind: ServiceAccount
    name: strimzi-cluster-operator
    namespace: myproject
roleRef:
  kind: ClusterRole
  name: strimzi-cluster-operator-namespaced
  apiGroup: rbac.authorization.k8s.io
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: strimzi-cluster-operator
  namespace: myproject
spec:
  replicas: 1
`

// serveStrimzi points the Strimzi release URL at a test server that serves
// the given operator manifest, or 404 when it is empty.
func serveStrimzi(t *testing.T, manifest string) {
	t.Helper()
	path := fmt.Sprintf("/%s/strimzi-cluster-operator-%s.yaml", strimziVersion, strimziVersion)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path || manifest == "" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, manifest)
	}))
	t.Cleanup(srv.Close)

	orig := strimziReleaseBaseURL
	strimziReleaseBaseURL = srv.URL
	t.Cleanup(func() { strimziReleaseBaseURL = orig })
}

// fakeKubectl makes kubectl calls record into a temp dir (see TestMain)
// and returns a config using it, and the dir.
func fakeKubectl(t *testing.T) (ClusterConfig, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	logDir := t.TempDir()
	t.Setenv("FUNC_TEST_FAKE_KUBECTL_DIR", logDir)
	return ClusterConfig{KubectlOverride: exe}, logDir
}

func TestInstallKafka(t *testing.T) {
	serveStrimzi(t, testStrimziOperatorManifest)
	cfg, logDir := fakeKubectl(t)

	var out bytes.Buffer
	if err := installKafka(context.Background(), cfg, &out); err != nil {
		t.Fatalf("installKafka() error = %v\noutput:\n%s", err, out.String())
	}

	calls := readRecordedKubectlCalls(t, logDir)
	wantSeq := [][]string{
		{"apply", "-f", "-"}, // namespace
		{"apply", "--server-side", "-n", "kafka", "-f", "-"}, // operator
		{"wait", "deployment/strimzi-cluster-operator", "--timeout=300s", "--for=condition=Available", "--namespace", "kafka"},
		{"apply", "-n", "kafka", "-f", "-"}, // broker, topic, user
		{"wait", "kafka/func-kafka", "--timeout=600s", "--for=condition=Ready", "--namespace", "kafka"},
		{"wait", "kafkatopic/test-topic", "--timeout=300s", "--for=condition=Ready", "--namespace", "kafka"},
		{"wait", "kafkauser/test-kafka-user", "--timeout=300s", "--for=condition=Ready", "--namespace", "kafka"},
		{"get", "pod", "-n", "kafka"},
	}
	if len(calls) != len(wantSeq) {
		t.Fatalf("expected %d kubectl calls, got %d: %+v", len(wantSeq), len(calls), calls)
	}
	for i, want := range wantSeq {
		if !reflect.DeepEqual(calls[i].Args, want) {
			t.Errorf("kubectl call %d args = %v, want %v", i, calls[i].Args, want)
		}
	}

	// The namespace is created first.
	nsDocs := decodeAllDocs(t, calls[0].Stdin)
	if len(nsDocs) != 1 || nsDocs[0].GetKind() != "Namespace" || nsDocs[0].GetName() != "kafka" {
		t.Fatalf("call 0: expected Namespace/kafka, got %+v", nsDocs)
	}

	// The operator is retargeted from "myproject" to "kafka", including the
	// RoleBinding subject, which kubectl -n would not change.
	if strings.Contains(calls[1].Stdin, "myproject") {
		t.Errorf("operator manifest still references myproject:\n%s", calls[1].Stdin)
	}
	byKey := indexByKindName(decodeAllDocs(t, calls[1].Stdin))
	for _, key := range []string{"ServiceAccount/strimzi-cluster-operator", "RoleBinding/strimzi-cluster-operator", "Deployment/strimzi-cluster-operator"} {
		obj, ok := byKey[key]
		if !ok {
			t.Fatalf("operator manifest: missing %s", key)
		}
		if obj.GetNamespace() != "kafka" {
			t.Errorf("%s namespace = %q, want kafka", key, obj.GetNamespace())
		}
	}
	subjects, _, _ := unstructured.NestedSlice(byKey["RoleBinding/strimzi-cluster-operator"].Object, "subjects")
	if len(subjects) != 1 || subjects[0].(map[string]any)["namespace"] != "kafka" {
		t.Errorf("RoleBinding subjects = %v, want one in namespace kafka", subjects)
	}

	// The broker, topic and user the Kafka tests rely on.
	byKey = indexByKindName(decodeAllDocs(t, calls[3].Stdin))
	for _, key := range []string{"KafkaNodePool/dual-role", "Kafka/func-kafka", "KafkaTopic/test-topic", "KafkaUser/test-kafka-user"} {
		if _, ok := byKey[key]; !ok {
			t.Errorf("kafka manifest: missing %s", key)
		}
	}
	listeners, _, _ := unstructured.NestedSlice(byKey["Kafka/func-kafka"].Object, "spec", "kafka", "listeners")
	if len(listeners) != 1 || listeners[0].(map[string]any)["port"] != int64(9093) {
		t.Errorf("Kafka listeners = %v, want one on 9093", listeners)
	}
}

func TestInstallKafka_DownloadFails(t *testing.T) {
	serveStrimzi(t, "") // 404
	cfg, logDir := fakeKubectl(t)

	var out bytes.Buffer
	err := installKafka(context.Background(), cfg, &out)
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("installKafka() error = %v, want a download error", err)
	}

	// Only the namespace was applied: nothing is waited on or applied
	// after the failed download.
	if calls := readRecordedKubectlCalls(t, logDir); len(calls) != 1 {
		t.Errorf("expected 1 kubectl call (namespace), got %d: %+v", len(calls), calls)
	}
}

// TestStrimziVersion ensures func cluster create and hack/cluster.sh
// install the same Strimzi version.
func TestStrimziVersion(t *testing.T) {
	data, err := os.ReadFile("../../hack/component-versions.json")
	if err != nil {
		t.Fatal(err)
	}
	var versions map[string]struct{ Version string }
	if err := json.Unmarshal(data, &versions); err != nil {
		t.Fatal(err)
	}
	if got := versions["Strimzi"].Version; got != strimziVersion {
		t.Errorf("hack/component-versions.json has Strimzi %q, pkg/cluster has %q", got, strimziVersion)
	}
}
