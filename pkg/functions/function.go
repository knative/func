package functions

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/blang/semver/v4"
	"github.com/google/go-containerregistry/pkg/name"
	"gopkg.in/yaml.v2"

	"knative.dev/func/pkg/deployers"
	fnlabels "knative.dev/func/pkg/k8s/labels"
	"knative.dev/func/pkg/version"
	"knative.dev/pkg/ptr"
)

const (
	// FunctionFile is the file used for the serialized form of a function.
	FunctionFile = "func.yaml"

	// RunDataDir holds transient runtime metadata
	// By default it is excluded from source control.
	RunDataDir       = ".func"
	RunDataLocalFile = "local.yaml"

	// BuildDir is the subdirectory within RunDataDir for build scaffolding
	// and artifacts (e.g. ".func/build").
	BuildDir = "build"

	// BuiltHash is a name of a file that holds hash of built Function in runtime
	// metadata dir (RunDataDir)
	BuiltHash = "built-hash"

	// BuiltImage is a name of a file that holds name of built image in runtime
	// metadata dir (RunDataDir)
	BuiltImage = "built-image"
)

// Local represents the transient runtime metadata which
// is only relevant to the local copy of the function
type Local struct {
	// Remote indicates the deployment (and possibly build) process are to
	// be triggered in a remote environment rather than run locally.
	Remote bool `yaml:"remote,omitempty"`

	// BuildCAFile is a path to a PEM file with one or more CA certificates to
	// trust during local builds (pack builder only), for example the CA of a
	// TLS-intercepting proxy in front of this machine. It describes the
	// machine, not the function, so it is kept out of func.yaml. A relative
	// path is resolved against the function's root directory.
	BuildCAFile string `yaml:"buildCAFile,omitempty"`
}

// Function
type Function struct {
	// SpecVersion at which this function is known to be compatible.
	// More specifically, it is the highest migration which has been applied.
	// For details see the .Migrated() and .Migrate() methods.
	SpecVersion string `yaml:"specVersion"` // semver format

	// Root is the absolute path on disk at which to find/create source and
	// config files.
	Root string `yaml:"-"`

	// Name of the function.
	Name string `yaml:"name,omitempty" jsonschema:"pattern=^[a-z0-9]([-a-z0-9]*[a-z0-9])?$"`

	// Domain of the function optionally specifies the domain to use as the
	// route of the function. By default the cluster's default will be used.
	// Note that the value defined here must be one which the cluster is
	// configured to recognize, or this will have no effect and the cluster
	// default will be applied. This value should therefore ideally be
	// validated by the client.
	Domain string `yaml:"domain,omitempty"`

	// Runtime is the language plus context.  node|go|quarkus|rust etc.
	Runtime string `yaml:"runtime,omitempty"`

	// Template for the function.
	Template string `yaml:"-"`

	// Registry at which to store interstitial containers, in the form
	// [registry]/[user].
	Registry string `yaml:"registry,omitempty"`

	// RegistryInsecure defines if the TLS verification of the registry
	// should be skipped.
	RegistryInsecure bool `yaml:"registryInsecure,omitempty"`

	// Image is the full OCI image tag in form:
	//   [registry]/[namespace]/[name]:[tag]
	// example:
	//   quay.io/alice/my.function.name
	// Registry is optional and is defaulted to DefaultRegistry
	// example:
	//   alice/my.function.name
	// If Image is provided, it overrides the default of concatenating
	// "Registry+Name:latest" to derive the Image.
	Image string `yaml:"image,omitempty"`

	// Namespace in which to deploy the Function
	Namespace string `yaml:"namespace,omitempty"`

	// Deployer with which to deploy the Function: the requested (intended)
	// deployer. This is the user's choice and persists across undeploy.
	// The deployer a Function is CURRENTLY deployed with is recorded separately
	// in .Deploy.Deployer, which is cleared on undeploy.
	Deployer string `yaml:"deployer,omitempty" jsonschema:"enum=knative,enum=raw,enum=keda"`

	// Expose is the requested (intended) external exposure mode for the raw
	// and keda deployers (knative manages its own networking and ignores it).
	// Values: "route" (OpenShift Route; OpenShift only), "none" (cluster-local).
	// Empty means cluster-local. Persists across undeploy like Deployer.
	// The mode CURRENTLY applied on the cluster is recorded separately in
	// .Deploy.Expose, which is cleared on undeploy.
	Expose string `yaml:"expose,omitempty" jsonschema:"enum=route,enum=none,enum="`

	// Created time is the moment that creation was successfully completed
	// according to the client which is in charge of what constitutes being
	// fully "Created" (aka initialized)
	Created time.Time `yaml:"created"`

	// Invoke defines hints for use when invoking this function.
	// See Client.Invoke for usage.
	Invoke string `yaml:"invoke,omitempty" jsonschema:"enum=http,enum=cloudevent"`

	// Build defines the build properties for a function
	Build BuildSpec `yaml:"build,omitempty"`

	// Run defines the runtime properties for a function
	Run RunSpec `yaml:"run,omitempty"`

	// Deploy defines the deployment properties for a function
	Deploy DeploySpec `yaml:"deploy,omitempty"`

	// Scale defines autoscaling configuration for the function.
	Scale *ScaleOptions `yaml:"scale,omitempty"`

	Local Local `yaml:"-"`
}

// KnativeSubscription
type KnativeSubscription struct {
	Source  string            `yaml:"source"`
	Filters map[string]string `yaml:"filters,omitempty"`
}

