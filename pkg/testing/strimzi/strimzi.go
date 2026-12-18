// Package strimzi gives tests the Kafka broker which hack/cluster.sh installs
// with FUNC_CLUSTER_KAFKA=true: a Strimzi cluster whose only listener uses TLS
// and authenticates users with SCRAM-SHA-512. The broker is reached with the
// Kafka command line tools in one-shot pods running its own image, as its
// listener is not reachable from outside the cluster.
//
// It has no build tags so that the tests of every tag can share it (see
// package knative.dev/func/pkg/testing).
package strimzi

import (
	"context"
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"

	"knative.dev/func/pkg/k8s"
)

// The broker's coordinates, as kafka() in hack/cluster.sh and kafkaManifest
// in pkg/cluster/kafka.go set them up: keep them in sync.
const (
	Namespace        = "kafka"
	Cluster          = "func-kafka"
	Bootstrap        = Cluster + "-kafka-bootstrap." + Namespace + ".svc:9093"
	CASecret         = Cluster + "-cluster-ca-cert" // the broker's CA certificate, in ca.crt
	User             = "test-kafka-user"            // and its Secret, with the password in password
	Topic            = "test-topic"
	SecurityProtocol = "SASL_SSL"
	SASLMechanism    = "SCRAM-SHA-512"
)

// Broker is the cluster's Kafka broker.
type Broker struct {
	client kubernetes.Interface
	image  string
}

// NewBroker returns the cluster's Kafka broker, failing the test if there is
// none.
func NewBroker(t *testing.T, ctx context.Context) *Broker {
	t.Helper()
	client, err := k8s.NewKubernetesClientset()
	if err != nil {
		t.Fatal(err)
	}
	// The broker's pods are those of the Strimzi cluster which run a kafka
	// container; its operators' pods do not.
	pods, err := client.CoreV1().Pods(Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "strimzi.io/cluster=" + Cluster,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pods.Items {
		for _, c := range p.Spec.Containers {
			if c.Name == "kafka" {
				return &Broker{client: client, image: c.Image}
			}
		}
	}
	t.Fatalf("no Kafka broker %q in namespace %q: create the cluster with FUNC_CLUSTER_KAFKA=true",
		Cluster, Namespace)
	return nil
}

// SecretKey returns the value of key in the named Secret of the broker's
// namespace, such as the CA certificate in CASecret or the password in User.
func (b *Broker) SecretKey(t *testing.T, ctx context.Context, name, key string) []byte {
	t.Helper()
	secret, err := b.client.CoreV1().Secrets(Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	value, ok := secret.Data[key]
	if !ok {
		t.Fatalf("secret %s/%s has no key %q", Namespace, name, key)
	}
	return value
}

// Produce produces a record with the given value to Topic.
func (b *Broker) Produce(t *testing.T, ctx context.Context, value string) {
	t.Helper()
	out := b.Run(t, ctx, `echo "$RECORD" | /opt/kafka/bin/kafka-console-producer.sh `+
		`--bootstrap-server `+Bootstrap+` --topic `+Topic+` `+
		`--command-config /tmp/client.properties`,
		corev1.EnvVar{Name: "RECORD", Value: value})
	t.Logf("producer output:\n%s", out)
}

// ProduceWithHeaders produces a record with the given headers and value to
// Topic. The headers are comma-separated key:value pairs, such as
// "ce_type:example,content-type:application/json". The value is separated
// from them by a tab, the console producer's default, so colons and commas in
// it are not taken for header separators.
func (b *Broker) ProduceWithHeaders(t *testing.T, ctx context.Context, headers, value string) {
	t.Helper()
	out := b.Run(t, ctx, `printf '%s\t%s\n' "$HEADERS" "$RECORD" | /opt/kafka/bin/kafka-console-producer.sh `+
		`--bootstrap-server `+Bootstrap+` --topic `+Topic+` `+
		`--command-config /tmp/client.properties --property parse.headers=true`,
		corev1.EnvVar{Name: "HEADERS", Value: headers},
		corev1.EnvVar{Name: "RECORD", Value: value})
	t.Logf("producer output:\n%s", out)
}

// StartGroupAtEnd commits the end offsets of Topic for the consumer group,
// which must have no members, as if it had consumed every record so far.
func (b *Broker) StartGroupAtEnd(t *testing.T, ctx context.Context, group string) {
	t.Helper()
	out := b.Run(t, ctx, `/opt/kafka/bin/kafka-consumer-groups.sh `+
		`--bootstrap-server `+Bootstrap+` --command-config /tmp/client.properties `+
		`--group "$GROUP" --topic `+Topic+` --reset-offsets --to-latest --execute`,
		corev1.EnvVar{Name: "GROUP", Value: group})
	t.Logf("consumer groups output:\n%s", out)
}

// DescribeGroup returns what kafka-consumer-groups.sh --describe prints for
// the consumer group: a row for each partition, with its committed offset and
// lag.
func (b *Broker) DescribeGroup(t *testing.T, ctx context.Context, group string) string {
	t.Helper()
	return b.Run(t, ctx, `/opt/kafka/bin/kafka-consumer-groups.sh `+
		`--bootstrap-server `+Bootstrap+` --command-config /tmp/client.properties `+
		`--describe --group "$GROUP"`,
		corev1.EnvVar{Name: "GROUP", Value: group})
}

// clientProperties writes the client configuration for User to
// /tmp/client.properties, with the password from $PASSWORD and the CA
// certificate mounted at /opt/ca.
const clientProperties = `cat > /tmp/client.properties <<EOF
security.protocol=` + SecurityProtocol + `
sasl.mechanism=` + SASLMechanism + `
sasl.jaas.config=org.apache.kafka.common.security.scram.ScramLoginModule required username="` + User + `" password="$PASSWORD";
ssl.truststore.type=PEM
ssl.truststore.location=/opt/ca/ca.crt
EOF
`

// Run runs the shell script in a one-shot pod of the broker's image, with the
// client configuration for User at /tmp/client.properties and the given
// environment, and returns its output. It fails the test unless the script
// succeeds.
func (b *Broker) Run(t *testing.T, ctx context.Context, script string, env ...corev1.EnvVar) string {
	t.Helper()
	env = append(env, corev1.EnvVar{
		Name: "PASSWORD",
		ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: User},
			Key:                  "password",
		}},
	})
	name := "func-test-kafka-" + rand.String(5)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: Namespace},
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
					Secret: &corev1.SecretVolumeSource{SecretName: CASecret},
				},
			}},
		},
	}
	pods := b.client.CoreV1().Pods(Namespace)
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
	return string(logs)
}
