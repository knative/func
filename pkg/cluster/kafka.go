package cluster

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"
)

const kafkaNamespace = "kafka"

var strimziReleaseBaseURL = "https://github.com/strimzi/strimzi-kafka-operator/releases/download"

// kafkaManifest is a single-node KRaft broker with a TLS + SCRAM-SHA-512
// listener on 9093, a test topic and a test user. Mirrors kafka() in
// hack/cluster.sh: keep the two in sync, and the names in sync with the
// constants of pkg/testing/strimzi, which the Kafka tests use.
//
// No authorizer is configured, so an authenticated user may read any
// topic/group. The broker requests memory but no CPU, so it fits on the
// single kind node next to the other components.
const kafkaManifest = `apiVersion: kafka.strimzi.io/v1
kind: KafkaNodePool
metadata:
  name: dual-role
  labels:
    strimzi.io/cluster: func-kafka
spec:
  replicas: 1
  roles:
    - controller
    - broker
  storage:
    type: jbod
    volumes:
      - id: 0
        type: ephemeral
        kraftMetadata: shared
  resources:
    requests:
      memory: 512Mi
    limits:
      memory: 1Gi
---
apiVersion: kafka.strimzi.io/v1
kind: Kafka
metadata:
  name: func-kafka
spec:
  kafka:
    version: 4.3.1
    metadataVersion: 4.3-IV0
    listeners:
      - name: tls
        port: 9093
        type: internal
        tls: true
        authentication:
          type: scram-sha-512
    config:
      offsets.topic.replication.factor: 1
      transaction.state.log.replication.factor: 1
      transaction.state.log.min.isr: 1
      default.replication.factor: 1
      min.insync.replicas: 1
    jvmOptions:
      -Xms: 512m
      -Xmx: 512m
  entityOperator:
    topicOperator: {}
    userOperator: {}
---
apiVersion: kafka.strimzi.io/v1
kind: KafkaTopic
metadata:
  name: test-topic
  labels:
    strimzi.io/cluster: func-kafka
spec:
  partitions: 1
  replicas: 1
---
apiVersion: kafka.strimzi.io/v1
kind: KafkaUser
metadata:
  name: test-kafka-user
  labels:
    strimzi.io/cluster: func-kafka
spec:
  authentication:
    type: scram-sha-512
`

// installKafka installs the Strimzi operator and a single-node Kafka broker
// in the "kafka" namespace.
func installKafka(ctx context.Context, cfg ClusterConfig, out io.Writer) error {
	start := time.Now()
	status(out, "Installing Kafka (Strimzi)")
	fmt.Fprintf(out, "Version: %s\n", strimziVersion)

	ns := fmt.Sprintf("apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n", kafkaNamespace)
	if err := applyManifest(ctx, out, cfg, ns); err != nil {
		return fmt.Errorf("creating kafka namespace: %w", err)
	}

	// The release manifest is namespaced to "myproject". Retarget it, and
	// the RoleBinding subjects, to the kafka namespace. The operator
	// watches its own namespace, which is where the Kafka CR is created.
	operatorURL := fmt.Sprintf("%s/%s/strimzi-cluster-operator-%s.yaml",
		strimziReleaseBaseURL, strimziVersion, strimziVersion)
	operator, err := httpGet(ctx, operatorURL)
	if err != nil {
		return fmt.Errorf("downloading %s: %w", operatorURL, err)
	}
	operator = strings.ReplaceAll(operator, "namespace: myproject", "namespace: "+kafkaNamespace)
	if err := run(ctx, out, operator, cfg.kubectl(), "apply", "--server-side", "-n", kafkaNamespace, "-f", "-"); err != nil {
		return fmt.Errorf("applying strimzi operator: %w", err)
	}

	fmt.Fprintln(out, "Waiting for the Strimzi cluster operator to become ready")
	if err := run(ctx, out, "", cfg.kubectl(), "wait", "deployment/strimzi-cluster-operator",
		"--timeout=300s", "--for=condition=Available", "--namespace", kafkaNamespace); err != nil {
		return fmt.Errorf("waiting for strimzi operator: %w", err)
	}

	if err := run(ctx, out, kafkaManifest, cfg.kubectl(), "apply", "-n", kafkaNamespace, "-f", "-"); err != nil {
		return fmt.Errorf("applying kafka cluster: %w", err)
	}

	// Bounded timeouts, so a broker that never comes up fails the create
	// instead of hanging it.
	fmt.Fprintln(out, "Waiting for the Kafka cluster to become ready")
	for _, w := range []struct{ resource, timeout string }{
		{"kafka/func-kafka", "600s"},
		{"kafkatopic/test-topic", "300s"},
		{"kafkauser/test-kafka-user", "300s"},
	} {
		if err := run(ctx, out, "", cfg.kubectl(), "wait", w.resource,
			"--timeout="+w.timeout, "--for=condition=Ready", "--namespace", kafkaNamespace); err != nil {
			return fmt.Errorf("waiting for %s: %w", w.resource, err)
		}
	}

	_ = run(ctx, out, "", cfg.kubectl(), "get", "pod", "-n", kafkaNamespace)
	success(out, "Kafka (Strimzi)", time.Since(start))
	return nil
}