// BuildSpec
type BuildSpec struct {
	// Source is the repository the function is built from on the cluster,
	// when it is not the local directory: url, revision and dir.
	Source Source `yaml:"source,omitempty"`

	// BuilderImages define optional explicit builder images to use by
	// builder implementations in leau of the in-code defaults.  They key
	// is the builder's short name.  For example:
	// builderImages:
	//   pack: example.com/user/my-pack-node-builder
	//   s2i: example.com/user/my-s2i-node-builder
	BuilderImages map[string]string `yaml:"builderImages,omitempty"`

	// Optional list of buildpacks to use when building the function
	Buildpacks []string `yaml:"buildpacks,omitempty"`

	// Builder is the name of the subsystem that will complete the underlying
	// build (pack, s2i, etc)
	Builder string `yaml:"builder,omitempty" jsonschema:"enum=pack,enum=s2i"`

	// Build Env variables to be set
	BuildEnvs Envs `yaml:"buildEnvs,omitempty"`

	// PVCSize specifies the size of persistent volume claim used to store function
	// when using deployment and remote build process (only relevant when Remote is true).
	PVCSize string `yaml:"pvcSize,omitempty"`

	// RemoteStorageClass specifies the storage class to use for the volume used
	// on-cluster during when built remotely.
	RemoteStorageClass string `yaml:"remoteStorageClass,omitempty"`

	// Image stores last built image name NOT in func.yaml, but instead
	// in .func/built-image
	Image string `yaml:"-"`

	// BaseImage defines an override for the function to be built upon (host builder only)
	BaseImage string `yaml:"baseImage,omitempty"`

	// Mounts used in build phase. This is useful in particular for paketo bindings.
	Mounts []MountSpec `yaml:"volumes,omitempty"`
}

type MountSpec struct {
	// Path on the local machine
	Source string `yaml:"hostPath"`
	// Path in the build container
	Destination string `yaml:"path"`
}

// KafkaConfig specifies the Kafka event source configuration.
// When set, the runtime consumes messages from Kafka and delivers them
// as CloudEvents to the function's handler.
type KafkaConfig struct {
	Brokers          string     `yaml:"brokers" jsonschema:"description=Comma-separated list of Kafka broker addresses"`
	Topic            string     `yaml:"topic" jsonschema:"description=Kafka topic to consume from"`
	ConsumerGroup    string     `yaml:"consumerGroup" jsonschema:"description=Kafka consumer group ID"`
	SecurityProtocol string     `yaml:"securityProtocol,omitempty" jsonschema:"description=Security protocol: PLAINTEXT SSL SASL_PLAINTEXT or SASL_SSL,enum=PLAINTEXT,enum=SSL,enum=SASL_PLAINTEXT,enum=SASL_SSL"`
	TLS              *KafkaTLS  `yaml:"tls,omitempty" jsonschema:"description=TLS configuration for SSL or SASL_SSL"`
	SASL             *KafkaSASL `yaml:"sasl,omitempty" jsonschema:"description=SASL authentication for SASL_PLAINTEXT or SASL_SSL"`

	// Delivery tunes how a consumed record is delivered to the function
	// (retry budget, backoff, per-attempt timeout). Optional; when unset the
	// runtime applies its own defaults.
	Delivery *DeliverySpec `yaml:"delivery,omitempty" jsonschema:"description=Tunes delivery of consumed records to the function (retry budget / backoff / per-attempt timeout)"`
}

// DeliverySpec configures how a consumed event is delivered to the function.
// Field names and semantics mirror Knative's DeliverySpec so the on-cluster
// vocabulary is consistent. It is a standalone type (not inlined into
// KafkaConfig) so other event sources can reuse it later.
//
// Every field is optional; an unset field is not injected into the runtime, so
// the runtime applies its own default. The defaults reproduce the behavior from
// before this block existed: unlimited exponential retries from 100ms to 30s,
// with a 30s per-attempt timeout.
type DeliverySpec struct {
	// Retry is the number of retries AFTER the first delivery attempt (so total
	// attempts = retry + 1). A nil value (field omitted) means unlimited retries;
	// 0 means a single attempt with no retry. A pointer is used so the "unset =
	// unlimited" default is distinguishable from an explicit 0.
	Retry *int `yaml:"retry,omitempty" jsonschema:"description=Retries after the first delivery attempt. Omit for unlimited; 0 means a single attempt with no retry.,minimum=0"`
	// BackoffPolicy is how the inter-retry delay grows: exponential (default) or
	// linear.
	BackoffPolicy string `yaml:"backoffPolicy,omitempty" jsonschema:"description=How the inter-retry delay grows: exponential (default) or linear,enum=exponential,enum=linear"`
	// BackoffDelay is the base inter-retry delay as a Go duration (default 100ms).
	BackoffDelay string `yaml:"backoffDelay,omitempty" jsonschema:"description=Base inter-retry delay as a Go duration e.g. 100ms (default 100ms)"`
	// BackoffMaxDelay caps the computed inter-retry delay as a Go duration
	// (default 30s).
	BackoffMaxDelay string `yaml:"backoffMaxDelay,omitempty" jsonschema:"description=Maximum inter-retry delay as a Go duration e.g. 30s (default 30s)"`
	// Timeout is the per-attempt request timeout as a Go duration (default 30s).
	Timeout string `yaml:"timeout,omitempty" jsonschema:"description=Per-attempt request timeout as a Go duration e.g. 30s (default 30s)"`
}

// defaultDeliveryBackoffDelay and defaultDeliveryBackoffMaxDelay are the base
// and maximum inter-retry delays the runtime applies when the respective field
// is omitted. They are duplicated here (the runtime sidecar is a separate
// module/repo) only to let ValidateKafkaDelivery reject a locally-detectable
// contradiction -- e.g. an explicit backoffDelay above the default
// backoffMaxDelay -- at deploy time instead of deferring it to a runtime
// startup failure. Keep these in sync with the adapter's delivery defaults.
const (
	defaultDeliveryBackoffDelay    = 100 * time.Millisecond
	defaultDeliveryBackoffMaxDelay = 30 * time.Second
)

type KafkaTLS struct {
	CACert     string `yaml:"caCert,omitempty" jsonschema:"description=Path to CA certificate PEM file for verifying broker certificate"`
	ClientCert string `yaml:"clientCert,omitempty" jsonschema:"description=Path to client certificate PEM file for mutual TLS"`
	ClientKey  string `yaml:"clientKey,omitempty" jsonschema:"description=Path to client private key PEM file for mutual TLS"`
	SkipVerify bool   `yaml:"skipVerify,omitempty" jsonschema:"description=Skip broker certificate verification (development only)"`
}

