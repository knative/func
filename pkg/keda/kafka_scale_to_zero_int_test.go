//go:build integration_kafka

package keda_test

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"

	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/k8s"
	"knative.dev/func/pkg/keda"
	testingk8s "knative.dev/func/pkg/testing/k8s"
	"knative.dev/func/pkg/testing/strimzi"
)

// TestInt_KafkaScaleToZero ensures a function with a kafka trigger and
// scale.min 0 scales to zero while its topic has no new records, and that a
// record produced while it has no replicas wakes it up and is processed.
func TestInt_KafkaScaleToZero(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute*15)
	t.Cleanup(cancel)

	name := "func-int-kafka-zero-" + rand.String(5)
	group := name + "-group"
	ns := testingk8s.Namespace(t, ctx)

	cliSet, err := k8s.NewKubernetesClientset()
	if err != nil {
		t.Fatal(err)
	}

	broker := strimzi.NewBroker(t, ctx)
	caSecretName := name + "-ca"
	createSecretForTest(t, ctx, cliSet, ns, caSecretName, map[string][]byte{
		"ca.crt": broker.SecretKey(t, ctx, strimzi.CASecret, "ca.crt"),
	})
	userSecretName := name + "-user"
	createSecretForTest(t, ctx, cliSet, ns, userSecretName, map[string][]byte{
		"password": broker.SecretKey(t, ctx, strimzi.User, "password"),
	})

	function := fn.Function{
		SpecVersion: "SNAPSHOT",
		Root:        "/non/existent",
		Name:        name,
		Runtime:     "blub",
		Template:    "cloudevents",
		Created:     time.Now(),
		Expose:      "none",
		Deploy: fn.DeploySpec{
			// The prebuilt image TestInt_KafkaScaling uses: this test is about
			// scaling, not the build.
			Image:     "quay.io/mvasek/func-test-service@sha256:2eca4de00d7569c8791634bdbb0c4d5ec8fb061b001549314591e839dabd5269",
			Namespace: ns,
		},
		Scale: &fn.ScaleOptions{
			Min: ptrTo(int64(0)),
			Max: ptrTo(int64(1)),
			KEDA: &fn.KEDAScaleOptions{
				// Shorter than the defaults of 30s and 300s, to keep the test short.
				PollingInterval: ptrTo(int32(5)),
				CooldownPeriod:  ptrTo(int32(10)),
				Triggers:        []fn.KEDATrigger{{Type: "kafka"}},
			},
		},
		Run: fn.RunSpec{
			Kafka: &fn.KafkaConfig{
				Brokers:          strimzi.Bootstrap,
				Topic:            strimzi.Topic,
				ConsumerGroup:    group,
				SecurityProtocol: strimzi.SecurityProtocol,
				TLS:              &fn.KafkaTLS{CACert: "/etc/kafka/ca/ca.crt"},
				SASL: &fn.KafkaSASL{
					Mechanism: strimzi.SASLMechanism,
					User:      strimzi.User,
					Password:  "{{ secret:" + userSecretName + ":password }}",
				},
			},
			Volumes: []fn.Volume{
				{Secret: ptrTo(caSecretName), Path: ptrTo("/etc/kafka/ca")},
			},
		},
	}

	// Without a committed offset KEDA cannot tell the group's lag, and keeps
	// one replica running.
	broker.StartGroupAtEnd(t, ctx, group)

	if _, err := keda.NewDeployer(keda.WithDeployerVerbose(false)).Deploy(ctx, function); err != nil {
		t.Fatalf("deploy failed: %v", err)
	}
	t.Cleanup(func() {
		if err := keda.NewRemover(false).Remove(context.Background(), name, ns); err != nil {
			t.Logf("error removing function: %v", err)
		}
	})

	waitForReplicas(t, ctx, cliSet, ns, name, 0)

	broker.Produce(t, ctx, "wake-up")

	waitForReplicas(t, ctx, cliSet, ns, name, 1)
	// The sidecar commits the offset only once the function has accepted the
	// record.
	waitForZeroLag(t, ctx, broker, group)
}

// waitForReplicas waits until the deployment has exactly want replicas, all of
// them ready.
func waitForReplicas(t *testing.T, ctx context.Context, cliSet *kubernetes.Clientset, ns, name string, want int32) {
	t.Helper()
	var spec, current, ready int32
	err := wait.PollUntilContextTimeout(ctx, time.Second, time.Minute*3, true, func(ctx context.Context) (bool, error) {
		d, err := cliSet.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Logf("get deployment error, retrying. %v", err)
			return false, nil
		}
		if d.Spec.Replicas != nil {
			spec = *d.Spec.Replicas
		}
		current, ready = d.Status.Replicas, d.Status.ReadyReplicas
		return spec == want && current == want && ready == want, nil
	})
	if err != nil {
		t.Fatalf("deployment %s did not reach %d replicas: %v (spec %d, current %d, ready %d)",
			name, want, err, spec, current, ready)
	}
}
