//go:build integration_kafka

package keda_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"

	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/k8s"
	testingk8s "knative.dev/func/pkg/testing/k8s"
	"knative.dev/func/pkg/testing/strimzi"
)

// TestInt_KafkaPythonDelivery proves the language-agnostic claim for Python: a
// plain Python cloudevents function, built and deployed through func on the keda
// deployer, receives Kafka records via the injected kafka-runtime sidecar as
// CloudEvents over HTTP -- the function itself contains no Kafka code.
//
// Unlike TestInt_KafkaScaling (which pins a prebuilt image and only asserts the
// KEDA objects), this test exercises the real build+deploy pipeline for Python
// and asserts end-to-end delivery:
//  1. func create -l python -t cloudevents, add run.kafka + a kafka KEDA trigger
//  2. func deploy (builds the Python image, pushes to the in-cluster registry,
//     injects the sidecar) against the real Strimzi broker
//  3. produce one record carrying a unique token to test-topic
//  4. assert the Python user-container logged that exact token (a test handler
//     fixture echoes the received payload, so this confirms our specific record
//     was delivered and decoded intact -- not merely that a request arrived)
//  5. assert the consumer group drains to lag 0 (the sidecar commits the offset
//     only on a 2xx from the function, so lag 0 independently confirms the
//     function acked the delivery)
//
// Environment: the Strimzi broker provisioned by hack/cluster.sh with
// FUNC_CLUSTER_KAFKA=true (TLS + SCRAM-SHA-512 on 9093, topic test-topic, user
// test-kafka-user) plus KEDA and the in-cluster registry mirror -- i.e. the slim
// cluster the Kafka integration-tests CI job already stands up. The CA cert and
// SASL password are copied from the operator-managed secrets into the per-test
// namespace so the sidecar can authenticate, exactly as TestInt_KafkaScaling
// does.
//
// Redelivery-on-failure is intentionally out of scope here (it needs the
// function to fail then recover deterministically); this test covers the
// delivery + lag-drain half of the acceptance criteria.
func TestInt_KafkaPythonDelivery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute*25)
	t.Cleanup(cancel)

	name := "func-int-kafka-py-" + rand.String(5)
	group := name + "-group"
	// A unique per-run token carried in the record payload. The handler fixture
	// echoes the received data, so finding this token in the function's logs
	// proves it received *our* specific record (payload intact), not merely that
	// some request arrived.
	token := "e2e-" + rand.String(10)
	ns := testingk8s.Namespace(t, ctx)

	cliSet, err := k8s.NewKubernetesClientset()
	if err != nil {
		t.Fatal(err)
	}

	// Copy the broker CA cert and the user's SASL password from the operator-
	// managed secrets in the kafka namespace into the per-test namespace so the
	// injected sidecar can authenticate against the real broker (SCRAM over TLS).
	broker := strimzi.NewBroker(t, ctx)
	caCert := broker.SecretKey(t, ctx, strimzi.CASecret, "ca.crt")
	caSecretName := name + "-ca"
	createSecretForTest(t, ctx, cliSet, ns, caSecretName, map[string][]byte{"ca.crt": caCert})

	saslPassword := broker.SecretKey(t, ctx, strimzi.User, "password")
	userSecretName := name + "-user"
	createSecretForTest(t, ctx, cliSet, ns, userSecretName, map[string][]byte{"password": saslPassword})

	// Build the func CLI from the repo under test, then scaffold a Python
	// cloudevents function with it.
	funcBin := buildFuncCLI(t)
	// func create derives the function name from the directory's basename, and
	// t.TempDir()'s leaf is numeric (e.g. "002"), which is not a valid function
	// name. Nest the function in a validly-named subdirectory.
	funcDir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(funcDir, 0o755); err != nil {
		t.Fatalf("creating function dir: %v", err)
	}
	runFunc(t, ctx, funcBin, funcDir, nil, "create", "-l", "python", "-t", "cloudevents", funcDir)

	// Replace the scaffolded handler with a test fixture that echoes the received
	// payload, so delivery of our specific record can be verified (see token
	// above). The stock template only logs "Request Received" without the payload.
	installHandlerFixture(t, funcDir)

	// Configure the generated function: deploy via keda with the sidecar, invoke
	// as cloudevent, keep one replica up so the consumer stays joined, and point
	// run.kafka at the real broker over SASL_SSL.
	f, err := fn.NewFunction(funcDir)
	if err != nil {
		t.Fatalf("loading created function: %v", err)
	}
	f.Name = name
	f.Namespace = ns
	f.Deployer = "keda"
	f.Invoke = "cloudevent"
	f.Expose = "none"
	minScale := int64(1)
	maxScale := int64(1)
	lagThreshold := int64(5)
	f.Scale = &fn.ScaleOptions{
		Min: &minScale,
		Max: &maxScale,
		KEDA: &fn.KEDAScaleOptions{
			Triggers: []fn.KEDATrigger{
				{Type: "kafka", LagThreshold: &lagThreshold},
			},
		},
	}
	f.Run.Kafka = &fn.KafkaConfig{
		Brokers:          strimzi.Bootstrap,
		Topic:            strimzi.Topic,
		ConsumerGroup:    group,
		SecurityProtocol: strimzi.SecurityProtocol,
		TLS: &fn.KafkaTLS{
			CACert: "/etc/kafka/ca/ca.crt",
		},
		SASL: &fn.KafkaSASL{
			Mechanism: strimzi.SASLMechanism,
			User:      strimzi.User,
			Password:  "{{ secret:" + userSecretName + ":password }}",
		},
	}
	f.Run.Volumes = []fn.Volume{
		{Secret: ptrTo(caSecretName), Path: ptrTo("/etc/kafka/ca")},
	}
	if err := f.Write(); err != nil {
		t.Fatalf("writing function config: %v", err)
	}

	// Build + push + deploy. Push to the in-cluster registry via localhost:5001,
	// not registry.localtest.me: the latter is only reachable through the Contour
	// ingress, which the slim Kafka cluster skips (no serving). hack/cluster.sh
	// maps host port 5001 to the node's registry for serving-less clusters (5001
	// rather than 5000 to avoid the macOS AirPlay receiver on :5000), and a
	// containerd mirror resolves localhost:5001 to the same registry so the node
	// can pull. Honor a FUNC_KAFKA_RUNTIME_IMAGE override if the caller set one
	// (otherwise the deployer's built-in default sidecar image is used).
	deployEnv := []string{
		"FUNC_REGISTRY=localhost:5001/func",
		"FUNC_REGISTRY_INSECURE=true",
	}
	if img := os.Getenv("FUNC_KAFKA_RUNTIME_IMAGE"); img != "" {
		deployEnv = append(deployEnv, "FUNC_KAFKA_RUNTIME_IMAGE="+img)
	}
	runFunc(t, ctx, funcBin, funcDir, deployEnv, "deploy", "--namespace", ns, "--verbose")
	t.Cleanup(func() {
		// Best effort; the per-test namespace cleanup (testingk8s.Namespace) is
		// the real backstop.
		_ = runFuncErr(context.Background(), funcBin, funcDir, deployEnv, "delete", "--namespace", ns)
	})

	// A successful keda deploy only reports ready once the sidecar's readiness
	// probe passes, which requires the consumer to have joined the group and been
	// assigned partitions. So by now the consumer is live and -- because it reads
	// from the newest offset -- a record produced now will be seen.
	broker.Produce(t, ctx, "payload-"+token)

	// Assert the Python function received our specific record: the instrumented
	// handler echoes the payload, so the unique token appears in its logs only if
	// the record was delivered and decoded intact.
	waitForFunctionLog(t, ctx, cliSet, ns, name, token)

	// Assert the consumer group drains to lag 0 (offset committed => 2xx
	// delivery confirmed).
	waitForZeroLag(t, ctx, broker, group)
}