type KafkaSASL struct {
	Mechanism string `yaml:"mechanism,omitempty" jsonschema:"description=SASL mechanism: PLAIN SCRAM-SHA-256 or SCRAM-SHA-512. Optional; defaults to PLAIN when unset.,enum=PLAIN,enum=SCRAM-SHA-256,enum=SCRAM-SHA-512"`
	User      string `yaml:"user,omitempty" jsonschema:"description=SASL username. Supports {{ secret:name:key }} and {{ configMap:name:key }} syntax"`
	Password  string `yaml:"password,omitempty" jsonschema:"description=SASL password. Supports {{ secret:name:key }} and {{ configMap:name:key }} syntax"`
}

// EffectiveMechanism returns the SASL mechanism the function actually
// authenticates with, resolving an unset mechanism to PLAIN. Callers that wire
// the function's container env and the keda scaler both read it so the two agree
// on a single value rather than each re-deriving the default.
func (s KafkaSASL) EffectiveMechanism() string {
	if s.Mechanism == "" {
		return "PLAIN"
	}
	return s.Mechanism
}

// ValidateKafka validates run.kafka for a function invoked as invoke: it is
// only supported with invoke: cloudevent, needs brokers, a topic and a consumer
// group, and its security and delivery settings must be valid
// (ValidateKafkaSecurity, ValidateKafkaDelivery). A nil kafka has nothing to
// validate. Function.Validate runs it; it is exported for a local run, which
// validates run.kafka but not the whole function.
func ValidateKafka(kafka *KafkaConfig, invoke string) (errors []string) {
	if kafka == nil {
		return
	}
	// Kafka is language-agnostic: the runtime consumes Kafka in a sidecar and
	// delivers each record to the function as a CloudEvent over HTTP, so any
	// runtime works. The function must still be a CloudEvents handler.
	if invoke != "cloudevent" {
		errors = append(errors, "run.kafka is only supported with invoke: cloudevent")
		return
	}
	if kafka.Brokers == "" {
		errors = append(errors, "run.kafka.brokers is required when Kafka is configured")
	}
	if kafka.Topic == "" {
		errors = append(errors, "run.kafka.topic is required when Kafka is configured")
	}
	if kafka.ConsumerGroup == "" {
		errors = append(errors, "run.kafka.consumerGroup is required when Kafka is configured")
	}

	errors = append(errors, ValidateKafkaSecurity(kafka)...)
	errors = append(errors, ValidateKafkaDelivery(kafka)...)

	return
}

// ValidateKafkaDelivery validates the run.kafka.delivery portion of a
// KafkaConfig. It is exported so the keda deployer can run it as a deploy-time
// preflight (Function.Validate is skipped in on-cluster and library deploy
// flows). A nil kafka or nil delivery has nothing to validate.
//
// Only locally-checkable rules are enforced here: each value is well-formed and
// in range, and the effective backoffMaxDelay is >= the effective backoffDelay.
// The cross-check applies the runtime's defaults for an omitted side (see
// defaultDeliveryBackoffDelay / defaultDeliveryBackoffMaxDelay), so an explicit
// backoffDelay above the default backoffMaxDelay -- or a backoffMaxDelay below
// the default backoffDelay -- is caught here at deploy time rather than only at
// runtime startup.
func ValidateKafkaDelivery(kafka *KafkaConfig) (errors []string) {
	if kafka == nil || kafka.Delivery == nil {
		return
	}
	d := kafka.Delivery

	if d.Retry != nil {
		if *d.Retry < 0 {
			errors = append(errors, "run.kafka.delivery.retry must not be negative (omit it for unlimited retries)")
		} else if *d.Retry == math.MaxInt {
			// The runtime computes total attempts as retry + 1; math.MaxInt + 1
			// overflows to a negative budget, so the first failed delivery is
			// immediately treated as exhausted and the record dropped. math.MaxInt
			// is the single value that overflows, so reject exactly it (the runtime
			// rejects it too). An effectively-unlimited budget this large should
			// omit the field instead.
			errors = append(errors, fmt.Sprintf("run.kafka.delivery.retry must be less than %d (omit it for unlimited retries)", math.MaxInt))
		}
	}

	if d.BackoffPolicy != "" {
		// Deliberately stricter than the runtime, which is case-insensitive (it
		// lowercases the value before matching). We accept only the canonical
		// lowercase spellings -- the documented form and the JSON-schema enum --
		// so func.yaml stays consistent, rather than mirroring the runtime and
		// silently tolerating e.g. "Exponential".
		switch d.BackoffPolicy {
		case "exponential", "linear":
		default:
			errors = append(errors, "run.kafka.delivery.backoffPolicy must be one of: exponential, linear")
		}
	}

	baseVal, baseOK := validateDeliveryDuration("run.kafka.delivery.backoffDelay", d.BackoffDelay, &errors)
	maxVal, maxOK := validateDeliveryDuration("run.kafka.delivery.backoffMaxDelay", d.BackoffMaxDelay, &errors)
	validateDeliveryDuration("run.kafka.delivery.timeout", d.Timeout, &errors)

	// Compare effective values: a field left unset takes the runtime default, so
	// a one-sided override is still checked. Skip the comparison for a side that
	// was provided but malformed -- validateDeliveryDuration already reported it,
	// and a parse failure there would otherwise masquerade as the default.
	baseMalformed := d.BackoffDelay != "" && !baseOK
	maxMalformed := d.BackoffMaxDelay != "" && !maxOK
	if !baseMalformed && !maxMalformed {
		effBase := defaultDeliveryBackoffDelay
		if baseOK {
			effBase = baseVal
		}
		effMax := defaultDeliveryBackoffMaxDelay
		if maxOK {
			effMax = maxVal
		}
		if effMax < effBase {
			errors = append(errors, fmt.Sprintf("run.kafka.delivery.backoffMaxDelay (effective %s) must be >= run.kafka.delivery.backoffDelay (effective %s); an omitted side uses the runtime default (backoffDelay %s, backoffMaxDelay %s)", effMax, effBase, defaultDeliveryBackoffDelay, defaultDeliveryBackoffMaxDelay))
		}
	}

	return
}

