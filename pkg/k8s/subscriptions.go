package k8s

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/sets"
	clienteventingv1 "knative.dev/client/pkg/eventing/v1"
	eventingv1 "knative.dev/eventing/pkg/apis/eventing/v1"
	fn "knative.dev/func/pkg/functions"
)

// ListSubscriptions returns the event subscriptions of a function: the
// Triggers in its namespace which send events to it. Routes are the URLs the
// function is reachable at, in addition to its cluster-local address.
func ListSubscriptions(ctx context.Context, name, namespace string, routes []string) ([]fn.Subscription, error) {
	config, err := GetClientConfig().ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to create eventing client: %w", err)
	}
	eventingClient, err := newEventingClient(config, namespace)
	if err != nil {
		return nil, fmt.Errorf("failed to create eventing client: %w", err)
	}
	return listSubscriptions(ctx, eventingClient, name, namespace, routes)
}

func listSubscriptions(ctx context.Context, eventingClient clienteventingv1.KnEventingClient, name, namespace string, routes []string) ([]fn.Subscription, error) {
	triggers, err := eventingClient.ListTriggers(ctx)
	if err != nil {
		if errors.IsNotFound(err) || strings.HasPrefix(err.Error(), "no or newer Knative Eventing API found on the backend") {
			// Eventing is not installed on the cluster, so there are no subscriptions
			return nil, nil
		}
		if errors.IsForbidden(err) {
			fmt.Fprintf(os.Stderr, "Warning: cannot list eventing triggers (permission denied) - skipping; "+
				"grant access to triggers.eventing.knative.dev in namespace %q to show function subscriptions; "+
				"if you are not using func subscriptions, you can safely ignore this message\n", namespace)
			return nil, nil
		}
		return nil, err
	}

	hosts := functionHosts(name, namespace, routes)
	subscriptions := make([]fn.Subscription, 0, len(triggers.Items))
	for _, trigger := range triggers.Items {
		if !triggerMatches(trigger, name, namespace, hosts) {
			continue
		}
		var filterAttrs eventingv1.TriggerFilterAttributes
		if trigger.Spec.Filter != nil {
			filterAttrs = trigger.Spec.Filter.Attributes
		}
		subscriptions = append(subscriptions, fn.Subscription{
			Source: filterAttrs["source"],
			Type:   filterAttrs["type"],
			Broker: trigger.Spec.Broker,
		})
	}
	return subscriptions, nil
}

// triggerMatches reports whether the trigger sends events to the function,
// which it refers to either as a Service or by URI.
func triggerMatches(trigger eventingv1.Trigger, name, namespace string, hosts sets.Set[string]) bool {
	ref, uri := trigger.Spec.Subscriber.Ref, trigger.Spec.Subscriber.URI
	if ref != nil {
		return ref.Kind == "Service" && ref.Name == name &&
			(ref.Namespace == "" || ref.Namespace == namespace)
	}
	return uri != nil && hosts.Has(uri.URL().Hostname())
}

// functionHosts returns the hostnames of the function's cluster-local address
// and of its routes.
func functionHosts(name, namespace string, routes []string) sets.Set[string] {
	local := fmt.Sprintf("%s.%s", name, namespace)
	hosts := sets.New(local, local+".svc", local+".svc."+ClusterDomain())
	for _, route := range routes {
		if u, err := url.Parse(route); err == nil && u.Hostname() != "" {
			hosts.Insert(u.Hostname())
		}
	}
	return hosts
}