// installHandlerFixture overwrites the scaffolded Python handler with the
// committed test fixture (testdata/kafka_python_delivery/func.py), which echoes
// the received CloudEvent's data to the log. This lets the test assert the
// function received the exact payload we produced, rather than only that a
// request arrived. The fixture is a reviewable file rather than inline source
// surgery; func create still scaffolds everything else (func.yaml, deps).
func installHandlerFixture(t *testing.T, funcDir string) {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot determine source file path")
	}
	src := filepath.Join(filepath.Dir(thisFile), "testdata", "kafka_python_delivery", "func.py")
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("reading handler fixture: %v", err)
	}
	dst := filepath.Join(funcDir, "function", "func.py")
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		t.Fatalf("installing handler fixture into scaffold: %v", err)
	}
}

// buildFuncCLI compiles the func binary from the repo under test and returns its
// path.
func buildFuncCLI(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot determine source file path")
	}
	repoRoot := filepath.Join(filepath.Dir(thisFile), "..", "..")
	bin := filepath.Join(t.TempDir(), "func")

	cmd := exec.Command("go", "build", "-o", bin, "./cmd/func")
	cmd.Dir = repoRoot
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building func CLI: %v\n%s", err, out)
	}
	return bin
}

// runFunc runs the func CLI and fails the test on error. extraEnv entries
// (KEY=VALUE) are appended to the inherited environment.
func runFunc(t *testing.T, ctx context.Context, bin, dir string, extraEnv []string, args ...string) {
	t.Helper()
	if err := runFuncErr(ctx, bin, dir, extraEnv, args...); err != nil {
		t.Fatalf("func %s failed: %v", strings.Join(args, " "), err)
	}
}