// validateDeliveryDuration parses an optional Go-duration field, appending an
// error for a malformed or negative value. An empty value is valid (the field is
// optional) and reported as absent (ok=false) so the caller skips any cross-field
// comparison. It returns the parsed duration and whether a valid, non-empty value
// was present.
func validateDeliveryDuration(field, value string, errs *[]string) (time.Duration, bool) {
	if value == "" {
		return 0, false
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		*errs = append(*errs, fmt.Sprintf("%s must be a valid Go duration (e.g. 100ms, 30s)", field))
		return 0, false
	}
	if d < 0 {
		*errs = append(*errs, fmt.Sprintf("%s must not be negative", field))
		return 0, false
	}
	return d, true
}

// ValidateKafkaSecurity validates the securityProtocol/TLS/SASL portion of a
// KafkaConfig. It is exported so the keda deployer can run it as a deploy-time
// preflight (Function.Validate is skipped in on-cluster and library deploy
// flows). A nil kafka has nothing to validate and returns no errors.
func ValidateKafkaSecurity(kafka *KafkaConfig) (errors []string) {
	if kafka == nil {
		return
	}
	validProtocols := map[string]bool{"": true, "PLAINTEXT": true, "SSL": true, "SASL_PLAINTEXT": true, "SASL_SSL": true}
	if !validProtocols[kafka.SecurityProtocol] {
		errors = append(errors, "run.kafka.securityProtocol must be one of: PLAINTEXT, SSL, SASL_PLAINTEXT, SASL_SSL")
	}

	if kafka.TLS != nil {
		if kafka.SecurityProtocol != "SSL" && kafka.SecurityProtocol != "SASL_SSL" {
			errors = append(errors, "run.kafka.tls requires securityProtocol SSL or SASL_SSL")
		}
		if (kafka.TLS.ClientCert == "") != (kafka.TLS.ClientKey == "") {
			errors = append(errors, "run.kafka.tls.clientCert and run.kafka.tls.clientKey must both be set or both be empty")
		}
	}

	if (kafka.SecurityProtocol == "SASL_PLAINTEXT" || kafka.SecurityProtocol == "SASL_SSL") && kafka.SASL == nil {
		errors = append(errors, "run.kafka.sasl is required when securityProtocol is SASL_PLAINTEXT or SASL_SSL")
	}

	if kafka.SASL != nil {
		if kafka.SecurityProtocol != "SASL_PLAINTEXT" && kafka.SecurityProtocol != "SASL_SSL" {
			errors = append(errors, "run.kafka.sasl requires securityProtocol SASL_PLAINTEXT or SASL_SSL")
		}
		// mechanism is optional: EffectiveMechanism resolves an unset mechanism
		// to PLAIN for both the function container and the scaler, so the two
		// authenticate the same way with nothing set. Only a non-empty value is
		// constrained to the mechanisms both sides understand.
		if kafka.SASL.Mechanism != "" {
			validMechanisms := map[string]bool{"PLAIN": true, "SCRAM-SHA-256": true, "SCRAM-SHA-512": true}
			if !validMechanisms[kafka.SASL.Mechanism] {
				errors = append(errors, "run.kafka.sasl.mechanism must be one of: PLAIN, SCRAM-SHA-256, SCRAM-SHA-512")
			}
		}
		if kafka.SASL.User == "" {
			errors = append(errors, "run.kafka.sasl.user is required")
		}
		if kafka.SASL.Password == "" {
			errors = append(errors, "run.kafka.sasl.password is required")
		}
		errors = append(errors, validateTemplateRef("run.kafka.sasl.user", kafka.SASL.User)...)
		errors = append(errors, validateTemplateRef("run.kafka.sasl.password", kafka.SASL.Password)...)
	}

	return
}

var TemplateRefPattern = regexp.MustCompile(`^\{\{\s*(secret|configMap):([^:{}\s]+):([^:{}\s]+)\s*\}\}$`)

func validateTemplateRef(field, value string) (errors []string) {
	if strings.HasPrefix(value, "{{") && !TemplateRefPattern.MatchString(value) {
		errors = append(errors, fmt.Sprintf("%s has invalid reference format, expected {{ secret:name:key }} or {{ configMap:name:key }}", field))
	}
	return
}

// RunSpec
type RunSpec struct {
	// List of volumes to be mounted to the function
	Volumes []Volume `yaml:"volumes,omitempty"`

	// Env variables to be set
	Envs Envs `yaml:"envs,omitempty"`

	// StartTimeout specifies that this function should have a custom timeout
	// when starting. This setting is currently respected by the host runner,
	// with containerized docker runner and deployed Knative service integration
	// in development.
	StartTimeout time.Duration `yaml:"startTimeout,omitempty"`

	// Kafka configures a Kafka event source. When set, the function consumes
	// messages from the specified Kafka topic and receives them as CloudEvents.
	Kafka *KafkaConfig `yaml:"kafka,omitempty"`
}

// DeploySpec
type DeploySpec struct {
	// Namespace into which the function was deployed on supported platforms.
	Namespace string `yaml:"namespace,omitempty"`

	// Image is the deployed image including sha256
	Image string `yaml:"image,omitempty"`

	// Map containing user-supplied annotations
	// Example: { "division": "finance" }
	Annotations map[string]string `yaml:"annotations,omitempty"`

	// Options to be set on deployed function (scaling, etc.)
	Options Options `yaml:"options,omitempty"`

	// Map of user-supplied labels
	Labels []Label `yaml:"labels,omitempty"`

	// Health endpoints specified by the language pack
	HealthEndpoints HealthEndpoints `yaml:"healthEndpoints,omitempty"`

	// ServiceAccountName is the name of the service account used for the
	// function pod. The service account must exist in the namespace to
	// succeed.
	// More info: https://kubernetes.io/docs/tasks/configure-pod-container/configure-service-account/
	ServiceAccountName string `yaml:"serviceAccountName,omitempty"`

	// ImagePullSecret is the name of a Secret in the same namespace used
	// for pulling the function's container image from a private registry.
	// More info: https://kubernetes.io/docs/tasks/configure-pod-container/pull-image-private-registry/
	ImagePullSecret string `yaml:"imagePullSecret,omitempty"`

	// Deployer records the deployer the Function is CURRENTLY DEPLOYED:
	// observed state, written after successful deployment, and cleared on
	// undeploy alongside Namespace.
	Deployer string `yaml:"deployer,omitempty" jsonschema:"enum=knative,enum=raw,enum=keda"`

	Subscriptions []KnativeSubscription `yaml:"subscriptions,omitempty"`

	// ManagementDisabled disables automatic creation/update of a Function CR
	// for operator management after deploy. The zero value (false) means
	// the function is managed by default when the func-operator is installed.
	ManagementDisabled bool `yaml:"managementDisabled,omitempty"`

	// Expose records the external exposure mode CURRENTLY applied on the
	// cluster for raw/keda (observed state). Written after successful deploy,
	// cleared on undeploy alongside Namespace and Deployer. Empty means
	// cluster-local (or never exposed). User intent lives on Function.Expose.
	Expose string `yaml:"expose,omitempty" jsonschema:"enum=route,enum=none,enum="`

	// ScalerType records the KEDA scaler CURRENTLY provisioned on the cluster
	// ("http" or "kafka"), observed state written after a successful keda deploy
	// and cleared on undeploy alongside Namespace and Deployer. Empty for
	// deployers with no scaler concept. User intent is derived from
	// Function.Scale.KEDA.Triggers. Used by the scaler-switch gate in
	// Client.Deploy.
	ScalerType string `yaml:"scalerType,omitempty" jsonschema:"enum=http,enum=kafka,enum="`
}

