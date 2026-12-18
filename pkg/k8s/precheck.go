package k8s

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"knative.dev/func/pkg/deployers"
	fn "knative.dev/func/pkg/functions"
)

// subsystem is something installed on a cluster that a deploy can depend on.
// It counts as installed when the cluster serves all of its API resources.
// Discovery answers that without reading or creating any object, and without
// needing to know which product or distribution installed it.
type subsystem struct {
	name         string // vendor-neutral, as used in messages
	groupVersion string // the one the deployers use
	resources    []string
}

var (
	knativeServing  = subsystem{"Knative Serving", "serving.knative.dev/v1", []string{"services"}}
	knativeEventing = subsystem{"Knative Eventing", "eventing.knative.dev/v1", []string{"brokers", "triggers"}}
	kedaCore        = subsystem{"KEDA", "keda.sh/v1alpha1", []string{"scaledobjects"}}
	kedaHTTPAddOn   = subsystem{"the KEDA HTTP add-on", "http.keda.sh/v1alpha1", []string{"httpscaledobjects"}}
)

var brokerGVR = schema.GroupVersionResource{Group: "eventing.knative.dev", Version: "v1", Resource: "brokers"}

// requirement is a subsystem a deploy needs, why it needs it, and what to do
// other than install it.
type requirement struct {
	subsystem
	reason      string
	alternative string
}

func (r requirement) missing(resources []string) error {
	return fmt.Errorf("%s is not installed on the cluster: %s, and the cluster does not serve %s %s. Install %s, or %s",
		r.name, r.reason, r.groupVersion, strings.Join(resources, " or "), r.name, r.alternative)
}

// requirements returns what deploying f with deployer needs from the cluster.
// The raw deployer, and a deployer it does not know, need nothing.
func requirements(f fn.Function, deployer string) (rr []requirement) {
	switch deployer {
	case deployers.Knative:
		rr = append(rr, requirement{knativeServing,
			"the knative deployer deploys the function as a Knative Service",
			"deploy with another deployer"})
	case deployers.Keda:
		rr = append(rr, requirement{kedaCore,
			"the keda deployer scales the function with a KEDA ScaledObject",
			"deploy with another deployer"})
		if kedaScalesHTTP(f) {
			rr = append(rr, requirement{kedaHTTPAddOn,
				"the keda deployer scales a function on an http trigger (the default) through an HTTPScaledObject",
				"deploy with another deployer"})
		}
	}
	if len(f.Deploy.Subscriptions) > 0 {
		rr = append(rr, requirement{knativeEventing,
			"the function's subscriptions (deploy.subscriptions) are Knative Triggers on a Broker",
			"remove the subscriptions"})
	}
	return
}

// kedaScalesHTTP reports whether the keda deployer scales f with an
// HTTPScaledObject: when f has an http trigger, or no scale.keda block at all,
// for which http is the default. A function with only a kafka trigger is
// scaled by KEDA itself and does not need the HTTP add-on. This mirrors the
// trigger selection of the keda deployer, which cannot be imported here.
func kedaScalesHTTP(f fn.Function) bool {
	if f.Scale == nil || f.Scale.KEDA == nil {
		return true
	}
	for _, t := range f.Scale.KEDA.Triggers {
		if t.Type == fn.ScalerTypeHTTP {
			return true
		}
	}
	return false
}

// Prechecker checks, before a deploy builds or creates anything, that the
// cluster has the subsystems the function needs: Knative Serving for the
// knative deployer; KEDA, and for an http trigger the KEDA HTTP add-on, for
// the keda deployer; Knative Eventing for a function with subscriptions. It
// also warns about a broker a subscription names that is not there yet.
//
// It only discovers and reads, and creates or changes nothing. A check it
// cannot get an answer for, because it is denied or the cluster does not
// respond, is skipped rather than failed: a user without the permission to
// ask is not blocked, and the deploy reports any real problem itself.
//
// Like DetectOpenShift it asks discovery and caches the answer. A Prechecker
// asks about each API group version once, however many checks need it, and
// stops asking once the cluster did not answer. Use one per deploy.
type Prechecker struct {
	discovery discovery.DiscoveryInterface
	dynamic   dynamic.Interface

	served     map[string]sets.Set[string] // resources served, by group version
	unanswered error                       // discovery could not be asked
}

// NewPrechecker returns a Prechecker which asks discovery which subsystems
// are installed, and reads brokers with the dynamic client.
func NewPrechecker(disc discovery.DiscoveryInterface, dyn dynamic.Interface) *Prechecker {
	return &Prechecker{
		discovery: disc,
		dynamic:   dyn,
		served:    map[string]sets.Set[string]{},
	}
}