func runFuncErr(ctx context.Context, bin, dir string, extraEnv []string, args ...string) error {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), extraEnv...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w\n%s", err, buf.String())
	}
	return nil
}

// waitForZeroLag polls the consumer group until every partition reports lag 0.
func waitForZeroLag(t *testing.T, ctx context.Context, broker *strimzi.Broker, group string) {
	t.Helper()
	var last string
	err := wait.PollUntilContextTimeout(ctx, time.Second*5, time.Minute*3, true, func(ctx context.Context) (bool, error) {
		last = broker.DescribeGroup(t, ctx, group)
		return consumerGroupDrained(last), nil
	})
	if err != nil {
		t.Errorf("consumer group %s did not drain to lag 0:\n%s", group, last)
	}
}

// consumerGroupDrained reports whether the kafka-consumer-groups --describe
// output shows a row for strimzi.Topic with a committed offset and lag 0. A
// missing or "-" lag (no committed offset yet, or rebalancing) is treated as
// not-drained.
func consumerGroupDrained(describe string) bool {
	sawTopicRow := false
	for _, line := range strings.Split(describe, "\n") {
		fields := strings.Fields(line)
		// Columns: GROUP TOPIC PARTITION CURRENT-OFFSET LOG-END-OFFSET LAG ...
		if len(fields) < 6 || fields[1] != strimzi.Topic {
			continue
		}
		sawTopicRow = true
		if fields[5] != "0" {
			return false
		}
	}
	return sawTopicRow
}

// waitForFunctionLog polls the function's user-container logs until substr
// appears.
func waitForFunctionLog(t *testing.T, ctx context.Context, cliSet *kubernetes.Clientset, ns, deployment, substr string) {
	t.Helper()
	var last string
	err := wait.PollUntilContextTimeout(ctx, time.Second*3, time.Minute*3, true, func(ctx context.Context) (bool, error) {
		pods, err := cliSet.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			return false, err
		}
		for _, p := range pods.Items {
			if !strings.HasPrefix(p.Name, deployment) {
				continue
			}
			last = podLogs(ctx, cliSet, ns, p.Name, "user-container")
			if strings.Contains(last, substr) {
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("function did not log %q (delivery not observed):\n%s", substr, last)
	}
}

func podLogs(ctx context.Context, cliSet *kubernetes.Clientset, ns, pod, container string) string {
	opts := &corev1.PodLogOptions{}
	if container != "" {
		opts.Container = container
	}
	b, err := cliSet.CoreV1().Pods(ns).GetLogs(pod, opts).DoRaw(ctx)
	if err != nil {
		return fmt.Sprintf("<error reading logs for %s/%s: %v>", ns, pod, err)
	}
	return string(b)
}