// HealthEndpoints specify the liveness and readiness endpoints for a Runtime
type HealthEndpoints struct {
	Liveness  string `yaml:"liveness,omitempty"`
	Readiness string `yaml:"readiness,omitempty"`
}

// BuildConfig defines builders and buildpacks
type BuildConfig struct {
	Buildpacks    []string          `yaml:"buildpacks,omitempty"`
	BuilderImages map[string]string `yaml:"builderImages,omitempty"`
}

// NewFunctionWith defaults as provided.
func NewFunctionWith(defaults Function) Function {
	// Deprecated:  these defaults should be used directly from their
	// in-code static defaults, config, etc. A function struct is used to hold
	// overrides (eg. use PVCSize X instead of the default), and to record the
	// results of operations (eg. the function was deployed with image Y).
	if defaults.SpecVersion == "" {
		defaults.SpecVersion = LastSpecVersion()
	}
	if defaults.Template == "" {
		defaults.Template = DefaultTemplate
	}
	if defaults.Build.BuilderImages == nil {
		defaults.Build.BuilderImages = make(map[string]string)
	}
	if defaults.Deploy.Annotations == nil {
		defaults.Deploy.Annotations = make(map[string]string)
	}
	return defaults
}

// NewFunction from a given path.
// Invalid paths, or no function at path are errors.
// Syntactic errors are returned immediately (yaml unmarshal errors).
// Functions which are syntactically valid are also then logically validated.
// Functions from earlier versions are brought up to current using migrations.
// Migrations are run prior to validators such that validation can omit
// concerning itself with backwards compatibility. Migrators must therefore
// selectively consider the minimal validation necessary to enable migration.
func NewFunction(root string) (f Function, err error) {
	f.Build.BuilderImages = make(map[string]string)
	f.Deploy.Annotations = make(map[string]string)

	// Path defaults to current working directory, and if provided explicitly
	// Path must exist and be a directory
	if root == "" {
		if root, err = os.Getwd(); err != nil {
			return
		}
	}
	if root, err = filepath.Abs(root); err != nil {
		return
	}
	f.Root = root // path is not persisted, as this is the purview of the FS

	// Path must exist and be a directory
	fd, err := os.Stat(root)
	if err != nil {
		return f, err
	}
	if !fd.IsDir() {
		return f, fmt.Errorf("function path must be a directory")
	}

	// If no func.yaml in directory, return the default function which will
	// have f.Initialized() == false
	var filename = filepath.Join(root, FunctionFile)
	if _, err = os.Stat(filename); err != nil {
		if os.IsNotExist(err) {
			err = nil
		}
		return
	}

	// Path is valid and func.yaml exists: load it
	bb, err := os.ReadFile(filename)
	if err != nil {
		return
	}
	var functionMarshallingError error
	var functionMigrationError error
	marshallingErr := yaml.Unmarshal(bb, &f)
	if marshallingErr != nil {
		functionMarshallingError = formatUnmarshalError(marshallingErr) // human-friendly unmarshalling errors
	}
	specVersion := f.SpecVersion
	if f, err = f.Migrate(); err != nil {
		functionMigrationError = err
	}
	// Return errors to the user. include marshalling error if present
	if functionMigrationError != nil || (marshallingErr != nil && !isLegacyTypeError(marshallingErr, specVersion)) {
		//returning both  migrations and marshalling errors to the user
		errorText := "Error: \n"
		if functionMarshallingError != nil {
			errorText += "Marshalling: " + functionMarshallingError.Error()
		}
		if functionMigrationError != nil {
			errorText += "\n" + "Migration: " + functionMigrationError.Error()
		}
		return Function{}, errors.New(errorText)
	}

	f.Local, err = f.newLocal()
	if err != nil {
		return
	}
	// ---- LOCAL SETTINGS - STUFF NOT IN FUNC.YAML ---- //

	f.Build.Image, err = f.getLastBuiltImage()

	return
}

func isLegacyTypeError(err error, specVersion string) bool {
	var typeError *yaml.TypeError
	if !errors.As(err, &typeError) {
		return false
	}
	if specVersion != "" {
		if v, err := semver.Parse(specVersion); err != nil || v.GTE(semver.MustParse("0.34.0")) {
			return false
		}
	}
	for _, e := range typeError.Errors {
		if !strings.Contains(e, "cannot unmarshal !!str ") || !strings.HasSuffix(e, " into functions.BuildSpec") {
			return false
		}
	}
	return true
}

