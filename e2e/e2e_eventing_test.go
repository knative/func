//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"

	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/k8s"
)

// ---------------------------------------------------------------------------
// EVENTING TESTS
// A deployed function receiving events.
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
// FUNC_CLUSTER_KAFKA=true, and run only with FUNC_E2E_EVENTING=true (see
// "make test-e2e-eventing"). A cluster without Knative Serving has no ingress
// to the registry, so there push to its host port instead, with
// FUNC_E2E_REGISTRY=localhost:5001/func.
// ---------------------------------------------------------------------------

// The Kafka broker installed by hack/cluster.sh with FUNC_CLUSTER_KAFKA=true:
// a Strimzi cluster whose only listener uses TLS and authenticates users with
// SCRAM-SHA-512.
const (
	strimziNamespace = "kafka"
	strimziCluster   = "func-kafka"
	strimziBootstrap = strimziCluster + "-kafka-bootstrap." + strimziNamespace + ".svc:9093"
	strimziCASecret  = strimziCluster + "-cluster-ca-cert" // the broker's CA certificate, in ca.crt
	strimziUser      = "test-kafka-user"                   // and its Secret, with the password in password
	strimziTopic     = "test-topic"
)

// TestEventing_KafkaReceive ensures a function deployed with run.kafka
// receives the records produced to its topic: the Kafka runtime sidecar
// subscribes to the topic and sends each record to the function as a
// CloudEvent, whose data is the record's value.
//
//	func init -l=go -t=cloudevents
//	func deploy (run.kafka, keda deployer)
//	func logs
func TestEventing_KafkaReceive(t *testing.T) {
	if !Eventing {
		t.Skip("Eventing tests not enabled. Enable with FUNC_E2E_EVENTING=true")
	}
	name := "func-e2e-test-eventing-kafka"
	root := fromCleanEnv(t, name)
	broker := newKafkaBroker(t)

	if err := newCmd(t, "init", "-l=go", "-t=cloudevents").Run(); err != nil {
		t.Fatal(err)
	}

	// The sidecar trusts the broker's CA and authenticates as the broker's
	// user, both read from Secrets in the function's namespace.
	caSecret := name + "-ca"
	userSecret := name + "-user"
	setSecret(t, caSecret, Namespace, map[string][]byte{
		"ca.crt": broker.secretKey(t, strimziCASecret, "ca.crt"),
	})
	setSecret(t, userSecret, Namespace, map[string][]byte{
		"password": broker.secretKey(t, strimziUser, "password"),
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
		Brokers:          strimziBootstrap,
		Topic:            strimziTopic,
		ConsumerGroup:    group,
		SecurityProtocol: "SASL_SSL",
		TLS:              &fn.KafkaTLS{CACert: caPath + "/ca.crt"},
		SASL: &fn.KafkaSASL{
			Mechanism: "SCRAM-SHA-512",
			User:      strimziUser,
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
	broker.startGroupAtEnd(t, group)

	// Cleaned up even if the deploy fails part way.
	defer func() {
		clean(t, name, Namespace)
	}()
	// The keda deployer reports the function deployed once the sidecar has
	// joined the consumer group.
	if err := newCmd(t, "deploy").Run(); err != nil {
		t.Fatal(err)
	}

	token := fmt.Sprintf("func-e2e-eventing-%d", time.Now().UnixNano())
	broker.produce(t, token)

	// The cloudevents template prints each event it receives, data included.
	// A failed func logs is retried until the deadline, as an API call can
	// fail for a moment.
	var out []byte
	deadline := time.Now().Add(2 * time.Minute)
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
			t.Fatalf("expected the function to receive the record %q. Last logs error: %v. Function logs:\n%s\nKafka runtime logs:\n%s",
				token, err, out, sidecar)
		}
		time.Sleep(3 * time.Second)
	}
}

// kafkaBroker is the cluster's Kafka broker (see the strimzi constants),
// reached with the Kafka command line tools in one-shot pods running the
// broker's own image.
type kafkaBroker struct {
	client *kubernetes.Clientset
	image  string
}

// newKafkaBroker returns the cluster's Kafka broker, failing the test if
// there is none.
func newKafkaBroker(t *testing.T) *kafkaBroker {
	t.Helper()
	client, err := k8s.NewKubernetesClientset()
	if err != nil {
		t.Fatal(err)
	}
	// The broker's pods are those of the Strimzi cluster which run a kafka
	// container; its operators' pods do not.
	pods, err := client.CoreV1().Pods(strimziNamespace).List(t.Context(), metav1.ListOptions{
		LabelSelector: "strimzi.io/cluster=" + strimziCluster,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pods.Items {
		for _, c := range p.Spec.Containers {
			if c.Name == "kafka" {
				return &kafkaBroker{client: client, image: c.Image}
			}
		}
	}
	t.Fatalf("no Kafka broker %q in namespace %q: create the cluster with FUNC_CLUSTER_KAFKA=true",
		strimziCluster, strimziNamespace)
	return nil
}

// secretKey returns the value of key in the named Secret of the broker's
// namespace.
func (b *kafkaBroker) secretKey(t *testing.T, name, key string) []byte {
	t.Helper()
	secret, err := b.client.CoreV1().Secrets(strimziNamespace).Get(t.Context(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	value, ok := secret.Data[key]
	if !ok {
		t.Fatalf("secret %s/%s has no key %q", strimziNamespace, name, key)
	}
	return value
}

// produce produces a record with the given value to the topic.
func (b *kafkaBroker) produce(t *testing.T, value string) {
	t.Helper()
	b.run(t, `echo "$RECORD" | /opt/kafka/bin/kafka-console-producer.sh `+
		`--bootstrap-server `+strimziBootstrap+` --topic `+strimziTopic+` `+
		`--command-config /tmp/client.properties`,
		corev1.EnvVar{Name: "RECORD", Value: value})
}

// startGroupAtEnd commits the topic's end offsets for the consumer group,
// which must have no members, as if it had consumed every record so far.
func (b *kafkaBroker) startGroupAtEnd(t *testing.T, group string) {
	t.Helper()
	b.run(t, `/opt/kafka/bin/kafka-consumer-groups.sh `+
		`--bootstrap-server `+strimziBootstrap+` --command-config /tmp/client.properties `+
		`--group "$GROUP" --topic `+strimziTopic+` --reset-offsets --to-latest --execute`,
		corev1.EnvVar{Name: "GROUP", Value: group})
}

// run runs the shell script in a one-shot pod of the broker's image, with
// the client configuration for the broker's user at
// /tmp/client.properties, and the given environment. It fails the test
// unless the script succeeds.
func (b *kafkaBroker) run(t *testing.T, script string, env ...corev1.EnvVar) {
	t.Helper()
	ctx := t.Context()
	const clientProperties = `cat > /tmp/client.properties <<EOF
security.protocol=SASL_SSL
sasl.mechanism=SCRAM-SHA-512
sasl.jaas.config=org.apache.kafka.common.security.scram.ScramLoginModule required username="` + strimziUser + `" password="$PASSWORD";
ssl.truststore.type=PEM
ssl.truststore.location=/opt/ca/ca.crt
EOF
`
	env = append(env, corev1.EnvVar{
		Name: "PASSWORD",
		ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: strimziUser},
			Key:                  "password",
		}},
	})
	name := "func-e2e-kafka-" + rand.String(5)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: strimziNamespace},
		Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever,
			Containers: []corev1.Container{{
				Name:         "kafka",
				Image:        b.image,
				Command:      []string{"sh", "-c", clientProperties + script},
				Env:          env,
				VolumeMounts: []corev1.VolumeMount{{Name: "ca", MountPath: "/opt/ca", ReadOnly: true}},
			}},
			Volumes: []corev1.Volume{{
				Name: "ca",
				VolumeSource: corev1.VolumeSource{
					Secret: &corev1.SecretVolumeSource{SecretName: strimziCASecret},
				},
			}},
		},
	}
	pods := b.client.CoreV1().Pods(strimziNamespace)
	if _, err := pods.Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = pods.Delete(context.Background(), name, metav1.DeleteOptions{})
	}()

	// A failed get is retried until the timeout, as an API call can fail for
	// a moment.
	var (
		phase  corev1.PodPhase
		getErr error
	)
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 2*time.Minute, true,
		func(ctx context.Context) (bool, error) {
			p, err := pods.Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				t.Logf("get Kafka tool pod %s error, retrying. %v", name, err)
				getErr = err
				return false, nil
			}
			getErr = nil
			phase = p.Status.Phase
			return phase == corev1.PodSucceeded || phase == corev1.PodFailed, nil
		})
	logs, logsErr := pods.GetLogs(name, &corev1.PodLogOptions{}).DoRaw(ctx)
	if logsErr != nil {
		logs = []byte(fmt.Sprintf("<error reading logs: %v>", logsErr))
	}
	if err != nil {
		t.Fatalf("Kafka tool pod %s did not complete: %v. Last get error: %v\n%s", name, err, getErr, logs)
	}
	if phase != corev1.PodSucceeded {
		t.Fatalf("Kafka tool pod %s failed:\n%s", name, logs)
	}
	t.Logf("Kafka tool pod %s:\n%s", name, logs)
}
