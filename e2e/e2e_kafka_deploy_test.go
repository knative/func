//go:build e2e

package e2e

import (
	"bytes"
	"fmt"
	"testing"
	"time"

	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/k8s"
	"knative.dev/func/pkg/testing/strimzi"
)

// ---------------------------------------------------------------------------
// KAFKA DEPLOY TESTS
// A deployed function receiving the records of a Kafka topic.
//
// A function subscribed to a Kafka topic with run.kafka receives each record
// as a CloudEvent over HTTP from the Kafka runtime sidecar, which the keda
// deployer runs next to it. These tests check what func sets up for this,
// which is the same whatever the function's language: the sidecar with its
// Kafka settings and their Secret references, and the CA volume. So they use
// Go functions only. Whether a function accepts the event the sidecar makes
// of a plain record, with the record's bytes as application/octet-stream
// data, depends on its language: the Kafka integration tests in pkg/keda
// cover Python and Quarkus. They do not check the KEDA trigger, which cannot
// change the outcome while the function keeps one replica:
// TestInt_KafkaScaling in pkg/keda checks the ScaledObject and
// TriggerAuthentication.
//
// They need the Kafka broker and KEDA which hack/cluster.sh installs with
// FUNC_CLUSTER_KAFKA=true, and run only with FUNC_E2E_KAFKA_DEPLOY=true: see
// e2e/README.md for how to run them.
// ---------------------------------------------------------------------------

// TestKafkaDeploy_Receive ensures a function deployed with run.kafka
// receives the records produced to its topic: the Kafka runtime sidecar
// subscribes to the topic and sends each record to the function as a
// CloudEvent, whose data is the record's value.
//
//	func init -l=go -t=cloudevents
//	func deploy (run.kafka, keda deployer)
//	func logs
func TestKafkaDeploy_Receive(t *testing.T) {
	if !KafkaDeploy {
		t.Skip("Kafka deploy tests not enabled. Enable with FUNC_E2E_KAFKA_DEPLOY=true")
	}
	name := "func-e2e-test-kafka-deploy"
	root := fromCleanEnv(t, name)
	broker := strimzi.NewBroker(t, t.Context())

	if err := newCmd(t, "init", "-l=go", "-t=cloudevents").Run(); err != nil {
		t.Fatal(err)
	}

	// The sidecar trusts the broker's CA and authenticates as the broker's
	// user, both read from Secrets in the function's namespace.
	caSecret := name + "-ca"
	userSecret := name + "-user"
	setSecret(t, caSecret, Namespace, map[string][]byte{
		"ca.crt": broker.SecretKey(t, t.Context(), strimzi.CASecret, "ca.crt"),
	})
	setSecret(t, userSecret, Namespace, map[string][]byte{
		"password": broker.SecretKey(t, t.Context(), strimzi.User, "password"),
	})

	// A new consumer group for each run: startGroupAtEnd needs one without
	// members, and a function left deployed by an earlier run
	// (FUNC_E2E_CLEAN=false) is still a member of that run's group.
	group := fmt.Sprintf("%s-%d", name, time.Now().UnixNano())

	// Subscribe the function to the topic as docs/kafka-functions describes,
	// with one replica kept running so the sidecar stays in the group: from
	// zero replicas, the function would start only once KEDA saw lag.
	f, err := fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	caPath := "/etc/kafka/ca"
	f.Deployer = "keda"
	f.Scale = &fn.ScaleOptions{
		Min: new(int64(1)),
		Max: new(int64(1)),
		KEDA: &fn.KEDAScaleOptions{
			Triggers: []fn.KEDATrigger{{Type: "kafka", LagThreshold: new(int64(5))}},
		},
	}
	f.Run.Volumes = append(f.Run.Volumes, fn.Volume{Secret: &caSecret, Path: &caPath})
	f.Run.Kafka = &fn.KafkaConfig{
		Brokers:          strimzi.Bootstrap,
		Topic:            strimzi.Topic,
		ConsumerGroup:    group,
		SecurityProtocol: strimzi.SecurityProtocol,
		TLS:              &fn.KafkaTLS{CACert: caPath + "/ca.crt"},
		SASL: &fn.KafkaSASL{
			Mechanism: strimzi.SASLMechanism,
			User:      strimzi.User,
			Password:  "{{ secret:" + userSecret + ":password }}",
		},
	}
	if err := f.Write(); err != nil {
		t.Fatal(err)
	}

	// Start the group at the topic's end with a committed offset. A new group
	// would look the end up only after the sidecar reports ready, and skip a
	// record produced in between
	// (knative-extensions/func-adapter-kafka#40).
	broker.StartGroupAtEnd(t, t.Context(), group)

	// Cleaned up even if the deploy fails part way.
	defer func() {
		clean(t, name, Namespace)
	}()
	// The keda deployer reports the function deployed once the sidecar has
	// joined the consumer group.
	if err := newCmd(t, "deploy").Run(); err != nil {
		t.Fatal(err)
	}

	token := fmt.Sprintf("func-e2e-kafka-deploy-%d", time.Now().UnixNano())
	broker.Produce(t, t.Context(), token)

	// The cloudevents template prints each event it receives, data included.
	// A failed func logs is retried until the deadline, as an API call can
	// fail for a moment.
	const timeout = 2 * time.Minute
	var out []byte
	deadline := time.Now().Add(timeout)
	for {
		out, err = newCmdOutput(t, "logs").CombinedOutput()
		if err == nil && bytes.Contains(out, []byte(token)) {
			break
		}
		if err != nil {
			t.Logf("logs error, retrying. %v\n%s", err, out)
		}
		if time.Now().After(deadline) {
			sidecar, _ := newCmdOutput(t, "logs", "--container", k8s.KafkaSidecarName).CombinedOutput()
			if err != nil {
				t.Fatalf("could not check that the function received the record %q: func logs still failed after %v: %v\n%s\nKafka runtime logs:\n%s",
					token, timeout, err, out, sidecar)
			}
			t.Fatalf("expected the function to receive the record %q within %v. Function logs:\n%s\nKafka runtime logs:\n%s",
				token, timeout, out, sidecar)
		}
		time.Sleep(3 * time.Second)
	}
}