// Validate function is logically correct, returning a bundled, and quite
// verbose, formatted error detailing any issues. Where the function lives is
// not part of its correctness: a function read from a git repository has no
// Root, which Write requires.
func (f Function) Validate() error {
	// Validate scale against the effective deployer. The CLI resolves it
	// before Validate runs, but other callers (the tekton pipeline provider,
	// library consumers) may call Validate with the intent still empty on a
	// function last deployed as keda/raw -- resolving here keeps the
	// deployer-specific scale rules (e.g. keda's max) consistent regardless
	// of caller.
	scaleDeployer := deployers.Resolve(f.Deployer, f.Deploy.Deployer)

	var ctr int
	errs := [][]string{
		validateVolumes(f.Run.Volumes),
		ValidateBuildEnvs(f.Build.BuildEnvs),
		ValidateEnvs(f.Run.Envs),
		validateOptions(f.Deploy.Options),
		ValidateScale(f.Scale, scaleDeployer, f.Run.Kafka),
		ValidateLabels(f.Deploy.Labels),
		validateSource(f.Build.Source),
		ValidateKafka(f.Run.Kafka, f.Invoke),
		validateExpose(f.Deploy.Expose, f.Expose),
	}

	var b strings.Builder
	fmt.Fprintf(&b, "'%v' contains errors:", FunctionFile)

	for _, ee := range errs {
		if len(ee) > 0 {
			b.WriteString("\n") // Precede each group of errors with a linebreak
		}
		for _, e := range ee {
			ctr++
			b.WriteString("\t" + e)
		}
	}

	if ctr == 0 {
		return nil // Return nil if there were no validation errors.
	}

	return errors.New(b.String())
}

var envPattern = regexp.MustCompile(`^{{\s*(\w+)\s*:(\w+)\s*}}$`)

// Interpolate Env slice
// Values with no special format are preserved as simple values.
// Values which do include the interpolation format (begin with {{) but are not
// keyed as "env" are also preserved as is.
// Values properly formatted as {{ env:NAME }} are interpolated (substituted)
// with the value of the local environment variable "NAME", and an error is
// returned if that environment variable does not exist.
func Interpolate(ee []Env) (map[string]string, error) {
	envs := make(map[string]string, len(ee))
	for _, e := range ee {
		// Assert non-nil name.
		if e.Name == nil {
			return envs, errors.New("env name may not be nil")
		}
		// Nil value indicates the resultant map should not include this env var.
		if e.Value == nil {
			continue
		}
		k, v := *e.Name, *e.Value

		// Simple Values are preserved.
		// If not prefixed by {{, no interpolation required (simple value)
		if !strings.HasPrefix(v, "{{") {
			envs[k] = v // no interpolation required.
			continue
		}

		// Values not matching the interpolation pattern are preserved.
		// If not in the form "{{ env:XYZ }}" then return the value as-is for
		//                     0  1   2   3
		// possible match and interpolation in different ways.
		parts := envPattern.FindStringSubmatch(v)
		if len(parts) <= 2 || parts[1] != "env" {
			envs[k] = v
			continue
		}

		// Properly formatted local env var references are interpolated.
		localName := parts[2]
		localValue, ok := os.LookupEnv(localName)
		if !ok {
			return envs, fmt.Errorf("expected environment variable '%v' not found", localName)
		}
		envs[k] = localValue
	}
	return envs, nil
}

// nameFromPath returns the default name for a function derived from a path.
// This consists of the last directory in the given path, if derivable (empty
// paths, paths consisting of all slashes, etc. return the zero value "")
func nameFromPath(path string) string {
	pathParts := strings.Split(strings.TrimRight(path, string(os.PathSeparator)), string(os.PathSeparator))
	return pathParts[len(pathParts)-1]
	/* the above may have edge conditions as it assumes the trailing value
	 * is a directory name.  If errors are encountered, we _may_ need to use the
	 * inbuilt logic in the std lib and either check if the path indicated is a
	 * directory (appending slash) and then run:
					 base := filepath.Base(filepath.Dir(path))
					 if base == string(os.PathSeparator) || base == "." {
									 return "" // Consider it underivable: string zero value
					 }
					 return base
	*/
}

// MarshalFuncYaml serializes the function in the exact form Write persists to
// func.yaml: the schema header followed by the YAML document. Used by Write
// and by direct-upload remote build which use this in-memory serialization
// of func.yaml instead of the on-disk one (which can be outdated via flag
// overrides, namespace/cluster resolution...).
//
// Unlike Write, this does not call Validate: the upload path must serialize
// unconditionally. Caller is responsible for validation => f.Validate()
func (f Function) MarshalFuncYaml() ([]byte, error) {
	bb, err := yaml.Marshal(&f)
	if err != nil {
		return nil, err
	}
	schemaURI := funcYamlSchemaURI()
	header := fmt.Sprintf(`# $schema: %s
# yaml-language-server: $schema=%s
`, schemaURI, schemaURI)
	return append([]byte(header), bb...), nil
}

// Write Function struct (metadata) to Disk at f.Root
func (f Function) Write() (err error) {
	if f.Root == "" {
		return ErrRootRequired
	}
	// Skip writing (and dirtying the work tree) if there were no modifications.
	f1, _ := NewFunction(f.Root)
	if reflect.DeepEqual(f, f1) {
		return
	}

	// Do not write invalid functions
	if err = f.Validate(); err != nil {
		return
	}

	// Write
	var bb []byte
	if bb, err = f.MarshalFuncYaml(); err != nil {
		return
	}
	// TODO: open existing file for writing, such that existing permissions
	// are preserved?
	if err = os.WriteFile(filepath.Join(f.Root, FunctionFile), bb, 0644); err != nil {
		return err
	}

	// Write local settings
	err = ensureRunDataDir(f.Root)
	if err != nil {
		return
	}
	if bb, err = yaml.Marshal(&f.Local); err != nil {
		return
	}
	localConfigPath := filepath.Join(f.Root, RunDataDir, RunDataLocalFile)

	if err = os.WriteFile(localConfigPath, bb, 0644); err != nil {
		return
	}

	// Write built image to .func
	err = f.WriteRuntimeBuiltImage(false)
	return
}

func funcYamlSchemaURI() string {
	var (
		ref  = "main"
		kver semver.Version
		err  error
	)
	kver, err = semver.Parse(strings.TrimPrefix(version.Kver, "knative-v"))
	if err == nil {
		ref = fmt.Sprintf("release-%d.%d", kver.Major, kver.Minor)
	} else {
		if version.Hash != "" {
			ref = version.Hash
		}
	}

	return fmt.Sprintf("https://raw.githubusercontent.com/knative/func"+
		"/%s/schema/func_yaml-schema.json", ref)
}

type stampOptions struct{ journal bool }
type stampOption func(o *stampOptions)