// Check returns an error naming each subsystem that deploying f with deployer
// needs and the cluster does not have. The error is nil when nothing is
// missing, or nothing missing could be established.
//
// A broker f subscribes to that is not in namespace is returned as a
// warning, not an error: the deployers create the Trigger for it all the
// same, and Knative Eventing makes the Trigger ready once the broker exists.
// Creating the broker after the function is a valid order of work: GitOps or
// Helm ordering, a platform team creating brokers later, or, where the
// cluster's config-sugar enables it, Eventing creating one for the Trigger.
func (p *Prechecker) Check(ctx context.Context, f fn.Function, deployer, namespace string) ([]string, error) {
	var (
		warnings []string
		errs     []error
	)
	for _, r := range requirements(f, deployer) {
		missing, err := p.lacks(r.subsystem)
		if err != nil {
			continue // could not ask: skip
		}
		if len(missing) > 0 {
			errs = append(errs, r.missing(missing))
		}
	}
	// The deployers create a function's Triggers in its namespace, and a
	// Trigger subscribes to a broker in its own namespace. Brokers can only
	// be read once Eventing is known to serve them; the answer is cached.
	if len(f.Deploy.Subscriptions) > 0 && namespace != "" {
		if missing, err := p.lacks(knativeEventing); err == nil && len(missing) == 0 {
			if w := brokersMissing(p.missingBrokers(ctx, f.Deploy.Subscriptions, namespace), namespace); w != "" {
				warnings = append(warnings, w)
			}
		}
	}
	return warnings, errors.Join(errs...)
}

// lacks returns the resources of s the cluster does not serve. An error
// means discovery could not be asked. It is kept and returned by every later
// call without asking again, so that a cluster which does not respond costs
// one timeout and not one per check.
func (p *Prechecker) lacks(s subsystem) ([]string, error) {
	if p.unanswered != nil {
		return nil, p.unanswered
	}
	served, ok := p.served[s.groupVersion]
	if !ok {
		list, err := p.discovery.ServerResourcesForGroupVersion(s.groupVersion)
		switch {
		case err == nil:
			served = sets.New[string]()
			if list != nil {
				for _, r := range list.APIResources {
					served.Insert(r.Name)
				}
			}
		case apierrors.IsNotFound(err):
			// The cluster answered: it does not serve this group version.
			served = sets.New[string]()
		default:
			p.unanswered = err
			return nil, err
		}
		p.served[s.groupVersion] = served
	}
	var missing []string
	for _, r := range s.resources {
		if !served.Has(r) {
			missing = append(missing, r)
		}
	}
	return missing, nil
}

// missingBrokers returns the brokers the subscriptions name that are not in
// namespace. A read that is denied or fails ends the check:
// only brokers the cluster said are not there are returned.
func (p *Prechecker) missingBrokers(ctx context.Context, subs []fn.KnativeSubscription, namespace string) []string {
	var (
		missing []string
		read    = sets.New[string]()
	)
	for _, sub := range subs {
		if sub.Source == "" || read.Has(sub.Source) {
			continue
		}
		read.Insert(sub.Source)
		_, err := p.dynamic.Resource(brokerGVR).Namespace(namespace).Get(ctx, sub.Source, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			missing = append(missing, sub.Source)
		} else if err != nil {
			break // could not ask: skip
		}
	}
	return missing
}

// brokersMissing returns the warning for the brokers names, missing from
// namespace, or "" when there are none. It says the deploy goes on, so a
// broker that is simply not created yet does not read as a failure, and how
// to fix a name that is wrong, which is a broker that never comes.
func brokersMissing(names []string, namespace string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("broker %q does not exist in namespace %q yet. The deploy goes on: the function's subscription "+
			"to it (deploy.subscriptions) becomes ready once the broker is created. If the name is wrong, change the "+
			"subscription's source", names[0], namespace)
	}
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = strconv.Quote(n)
	}
	return fmt.Sprintf("brokers %s do not exist in namespace %q yet. The deploy goes on: the function's subscriptions "+
		"to them (deploy.subscriptions) become ready once the brokers are created. If a name is wrong, change the "+
		"subscription's source", strings.Join(quoted, ", "), namespace)
}

// precheckTimeout bounds each request PrecheckDeploy makes, so a cluster that
// does not respond delays the deploy by about this long before the precheck
// is skipped.
const precheckTimeout = 10 * time.Second

// PrecheckDeploy checks with a Prechecker that the cluster of the current
// kubeconfig has what deploying f with deployer needs. When it does, the
// precheck's warnings are written to w. Subscribed brokers are looked for in the namespace f deploys
// to: f.Namespace, else the one it is deployed in, else the kubeconfig's.
// Without a usable kubeconfig there is nothing to ask: the precheck is
// skipped, and the deploy reports the problem.
func PrecheckDeploy(ctx context.Context, w io.Writer, f fn.Function, deployer string) error {
	cfg, err := GetClientConfig().ClientConfig()
	if err != nil {
		return nil
	}
	cfg = rest.CopyConfig(cfg)
	cfg.Timeout = precheckTimeout

	disc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil
	}

	namespace := f.Namespace
	if namespace == "" {
		namespace = f.Deploy.Namespace
	}
	if namespace == "" {
		namespace, _ = GetDefaultNamespace()
	}
	warnings, err := NewPrechecker(disc, dyn).Check(ctx, f, deployer, namespace)
	if err != nil {
		// The deploy stops: a warning that it goes on would contradict the
		// error. The warnings come again once the error is fixed.
		return err
	}
	for _, warning := range warnings {
		fmt.Fprintf(w, "Warning: %s\n", warning)
	}
	return err
}
