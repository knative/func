//go:build integration

package knative_test

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"knative.dev/func/pkg/k8s"
	"knative.dev/func/pkg/k8s/labels"
	"knative.dev/func/pkg/knative"
	listertesting "knative.dev/func/pkg/lister/testing"
	k8stesting "knative.dev/func/pkg/testing/k8s"
	servingv1 "knative.dev/serving/pkg/apis/serving/v1"
	servingclient "knative.dev/serving/pkg/client/clientset/versioned/typed/serving/v1"
)

func TestInt_List(t *testing.T) {
	kc := k8s.NewClient(k8s.GetClientConfig())
	listertesting.TestInt_List(t,
		knative.NewLister(kc, true),
		knative.NewDeployer(knative.WithDeployerVerbose(true)),
		knative.NewDescriber(true),
		knative.NewRemover(true),
		knative.KnativeDeployerName)
}

// TestInt_List_SkipsNonFunctionServices creates a Knative Service func did
// not deploy next to one that carries the function name label, and checks
// that List returns only the second.
func TestInt_List_SkipsNonFunctionServices(t *testing.T) {
	ctx := context.Background()
	ns := k8stesting.Namespace(t, ctx)

	kc := k8s.NewClient(k8s.GetClientConfig())
	cfg, err := kc.ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	sc, err := servingclient.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}

	for name, ll := range map[string]map[string]string{
		"plain": {"app": "plain"},
		"fn":    {labels.FunctionNameKey: "fn"},
	} {
		s := &servingv1.Service{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: ll}}
		s.Spec.Template.Spec.Containers = []corev1.Container{{
			Image: "gcr.io/knative-samples/helloworld-go@sha256:2babda8ec819e24d5a6342095e8f8a25a67b44eb7231ae253ecc2c448632f07e",
		}}
		if _, err := sc.Services(ns).Create(ctx, s, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	items, err := knative.NewLister(kc, false).List(ctx, ns)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, it := range items {
		names = append(names, it.Name)
	}
	if len(names) != 1 || names[0] != "fn" {
		t.Fatalf("List() names = %v, want [fn]", names)
	}
}