// WithStampJournaling is a Stamp option which causes the stamp logfile
// to be created with a timestamp prefix.  This has the effect of creating
// a stamp journal, useful for debugging.  The default behavior is to only
// retain the most recent log file as "built.log".
func WithStampJournal() stampOption {
	return func(o *stampOptions) {
		o.journal = true
	}
}

// Stamp a function as being built.
//
// This is a performance optimization used when updates to the
// function are known to have no effect on its built container. This
// stamp is checked before certain operations, and if it has been updated,
// the build can be skipped.  If in doubt, just use .Write only.
//
// Updates the build stamp at .func/built-hash (and the log
// at .func/built.log) to reflect the current state of the filesystem.
// Note that the caller should call .Write first to flush any changes to the
// function in-memory to the filesystem prior to calling stamp.
//
// The runtime data directory .func is created in the function root if
// necessary.
func (f Function) Stamp(oo ...stampOption) (err error) {
	options := &stampOptions{}
	for _, o := range oo {
		o(options)
	}
	if err = ensureRunDataDir(f.Root); err != nil {
		return
	}

	// Calculate the hash and a logfile of what comprised it
	var hash, log string
	if hash, log, err = Fingerprint(f.Root); err != nil {
		return
	}

	// Write out the hash
	if err = os.WriteFile(filepath.Join(f.Root, RunDataDir, BuiltHash), []byte(hash), 0644); err != nil {
		return
	}

	// Write out the logfile, optionally timestamped for retention.
	logfileName := "built.log"
	if options.journal {
		logfileName = timestamp(logfileName)
	}
	logfile, err := os.Create(filepath.Join(f.Root, RunDataDir, logfileName))
	if err != nil {
		return
	}
	defer logfile.Close()
	_, err = fmt.Fprintln(logfile, log)
	return
}

// timestamp returns the given string prefixed with a microsecond-precision
// timestamp followed by a dot.
// YYYYMMDDHHMMSS.$nanosecond.$s
func timestamp(s string) string {
	t := time.Now()
	return fmt.Sprintf("%s.%09d.%s", t.Format("20060102150405"), t.Nanosecond(), s)
}

// Initialized returns if the function has been initialized.
// Any errors are considered failure (invalid or inaccessible root, config file, etc).
func (f Function) Initialized() bool {
	return !f.Created.IsZero()
}

// HasScaffolding returns true if the function runtime supports scaffolding.
// Scaffoldable runtimes (go, python) require a generated main wrapper to build.
func (f Function) HasScaffolding() bool {
	return f.Runtime == "go" || f.Runtime == "python"
}

// WarnIfLegacyS2IScaffolding writes a warning to 'w' when a legacy
// .s2i/bin/assemble file is present at the function root of a scaffolded
// runtime (go/python). This file was previously generated by func (see
// https://github.com/knative/func/pull/3436) and can interfere with other
// builders (mostly just pack).
func WarnIfLegacyS2IScaffolding(f Function, w io.Writer) {
	// A function without a Root has no working tree to inspect.
	if !f.HasScaffolding() || f.Root == "" {
		return
	}
	legacyAssemble := filepath.Join(f.Root, ".s2i", "bin", "assemble")
	if _, err := os.Stat(legacyAssemble); err == nil {
		fmt.Fprint(w, "Warning: a '.s2i/bin/assemble' file was detected at the function root. "+
			"This appears to be leftover func-generated scaffolding from older cli builds. "+
			"It may interfere with newer builds. "+
			"Please remove the '.s2i/' directory from your function root.\n")
	}
}

// LabelsMap combines default labels with the labels slice provided.
// It will the resulting slice with ValidateLabels and return a key/value map.
//   - key: EXAMPLE1                            # Label directly from a value
//     value: value1
//   - key: EXAMPLE2                            # Label from the local ENV var
//     value: {{ env:MY_ENV }}
func (f Function) LabelsMap() (map[string]string, error) {
	for i, label := range f.Deploy.Labels {
		if label.Key != nil && (*label.Key == fnlabels.FunctionNameKey || *label.Key == fnlabels.FunctionRuntimeKey) {
			return nil, fmt.Errorf("label entry #%d has reserved key %q: default label applied automatically", i, *label.Key)
		}
	}

	if err := ValidateLabels(f.Deploy.Labels); len(err) != 0 {
		return nil, errors.New(strings.Join(err, " "))
	}

	defaultLabels := []Label{
		{
			Key:   ptr.String(fnlabels.FunctionNameKey),
			Value: ptr.String(f.Name),
		},
		{
			Key:   ptr.String(fnlabels.FunctionRuntimeKey),
			Value: ptr.String(f.Runtime),
		},
	}

	labels := append(defaultLabels, f.Deploy.Labels...)

	l := map[string]string{}
	for _, label := range labels {
		if label.Value == nil {
			l[*label.Key] = ""
		} else {
			if strings.HasPrefix(*label.Value, "{{") {
				// env variable format is validated above in ValidateLabels
				match := regLocalEnv.FindStringSubmatch(*label.Value)
				l[*label.Key] = os.Getenv(match[1])
			} else {
				l[*label.Key] = *label.Value
			}
		}
	}

	return l, nil
}

// ImageName returns a full image name (OCI container tag) for the
// Function based off of the Function's `Registry` member plus `Name`.
// Used to calculate the final value for .Deploy.Image when none is provided
// explicitly.
//
// form:    [registry]/[user]/[function]:latest
// example: quay.io/alice/my.function.name:latest
//
// Also nested namespaces should be supported:
// form:    [registry]/[parent]/[user]/[function]:latest
// example: quay.io/project/alice/my.function.name:latest
//
// Registry values which only contain a single token are presumed to
// indicate the namespace at the default registry.
func (f Function) ImageName() (image string, err error) {
	if f.Registry == "" {
		return "", ErrRegistryRequired
	}
	if f.Name == "" {
		return "", ErrNameRequired
	}

	f.Registry = strings.Trim(f.Registry, "/") // too defensive?

	// Explicitly append :latest tag.  We expect source control to drive
	// versioning, rather than rely on image tags with explicitly pinned version
	// numbers, as is seen in many serverless solutions.  This will be updated
	// to branch name when we add source-driven canary/ bluegreen deployments.
	// For pinning to an exact container image, see ImageWithDigest
	refStr := f.Registry + "/" + f.Name + ":latest"

	ref, err := name.ParseReference(refStr)
	if err != nil {
		return "", fmt.Errorf("%w: cannot determine function image: %v", ErrInvalidRegistry, err)
	}

	return ref.Name(), nil
}

