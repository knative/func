//go:build !integration

package k8s

import (
	"errors"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clienteventingv1 "knative.dev/client/pkg/eventing/v1"
	eventingv1 "knative.dev/eventing/pkg/apis/eventing/v1"
	fn "knative.dev/func/pkg/functions"
	"knative.dev/pkg/apis"
	duckv1 "knative.dev/pkg/apis/duck/v1"
)

// TestListSubscriptions_Matching ensures that only the Triggers which send
// events to the function are listed, whether they refer to it by name or URI.
func TestListSubscriptions_Matching(t *testing.T) {
	byName := func(name string) duckv1.Destination {
		return duckv1.Destination{Ref: &duckv1.KReference{Kind: "Service", Name: name}}
	}
	byURI := func(uri string) duckv1.Destination {
		u, err := apis.ParseURL(uri)
		if err != nil {
			t.Fatal(err)
		}
		return duckv1.Destination{URI: u}
	}
	inNamespace := func(namespace string) duckv1.Destination {
		d := byName("myfn")
		d.Ref.Namespace = namespace
		return d
	}
	channel := byName("myfn")
	channel.Ref.Kind = "Channel"
	otherWithPath := byName("other")
	otherWithPath.URI = &apis.URL{Path: "/events"}

	tests := []struct {
		name       string
		subscriber duckv1.Destination
		want       bool
	}{
		{"name", byName("myfn"), true},
		{"cluster-local address", byURI("http://myfn.myns.svc.cluster.local"), true},
		{"short cluster-local address", byURI("http://myfn.myns.svc"), true},
		{"port and path", byURI("http://myfn.myns.svc.cluster.local:80/events"), true},
		{"route", byURI("https://myfn.example.com"), true},
		{"name in the same namespace", inNamespace("myns"), true},
		{"name in another namespace", inNamespace("prod"), false},
		{"channel with the same name", channel, false},
		{"name of another function", byName("other"), false},
		{"name of another function, with a path", otherWithPath, false},
		{"address of another function", byURI("http://other.myns.svc.cluster.local"), false},
		{"address with the same prefix", byURI("http://myfn2.myns.svc.cluster.local"), false},
		{"same name in another namespace", byURI("http://myfn.prod.svc.cluster.local"), false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			trigger := eventingv1.Trigger{Spec: eventingv1.TriggerSpec{
				Broker:     "mybroker",
				Subscriber: test.subscriber,
				Filter:     &eventingv1.TriggerFilter{Attributes: eventingv1.TriggerFilterAttributes{"source": "mysource", "type": "mytype"}},
			}}
			client := clienteventingv1.NewMockKnEventingClient(t, "myns")
			client.Recorder().ListTriggers(&eventingv1.TriggerList{Items: []eventingv1.Trigger{trigger}}, nil)

			// the empty route is what a Knative Route without a URL yet results in
			got, err := listSubscriptions(t.Context(), client, "myfn", "myns", []string{"https://myfn.example.com", ""})
			if err != nil {
				t.Fatal(err)
			}
			if !test.want {
				if len(got) != 0 {
					t.Fatalf("expected no subscriptions, got %v", got)
				}
				return
			}
			want := fn.Subscription{Source: "mysource", Type: "mytype", Broker: "mybroker"}
			if len(got) != 1 || got[0] != want {
				t.Fatalf("expected %v, got %v", want, got)
			}
		})
	}
}

// TestListSubscriptions_NoFilter ensures that a Trigger without a filter is listed.
func TestListSubscriptions_NoFilter(t *testing.T) {
	trigger := eventingv1.Trigger{Spec: eventingv1.TriggerSpec{
		Broker:     "mybroker",
		Subscriber: duckv1.Destination{Ref: &duckv1.KReference{Kind: "Service", Name: "myfn"}},
	}}
	client := clienteventingv1.NewMockKnEventingClient(t, "myns")
	client.Recorder().ListTriggers(&eventingv1.TriggerList{Items: []eventingv1.Trigger{trigger}}, nil)

	got, err := listSubscriptions(t.Context(), client, "myfn", "myns", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != (fn.Subscription{Broker: "mybroker"}) {
		t.Fatalf("expected one subscription to mybroker, got %v", got)
	}
}

// TestListSubscriptions_Errors ensures that a function can be described when
// Eventing is not installed or not accessible, and that other errors are returned.
func TestListSubscriptions_Errors(t *testing.T) {
	list := func(listErr error) error {
		client := clienteventingv1.NewMockKnEventingClient(t, "myns")
		client.Recorder().ListTriggers(nil, listErr)
		_, err := listSubscriptions(t.Context(), client, "myfn", "myns", nil)
		return err
	}

	notFound := apierrors.NewNotFound(schema.GroupResource{Group: "eventing.knative.dev", Resource: "triggers"}, "")
	if err := list(notFound); err != nil {
		t.Errorf("expected no error without Eventing, got: %v", err)
	}

	stderr := captureStderr(t, func() {
		if err := list(forbiddenTriggersErr()); err != nil {
			t.Errorf("expected no error without permission, got: %v", err)
		}
	})
	if !strings.Contains(stderr, "cannot list eventing triggers (permission denied)") {
		t.Errorf("expected a warning without permission, got: %q", stderr)
	}

	unexpected := errors.New("unexpected")
	if err := list(unexpected); !errors.Is(err, unexpected) {
		t.Errorf("expected the error to be returned, got: %v", err)
	}
}