// Format yaml unmarshall error to be more human friendly.
func formatUnmarshalError(err error) error {
	var (
		e      = err.Error()
		rxp    = regexp.MustCompile(`field (\S+) not found in type .*`)
		header = fmt.Sprintf("'%v' is not valid:\n", FunctionFile)
	)

	e = rxp.ReplaceAllString(e, `unknown field "$1"`)
	if strings.HasPrefix(e, "yaml: unmarshal errors:") {
		e = strings.Replace(e, "yaml: unmarshal errors:\n", header, 1)
	} else if strings.HasPrefix(e, "yaml:") {
		e = strings.Replace(e, "yaml: ", header+"  ", 1)
	}

	return errors.New(e)
}

// Regex used during instantiation and validation of various function fields
// by labels, envs, options, etc.
var (
	regWholeSecret      = regexp.MustCompile(`^{{\s*secret:((?:\w|['-]\w)+)\s*}}$`)
	regKeyFromSecret    = regexp.MustCompile(`^{{\s*secret:((?:\w|['-]\w)+):([-._a-zA-Z0-9]+)\s*}}$`)
	regWholeConfigMap   = regexp.MustCompile(`^{{\s*configMap:((?:\w|['-]\w)+)\s*}}$`)
	regKeyFromConfigMap = regexp.MustCompile(`^{{\s*configMap:((?:\w|['-]\w)+):([-._a-zA-Z0-9]+)\s*}}$`)
	regLocalEnv         = regexp.MustCompile(`^{{\s*env:(\w+)\s*}}$`)
)

// Built returns true if the function is considered built.
// Note that this only considers the function as it exists on-disk at
// f.Root.
func (f Function) Built() bool {
	// If there is no build stamp, it is not built.
	stamp := f.BuildStamp()
	if stamp == "" {
		return false
	}

	// Calculate the current filesystem hash and see if it has changed.
	//
	// If this comparison returns true, the Function has a populated image,
	// existing buildstamp, and the calculated fingerprint has not changed.
	//
	// It's a pretty good chance the thing doesn't need to be rebuilt, though
	// of course filesystem racing conditions do exist, including both direct
	// source code modifications or changes to the image cache.
	hash, _, err := Fingerprint(f.Root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error calculating function's fingerprint: %v\n", err)
		return false
	}

	if stamp != hash {
		return false
	}

	// Special case of registry change on a subsequent deploy attempt should
	// result in unbuilt image, forcing a rebuild if possible
	// Example: Deploy with image using registry X. Then subsequently deploy with
	// --registry=Y, changing registry resulting in unmatched Registry and Build.Image.

	// If f.Image is specified, registry is overridden -- meaning its not taken into
	// consideration and can be different from actually built image.
	buildImage := f.Build.Image
	fRegistry := f.Registry
	if !strings.Contains(buildImage, fRegistry) && f.Image == "" {
		fmt.Fprintf(os.Stderr, "Warning: registry '%s' does not match currently built image '%s' and no direct image override was provided via --image\n", f.Registry, f.Build.Image)
		return false
	}
	return true
}

// BuildStamp accesses the current build stamp for the function.
// Unbuilt functions return empty string.
func (f Function) BuildStamp() string {
	path := filepath.Join(f.Root, RunDataDir, BuiltHash)
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

// localSettings returns the local settings set for the function
func (f Function) newLocal() (localConfig Local, err error) {
	err = ensureRunDataDir(f.Root)
	if err != nil {
		return
	}
	localSettingsPath := filepath.Join(f.Root, RunDataDir, RunDataLocalFile)
	if _, err = os.Stat(localSettingsPath); os.IsNotExist(err) {
		err = nil
		return
	}
	b, err := os.ReadFile(localSettingsPath)
	if err != nil {
		return
	}

	err = yaml.Unmarshal(b, &localConfig)
	return
}

// WriteRuntimeBuiltImage writes built image name into runtime metadata
// directory (.func/) from f.Build.Image
func (f Function) WriteRuntimeBuiltImage(verbose bool) error {
	path := filepath.Join(f.Root, RunDataDir, BuiltImage)

	// don't write if empty (not built)
	if f.Build.Image == "" {
		return nil
	}

	if verbose {
		fmt.Printf("Writing built image: '%s' at path: '%s'\n", f.Build.Image, path)
	}

	return os.WriteFile(path, []byte(f.Build.Image), 0644)
}

// getLastBuiltImage reads .func/built-image and returns its value or empty string
// if the file doesn't exist (not built yet). Other errors are returned as usual.
func (f Function) getLastBuiltImage() (string, error) {
	path := filepath.Join(f.Root, RunDataDir, BuiltImage)
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}

	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// ImageNameWithDigest works with f.Build.Image and image digest. if the func
// parameter newDigest is empty, just return the image name as is.
// TODO: This function is a temporary one for a workaround for a current
// solution on how the image digest is fetched (which is during/after Push).
// Image digest should be gotten from imageID right after building the Function.
// PS: I think that imageID item contains "sha256:[digest]"
func (f Function) ImageNameWithDigest(newDigest string) string {
	if newDigest == "" {
		return f.Build.Image
	}
	image := f.Build.Image
	if image == "" {
		return ""
	}

	// overwrite current digest
	shaIndex := strings.Index(image, "@sha256:")
	if shaIndex > 0 {
		return image[:shaIndex] + "@" + newDigest
	}

	// image doesn't have a digest yet == image not pushed yet
	//parse f.Build.Image to separate its name and tag
	lastSlashIdx := strings.LastIndexAny(image, "/")
	imageAsBytes := []byte(image)
	part1 := string(imageAsBytes[:lastSlashIdx+1])
	part2 := string(imageAsBytes[lastSlashIdx+1:])
	// Remove tag from the image name and append SHA256 hash instead
	return part1 + strings.Split(part2, ":")[0] + "@" + newDigest
}
