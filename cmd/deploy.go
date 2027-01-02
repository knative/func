package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/AlecAivazis/survey/v2"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/ory/viper"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"k8s.io/apimachinery/pkg/api/resource"
	"knative.dev/client/pkg/util"
	"knative.dev/func/cmd/common"
	"knative.dev/func/pkg/builders"
	"knative.dev/func/pkg/config"
	"knative.dev/func/pkg/deployers"
	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/k8s"
	"knative.dev/func/pkg/keda"
	"knative.dev/func/pkg/knative"
	"knative.dev/func/pkg/utils"
)

func NewDeployCmd(newClient ClientFactory) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "deploy",
		Short: "Deploy a function",
		Long: `
NAME
	{{rootCmdUse}} deploy - Deploy a function

SYNOPSIS
	{{rootCmdUse}} deploy [-R|--remote] [-r|--registry] [-i|--image] [-n|--namespace]
	             [-e|--env] [-s|--source] [-t|--revision] [-d|--source-dir]
	             [--build] [-b|--builder] [--builder-image] [-u|--push]
	             [--domain] [--platform] [--build-timestamp] [--pvc-size]
	             [--service-account] [-p|--path] [-c|--confirm] [-v|--verbose]
	             [--registry-insecure] [--registry-authfile] [--remote-storage-class]

DESCRIPTION

	Deploys a function to the currently configured Knative-enabled cluster.

	By default the function in the current working directory is deployed, or at
	the path defined by --path.

	A function which was previously deployed will be updated when re-deployed.

	The function is built into a container for transport to the destination
	cluster by way of a registry.  Therefore --registry must be provided or have
	previously been configured for the function. This registry is also used to
	determine the final built image tag for the function.  This final image name
	can be provided explicitly using --image, in which case it is used in place
	of --registry.

	To run deploy using an interactive mode, use the --confirm (-c) option.
	This mode is useful for the first deployment in particular, since subsequent
	deployments remember most of the settings provided.

	Building
	  By default the function will be built if it has not yet been built, or if
	  changes are detected in the function's source.  The --build flag can be
	  used to override this behavior and force building either on or off.

	Pushing
	  By default the function's image will be pushed to the configured container
	  registry after being successfully built.  The --push flag can be used
	  to disable pushing.  This could be used, for example, to trigger a redeploy
	  of a service without needing to build, or even have the container available
	  locally with '{{rootCmdUse}} deploy --build=false --push=false'.

	Remote
	  Building and pushing (deploying) is by default run on localhost.  This
	  process can also be triggered to run remotely in a Tekton-enabled cluster.
	  The --remote flag indicates that a build and deploy pipeline should be
	  invoked in the remote.  Deploying with '{{rootCmdUse}} deploy --remote' will
	  send the function's source code to be built and deployed by the cluster,
	  eliminating the need for a local container engine.  To trigger deployment
	  of a git repository instead of local source, combine with '--source':
	  '{{rootCmdUse}} deploy --remote --source=git.example.com/alice/f.git'
	  A branch, tag or commit is given with '--revision':
	  '{{rootCmdUse}} deploy --remote --source=git.example.com/alice/f.git --revision=v1.2.0'
	  The function is then read from the repository, so no local copy is
	  needed, and nothing is written locally: to change the function, clone
	  the repository, edit it and deploy the working tree.  Choose the
	  directory within the repository with '--source-dir'.  The function is
	  deployed as configured by the func.yaml committed there: of the flags
	  which configure a function, only '--builder', '--registry',
	  '--registry-insecure' and '--namespace' apply, the latter only if the
	  func.yaml names no other namespace.  A repository set in the local
	  func.yaml (build.source) instead of with '--source' is built with the
	  local function's settings.

	Domain
	  When deploying, a function's route is automatically generated using the
	  default domain with which the target platform has been configured.  The
	  optional flag --domain can be used to choose this domain explicitly for
	  clusters which have been configured with support for function domain
	  selectors. Note that the domain specified must be one of those configured
	  or the flag will be ignored.

	  With '--expose=route' (raw and keda deployers on OpenShift) the domain
	  is used verbatim as the Route's hostname. DNS (pointing the name at the
	  cluster's router) and the TLS certificate (e.g. via cert-manager, whose
	  injected certificate deploys preserve) are the user's responsibility;
	  until both exist the name does not resolve or serves the router's
	  default certificate.

EXAMPLES

	o Deploy the function
	  $ {{rootCmdUse}} deploy

	o Deploy the function using interactive prompts. This is useful for the first
	  deployment, since most settings will be remembered for future deployments.
	  $ {{rootCmdUse}} deploy -c

	o Deploy the function in the current working directory.
	  The function image will be pushed to "ghcr.io/alice/<Function Name>"
	  $ {{rootCmdUse}} deploy --registry ghcr.io/alice

	o Deploy the function in the current working directory, manually specifying
	  the final image name and target cluster namespace.
	  $ {{rootCmdUse}} deploy --image ghcr.io/alice/myfunc --namespace myns

	o Deploy the current function's source code by sending it to the cluster to
	  be built and deployed:
	  $ {{rootCmdUse}} deploy --remote

	o Trigger a remote deploy, which instructs the cluster to build and deploy
	  the function in the specified git repository.
	  $ {{rootCmdUse}} deploy --remote --source=https://example.com/alice/myfunc.git

	o Deploy the function, rebuilding the image even if no changes have been
	  detected in the local filesystem (source).
	  $ {{rootCmdUse}} deploy --build

	o Deploy without rebuilding, even if changes have been detected in the
	  local filesystem.
	  $ {{rootCmdUse}} deploy --build=false

	o Redeploy a function which has already been built and pushed. Works without
	  the use of a local container engine.  For example, if the function was
	  manually deleted from the cluster, it can be quickly redeployed with:
	  $ {{rootCmdUse}} deploy --build=false --push=false

`,
		SuggestFor: []string{"delpoy", "deplyo"},
		PreRunE: bindEnv("build", "build-timestamp", "builder", "builder-image",
			"base-image", "confirm", "domain", "env", "revision", "source-dir",
			"source", "image", "image-pull-secret", "management-disabled",
			"namespace", "path", "platform", "push", "pvc-size", "service-account",
			"deployer", "expose", "registry", "registry-insecure", "registry-authfile",
			"remote", "username", "password", "token", "verbose", "remote-storage-class"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return wrapRegistryRequiredError(runDeploy(cmd, newClient), "deploy")
		},
	}

	// Global Config
	cfg, err := config.NewDefault()
	if err != nil {
		fmt.Fprintf(cmd.OutOrStdout(), "error loading config at '%v'. %v\n", config.File(), err)
	}

	// Function Context
	f, _ := fn.NewFunction(effectivePath())
	if f.Initialized() {
		cfg = cfg.Apply(f)
	}

	// Flags
	//
	// Globally-Configurable Flags:
	// Options whose value may be defined globally may also exist on the
	// contextually relevant function; but sets are flattened via cfg.Apply(f)
	cmd.Flags().StringP("builder", "b", cfg.Builder,
		fmt.Sprintf("Builder to use when creating the function's container. Currently supported builders are %s.", KnownBuilders()))
	cmd.Flags().String("deployer", cfg.Deployer,
		fmt.Sprintf("Type of deployment to use: '%s' for Knative Service, '%s' for Kubernetes Deployment, or '%s' for Deployment scaled by KEDA (HTTP or Kafka triggers). A function with run.kafka and no deployer chosen uses '%s'. ($FUNC_DEPLOYER)", deployers.Knative, deployers.Kubernetes, deployers.Keda, deployers.Keda))
	cmd.Flags().StringP("registry", "r", cfg.Registry,
		"Container registry + registry namespace. (ex 'ghcr.io/myuser').  The full image name is automatically determined using this along with function name. ($FUNC_REGISTRY)")
	cmd.Flags().Bool("registry-insecure", cfg.RegistryInsecure, "Skip TLS certificate verification when communicating in HTTPS with the registry. The value is persisted over consecutive runs ($FUNC_REGISTRY_INSECURE)")
	cmd.Flags().String("registry-authfile", "", "Path to a authentication file containing registry credentials ($FUNC_REGISTRY_AUTHFILE)")

	// Function-Context Flags:
	// Options whose value is available on the function with context only
	// (persisted but not globally configurable)
	builderImage := f.Build.BuilderImages[f.Build.Builder]
	cmd.Flags().String("builder-image", builderImage,
		"Specify a custom builder image for use by the builder other than its default. ($FUNC_BUILDER_IMAGE)")
	cmd.Flags().StringP("base-image", "", f.Build.BaseImage,
		"Override the base image for your function (host builder only)")
	cmd.Flags().StringP("image", "i", f.Image,
		"Full image name in the form [registry]/[namespace]/[name]:[tag]@[digest]. This option takes precedence over --registry. Specifying digest is optional, but if it is given, 'build' and 'push' phases are disabled. ($FUNC_IMAGE)")

	cmd.Flags().StringArrayP("env", "e", []string{},
		"Environment variable to set in the form NAME=VALUE. "+
			"You may provide this flag multiple times for setting multiple environment variables. "+
			"To unset, specify the environment variable name followed by a \"-\" (e.g., NAME-).")
	cmd.Flags().String("domain", f.Domain,
		"Domain to use for the function's route.  Cluster must be configured with domain matching for the given domain (ignored if unrecognized) ($FUNC_DOMAIN)")
	cmd.Flags().StringP("source", "s", f.Build.Source.URL,
		"Repository to build the function from on the cluster, instead of the local directory ($FUNC_SOURCE)")
	cmd.Flags().StringP("revision", "t", f.Build.Source.Revision,
		"Revision of --source to build: a branch, a tag or a commit (default is the repository's default branch) ($FUNC_REVISION)")
	cmd.Flags().StringP("source-dir", "d", f.Build.Source.Dir,
		"Directory within --source containing the function (default is the root) ($FUNC_SOURCE_DIR)")
	cmd.Flags().BoolP("remote", "R", f.Local.Remote,
		"Trigger a remote deployment. Default is to deploy and build from the local system ($FUNC_REMOTE)")
	cmd.Flags().StringP("remote-storage-class", "", f.Build.RemoteStorageClass,
		"Specify a storage class to use for the volume on-cluster during remote builds")
	cmd.Flags().String("pvc-size", f.Build.PVCSize,
		"When triggering a remote deployment, set a custom volume size to allocate for the build operation ($FUNC_PVC_SIZE)")
	cmd.Flags().String("service-account", f.Deploy.ServiceAccountName,
		"Service account to be used in the deployed function ($FUNC_SERVICE_ACCOUNT)")
	cmd.Flags().String("image-pull-secret", f.Deploy.ImagePullSecret,
		"Image pull secret to use when the function's image is in a private registry ($FUNC_IMAGE_PULL_SECRET)")
	cmd.Flags().String("expose", f.Expose,
		fmt.Sprintf("External exposure mode: '%s' for an OpenShift Route (OpenShift clusters only), "+
			"'%s' for cluster-local. Default: no exposure. Raw and keda deployers only. ($FUNC_EXPOSE)",
			fn.ExposeRoute, fn.ExposeNone))
	cmd.Flags().StringP("namespace", "n", defaultNamespace(f, false),
		"Deploy into a specific namespace. Will use the function's current namespace by default if already deployed, and the currently active context if it can be determined. ($FUNC_NAMESPACE)")
	cmd.Flags().Bool("management-disabled", f.Deploy.ManagementDisabled,
		"Disable operator management of this function ($FUNC_MANAGEMENT_DISABLED)")

	// Static Flags:
	// Options which have static defaults only (not globally configurable nor
	// persisted with the function)
	cmd.Flags().String("build", "auto",
		"Build the function. [auto|true|false]. ($FUNC_BUILD)")
	cmd.Flags().Lookup("build").NoOptDefVal = "true" // register `--build` as equivalient to `--build=true`
	cmd.Flags().BoolP("push", "u", true,
		"Push the function image to registry before deploying. ($FUNC_PUSH)")
	cmd.Flags().String("platform", "",
		"Optionally specify a specific platform to build for (e.g. linux/amd64). ($FUNC_PLATFORM)")
	cmd.Flags().StringP("username", "", "",
		"Username to use when pushing to the registry. ($FUNC_USERNAME)")
	cmd.Flags().StringP("password", "", "",
		"Password to use when pushing to the registry. ($FUNC_PASSWORD)")
	cmd.Flags().StringP("token", "", "",
		"Token to use when pushing to the registry. ($FUNC_TOKEN)")
	cmd.Flags().BoolP("build-timestamp", "", false, "Use the actual time as the created time for the docker image. This is only useful for buildpacks builder.")

	// Oft-shared flags:
	addConfirmFlag(cmd, cfg.Confirm)
	addPathFlag(cmd)
	addVerboseFlag(cmd, cfg.Verbose)

	// Tab Completion
	if err := cmd.RegisterFlagCompletionFunc("builder", CompleteBuilderList); err != nil {
		fmt.Println("internal: error while calling RegisterFlagCompletionFunc: ", err)
	}

	if err := cmd.RegisterFlagCompletionFunc("builder-image", CompleteBuilderImageList); err != nil {
		fmt.Println("internal: error while calling RegisterFlagCompletionFunc: ", err)
	}

	if err := cmd.RegisterFlagCompletionFunc("deployer", CompleteDeployerList); err != nil {
		fmt.Println("internal: error while calling RegisterFlagCompletionFunc: ", err)
	}

	if err := cmd.RegisterFlagCompletionFunc("expose", CompleteExposeList); err != nil {
		fmt.Println("internal: error while calling RegisterFlagCompletionFunc: ", err)
	}

	return cmd
}

func runDeploy(cmd *cobra.Command, newClient ClientFactory) (err error) {
	var (
		cfg   deployConfig
		f     fn.Function
		note  string           // announces a deployer chosen by default; printed once f is valid
		scale *fn.ScaleOptions // f.Scale before that default, which replaces it rather than changes it
	)

	// Initialize config first
	cfg = newDeployConfig(cmd)

	// Only a repository given as a flag or environment variable deploys by
	// reference. One in the local func.yaml (build.source) is built with the
	// local function's settings, as before.
	if cfg.Remote && cfg.Source != "" && flagGiven(cmd, "source") {
		// A function deployed by reference: read from the repository, never
		// from nor to the current directory, so its Root is empty.
		if f, cfg, err = gitFunction(cmd, cfg); err != nil {
			return
		}
	} else {
		// Create function object to check if initialized
		if f, err = fn.NewFunction(cfg.Path); err != nil {
			return
		}

		// Check if function exists BEFORE prompting for config
		if !f.Initialized() {
			return NewErrNotInitializedFromPath(f.Root, "deploy")
		}

		// Now that we know function exists, proceed with prompting
		if cfg, err = cfg.Prompt(); err != nil {
			if errors.Is(err, fn.ErrRegistryRequired) {
				return NewErrRegistryRequired(err, "deploy")
			}
			return
		}
		if err = cfg.Validate(cmd); err != nil {
			return wrapValidateError(err, "deploy")
		}

		// A function consuming Kafka deploys with keda unless a deployer
		// was chosen.
		scale = f.Scale
		cfg, f, note = defaultKafkaDeployer(cmd, cfg, f)

		// Warn if registry changed but registryInsecure is still true
		warnRegistryInsecureChange(cmd.OutOrStderr(), cfg.Registry, f)

		// Warn if expose flag is used with deployer where it has no effect
		warnExposeIgnore(cmd.OutOrStderr(), cfg.Expose, cfg.Deployer)

		// Warn if scale.kpa is set with a deployer that ignores it; with keda
		// chosen by default, after the note says so
		if note == "" {
			warnScaleKpaIgnore(cmd.OutOrStderr(), f.Scale, cfg.Deployer)
		}

		if f, err = cfg.Configure(f); err != nil { // Updates f with deploy cfg
			return
		}
	}
	if err = f.Validate(); err != nil {
		if note != "" {
			err = explainKafkaDefault(err, f, scale)
		}
		return
	}
	if note != "" {
		fmt.Fprintln(cmd.OutOrStdout(), note)
		warnScaleKpaIgnore(cmd.OutOrStderr(), f.Scale, f.Deployer)
	}

	// A Route is an OpenShift-only resource, not compatible with knative deployer.
	// Dont error here, knative + expose=route means expose key is ignored and
	// we print warning in warnExposeIgnore()
	if f.Expose == fn.ExposeRoute && f.Deployer != deployers.Knative {
		ok, probeErr := k8s.DetectOpenShift()
		if probeErr != nil {
			return fmt.Errorf("--expose=route requires an OpenShift cluster, and this one "+
				"could not be reached to check: %w. Fix the connection, or use --expose=none "+
				"to deploy cluster-local", probeErr)
		}
		if !ok {
			return fmt.Errorf("--expose=route requires an OpenShift cluster: " +
				"route.openshift.io Routes are an OpenShift-specific resource. " +
				"Use --expose=none to deploy cluster-local")
		}
	}

	// Stop before building or creating anything if the cluster lacks
	// something this deploy needs, such as Knative Serving for the knative
	// deployer. A broker a subscription names that does not exist yet is only
	// a warning. Skipped when the cluster cannot be asked.
	if err = clusterPrecheck(cmd.Context(), cmd.OutOrStderr(), f, cfg.Deployer); err != nil {
		return
	}

	changingNamespace := func(f fn.Function) bool {
		// We're changing namespace if:
		return f.Deploy.Namespace != "" && // it's already deployed
			f.Namespace != "" && // a specific (new) namespace is requested
			(f.Namespace != f.Deploy.Namespace) // and it's different
	}

	// If we're changing namespace in an OpenShift cluster, we have to
	// also update the registry because there is a registry per namespace,
	// and their name includes the namespace.
	// This saves needing a manual flag ``--registry={destination namespace registry}``
	if changingNamespace(f) && k8s.IsOpenShift() && k8s.IsOpenShiftInternalRegistry(f.Registry) {
		f.Registry = "image-registry.openshift-image-registry.svc:5000/" + f.Namespace
		if cfg.Verbose {
			fmt.Fprintf(cmd.OutOrStdout(), "Info: Overriding openshift registry to %s\n", f.Registry)
		}
	}

	// Informative non-error messages regarding the final deployment request
	printDeployMessages(cmd.OutOrStdout(), f)

	// create client with options from cfg
	clientOptions, err := cfg.clientOptions()
	if err != nil {
		return
	}
	client, done := newClient(ClientConfig{Verbose: cfg.Verbose, InsecureSkipVerify: cfg.RegistryInsecure}, clientOptions...)
	defer done()

	// Deploy
	if cfg.Remote {
		var url string
		// Invoke a remote build/push/deploy pipeline
		// Returned is the function with fields like Registry, f.Deploy.Image &
		// f.Deploy.Namespace, f.Deploy.Expose populated.
		if url, f, err = client.RunPipeline(cmd.Context(), f); err != nil {
			return wrapDeploymentError(err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Function Deployed at %v\n", url)

		// After a remote pipeline: intent was active, describer saw no
		// applied expose. Typical cause is a func-util image that predates
		// this field. Knative is excluded; it never applies expose.
		if fn.ExposureRecordMissing(f.Expose, f.Deploy.Expose, f.Deploy.Deployer) {
			fmt.Fprintf(cmd.OutOrStderr(), "Warning: expose %q was requested but the cluster's "+
				"func-util image applied no external exposure; the function is running cluster-local\n", f.Expose)
		}
	} else {
		var buildOptions []fn.BuildOption
		if buildOptions, err = cfg.buildOptions(); err != nil {
			return
		}
		var digested bool

		// Validate the image and check whether its digested or not
		if cfg.Image != "" {
			digested, err = isDigested(cfg.Image)
			if err != nil {
				return
			}
			// image is valid and undigested
			if !digested {
				f.Deploy.Image = cfg.Image
			}
		}

		// If user provided --image with digest, they are requesting that specific
		// image to be used which means building phase should be skipped and image
		// should be deployed as is
		if digested {
			f.Deploy.Image = cfg.Image
		} else {
			// NOT digested: scaffold, build & push as per config
			var (
				shouldBuild bool
				justPushed  bool
			)
			if shouldBuild, err = build(cmd, cfg.Build, f); err != nil {
				return
			}
			if shouldBuild {
				if err = client.Scaffold(cmd.Context(), f, ""); err != nil {
					return
				}
				if f, err = client.Build(cmd.Context(), f, buildOptions...); err != nil {
					return
				}
			}
			if cfg.Push {
				if f, justPushed, err = client.Push(cmd.Context(), f); err != nil {
					return
				}
			}
			// image was just built and pushed to registry => potentially new image
			if (shouldBuild || justPushed) && f.Build.Image != "" {
				// f.Build.Image is set when pushed to registry, just set it as a deployed image
				f.Deploy.Image = f.Build.Image
			}
		}
		if f, err = client.Deploy(cmd.Context(), f, fn.WithDeploySkipBuildCheck(cfg.Build == "false")); err != nil {
			return wrapDeploymentError(err)
		}
	}

	// A function deployed by reference is not written: to change it, clone
	// the repository, edit it and deploy the working tree.
	if f.Root == "" {
		return nil
	}

	// Write
	if err = f.Write(); err != nil {
		return
	}
	// Stamp is a performance optimization: treat the function as being built
	// (cached) unless the fs changes.
	// Updates the build stamp because building must have been accomplished
	// during this process, and a future call to deploy without any appreciable
	// changes to the filesystem should not rebuild again unless `--build`
	return f.Stamp()
}

// clusterPrecheck checks that the cluster has what deploying a function with
// a deployer needs. A variable so that tests, which have no cluster, can
// replace it.
var clusterPrecheck = k8s.PrecheckDeploy

// build determines if the function should be built based on given flag
func build(cmd *cobra.Command, flag string, f fn.Function) (bool, error) {
	if flag == "auto" {
		if f.Built() {
			fmt.Fprintln(cmd.OutOrStdout(), "function up-to-date. Force rebuild with --build")
			return false, nil
		} else {
			return true, nil
		}
	} else if build, _ := strconv.ParseBool(flag); build {
		return true, nil
	} else if _, err := strconv.ParseBool(flag); err != nil {
		return false, fmt.Errorf("invalid value for the build flag (%q), valid value is either 'auto' or a boolean", flag)
	} else if !build {
		return false, nil
	}
	return false, nil
}

func NewRegistryValidator(path string) survey.Validator {
	return func(val interface{}) error {

		// if the value passed in is the zero value of the appropriate type
		if len(val.(string)) == 0 {
			return fn.ErrRegistryRequired
		}

		f, err := fn.NewFunction(path)
		if err != nil {
			return err
		}

		// Set the function's registry to that provided
		f.Registry = val.(string)

		_, err = f.ImageName() //image can be derived without any error
		if err != nil {
			return fmt.Errorf("invalid registry [%q]: %w", val.(string), err)
		}
		return nil
	}
}

// ValidateBuilder ensures that the given builder is one that the CLI
// knows how to instantiate, returning a builkder.ErrUnknownBuilder otherwise.
func ValidateBuilder(name string) (err error) {
	for _, known := range KnownBuilders() {
		if name == known {
			return
		}
	}
	return builders.ErrUnknownBuilder{Name: name, Known: KnownBuilders()}
}

// KnownBuilders are a typed string slice of builder short names which this
// CLI understands.  Includes a customized String() representation intended
// for use in flags and help text.
func KnownBuilders() builders.Known {
	// The set of builders supported by this CLI will likely always equate to
	// the set of builders enumerated in the builders package.
	// However, future third-party integrations may support less than, or more
	// builders, and certain environmental considerations may alter this list.

	// Also a good place to stick feature-flags.
	return builders.All()
}

type deployConfig struct {
	buildConfig // further embeds config.Global

	// Perform build using the settings from the embedded buildConfig struct.
	// Acceptable values are the keyword 'auto', or a truthy value such as
	// 'true', 'false, '1' or '0'.
	Build string

	// Env variables.  May include removals using a "-"
	Env []string

	// Domain to use for the function's route.  Default is to let the cluster
	// apply its default.  If configured to use domain matching, the given domain
	// will be used.  This configuration, in short, is to configure the
	// cluster's config-domain map to match on the `func.domain` label and use
	// its value as the domain... presuming it is one of those explicitly
	// enumerated.  This allows a function to be deployed explicitly choosing
	// a route from one of the domains in a cluster with multiple configured
	// domains.  Example:
	//   func create -l go hello && func deploy --domain domain2.org
	//   -> Func created as hello.[namespace].domain2.org
	// This can also be useful to configure a cluster to deploy functions at
	// the domain root when requested, but only be cluster-local (unexposed) by
	// default.  This is accomplished by configuring the cluster-domain map to
	// have the domain "cluster.local" as the default (empty selector), and
	// the domain map template to omit the namespace interstitial.
	// Example:
	//   func create -l go myclusterservice && func deploy
	//   ->  func creates myclusterservice.cluster.local which is not exposed
	//       publicly outside the cluster
	//   func create -l go www && func deploy --domain example.com
	//   -> func deploys www.example.com as a publicly exposed service.
	// TODO: allow for a simplified syntax of simply using the function's name
	// as its route, and automatically parse off the domain suffix and validate
	// the prefix is a dns label (ideally even validating the domain suffix is
	// currently available and configured on the cluster).
	// Example:
	// func create -l go www.example.com
	// -> func creates service www, with label func.domain as example.com, which
	//    is one which the cluster has configured to server, so it is deployed with
	//    a publicly accessible route
	// -> func create -l go myclusterservice.cluster.local
	//    is equivalent to `func create -l go myclusterservice`
	//  All func commands which operate on function name now instead can use
	// the FWDN.  Example `func delete www.example.com`
	Domain string

	// Revision of Source to build for remote builds
	Revision string

	// Directory within Source where the function is located
	SourceDir string

	// Source repository for remote builds
	Source string

	// Namespace override for the deployed function.  If provided, the
	// underlying platform will be instructed to deploy the function to the given
	// namespace (if such a setting is applicable; such as for Kubernetes
	// clusters).  If not provided, the currently configured namespace will be
	// used.  For instance, that which would be used by default by `kubectl`
	// (~/.kube/config) in the case of Kubernetes.
	Namespace string

	//Service account to be used in deployed function
	ServiceAccountName string

	// ImagePullSecret is the name of a secret for pulling the function image
	ImagePullSecret string

	// Deployer specifies the type of deployment: "knative" or "raw"
	Deployer string

	// Remote indicates the deployment (and possibly build) process are to
	// be triggered in a remote environment rather than run locally.
	Remote bool

	// RemoteStorageClass defines the storage class to use for the remote
	// volume when building on-cluster.
	RemoteStorageClass string

	// PVCSize configures the PVC size used by the pipeline if --remote flag is set.
	PVCSize string

	// Timestamp the built container with the current date and time.
	// This is currently only supported by the Pack builder.
	Timestamp bool

	// ManagementDisabled disables automatic Function CR sync after deploy.
	ManagementDisabled bool

	// Expose is the intended external exposure mode from --expose / FUNC_EXPOSE
	// (maps to Function.Expose). Defaults to cluster-local; "none" is explicit;
	// "route" is OpenShift-only.
	Expose string
}

// newDeployConfig creates a buildConfig populated from command flags and
// environment variables; in that precedence.
func newDeployConfig(cmd *cobra.Command) deployConfig {
	cfg := deployConfig{
		buildConfig:        newBuildConfig(),
		Build:              viper.GetString("build"),
		Env:                viper.GetStringSlice("env"),
		Domain:             viper.GetString("domain"),
		Revision:           viper.GetString("revision"),
		SourceDir:          viper.GetString("source-dir"),
		Source:             viper.GetString("source"),
		Namespace:          viper.GetString("namespace"),
		Remote:             viper.GetBool("remote"),
		RemoteStorageClass: viper.GetString("remote-storage-class"),
		PVCSize:            viper.GetString("pvc-size"),
		Timestamp:          viper.GetBool("build-timestamp"),
		ServiceAccountName: viper.GetString("service-account"),
		ImagePullSecret:    viper.GetString("image-pull-secret"),
		Deployer:           viper.GetString("deployer"),
		ManagementDisabled: viper.GetBool("management-disabled"),
		Expose:             viper.GetString("expose"),
	}
	// NOTE: .Env should be viper.GetStringSlice, but this returns unparsed
	// results and appears to be an open issue since 2017:
	// https://github.com/spf13/viper/issues/380
	var err error
	if cfg.Env, err = cmd.Flags().GetStringArray("env"); err != nil {
		fmt.Fprintf(cmd.OutOrStdout(), "error reading envs: %v", err)
	}

	return cfg
}

// Configure the given function.  Updates a function struct with all
// configurable values.  Note that the config already includes function's
// current values, as they were passed through via flag defaults.
func (c deployConfig) Configure(f fn.Function) (fn.Function, error) {
	var err error

	// Bubble configure request
	//
	// The member values on the config object now take absolute precedence
	// because they include 1) static config 2) user's global config
	// 3) Environment variables and 4) flag values (which were set with their
	// default being 1-3).
	f = c.buildConfig.Configure(f) // also configures .buildConfig.Global

	// Configure basic members
	f.Domain = c.Domain
	f.Namespace = c.Namespace
	f.Build.Source.URL = c.Source
	f.Build.Source.Dir = c.SourceDir
	f.Build.Source.Revision = c.Revision
	f.Build.RemoteStorageClass = c.RemoteStorageClass
	f.Deploy.ServiceAccountName = c.ServiceAccountName
	f.Deploy.ImagePullSecret = c.ImagePullSecret
	f.Deployer = c.Deployer
	f.Deploy.ManagementDisabled = c.ManagementDisabled
	f.Expose = c.Expose
	f.Local.Remote = c.Remote

	// PVCSize
	// If a specific value is requested, ensure it parses as a resource.Quantity
	if c.PVCSize != "" {
		if _, err = resource.ParseQuantity(c.PVCSize); err != nil {
			return f, fmt.Errorf("cannot parse PVC size %q. %w", c.PVCSize, err)
		}
		f.Build.PVCSize = c.PVCSize
	}

	// Envs
	// Preprocesses any Envs provided (which may include removals) into a final
	// set
	f.Run.Envs, err = applyEnvs(f.Run.Envs, c.Env)
	if err != nil {
		return f, err
	}

	// .Revision
	// TODO: the system should support specifying revision (refSpec) as a URL
	// fragment (<url>[#<refspec>]) throughout, which, when implemented, removes
	// the need for the below split into separate members:
	if parts := strings.SplitN(c.Source, "#", 2); len(parts) == 2 {
		f.Build.Source.URL = parts[0]
		f.Build.Source.Revision = parts[1]
	}
	return f, nil
}

// Apply Env additions/removals to a set of extant envs, returning the final
// merged list.
func applyEnvs(current []fn.Env, args []string) (final []fn.Env, err error) {
	// TODO: validate env test cases completely validate this functionality

	// Parse and Merge
	inserts, removals, err := util.OrderedMapAndRemovalListFromArray(args, "=")
	if err != nil {
		return
	}
	final, _, err = mergeEnvs(current, inserts, removals)
	return
}

// Prompt the user with value of config members, allowing for interactive changes.
// Skipped if not in an interactive terminal (non-TTY), or if --yes (agree to
// all prompts) was explicitly set.
func (c deployConfig) Prompt() (deployConfig, error) {
	var err error
	if c.buildConfig, err = c.buildConfig.Prompt(); err != nil {
		return c, err
	}

	if !interactiveTerminal() || !c.Confirm {
		return c, nil
	}

	var qs = []*survey.Question{
		{
			Name: "namespace",
			Prompt: &survey.Input{
				Message: "Destination namespace:",
				Default: c.Namespace,
			},
		},
		{
			Name: "remote",
			Prompt: &survey.Confirm{
				Message: "Trigger a remote (on-cluster) build?",
				Default: c.Remote,
			},
		},
	}
	if err = survey.Ask(qs, &c); err != nil {
		return c, err
	}

	if c.Remote {
		qs = []*survey.Question{
			{
				Name: "Source",
				Prompt: &survey.Input{
					Message: "Repository to build from on the cluster (default is to send the local source code)",
					Default: c.Source,
				},
			},
		}
		if err = survey.Ask(qs, &c); err != nil {
			return c, err
		}
	}

	// TODO: prompt for optional additional source settings here:
	// if c.Source != "" {
	// }

	return c, err
}

// Validate the config passes an initial consistency check
func (c deployConfig) Validate(cmd *cobra.Command) (err error) {
	// Bubble validation
	if err = c.buildConfig.Validate(cmd); err != nil {
		return
	}

	// Validate domain format if provided
	if c.Domain != "" {
		if err = utils.ValidateDomain(c.Domain); err != nil {
			return fn.ErrInvalidDomain
		}
	}
	// Validate namespace format if provided
	if c.Namespace != "" {
		if err = utils.ValidateNamespace(c.Namespace); err != nil {
			return fn.ErrInvalidNamespace
		}
	}

	// Validate expose flag if provided
	if err = fn.ValidateExpose(c.Expose); err != nil {
		return err
	}

	// Check Image Digest was included
	var digest bool
	if c.Image != "" {
		if digest, err = isDigested(c.Image); err != nil {
			return
		}
	}

	// --build can be "auto"|true|false
	if c.Build != "auto" {
		if _, err := strconv.ParseBool(c.Build); err != nil {
			return fmt.Errorf("unrecognized value for --build '%v'.  Accepts 'auto', 'true' or 'false' (or similarly truthy value)", c.Build)
		}
	}

	// Can not enable build when specifying an --image with digest (already built)
	truthy := func(s string) bool {
		v, _ := strconv.ParseBool(s)
		return v
	}

	// Can not build when specifying an --image with digest
	if digest && truthy(c.Build) {
		return errors.New("building can not be enabled when using an image with digest")
	}

	// Can not push when specifying an --image with digest
	if digest && c.Push {
		return errors.New("pushing is not valid when specifying an image with digest")
	}

	// Git references can only be supplied explicitly when coupled with --remote
	// See `printDeployMessages` which issues informative messages to the user
	// regarding this potentially confusing nuance.
	if !c.Remote && (cmd.Flags().Changed("source") || cmd.Flags().Changed("source-dir") || cmd.Flags().Changed("revision")) {
		return errors.New("source settings (--source, --revision and --source-dir) are only applicable when triggering remote deployments (--remote)")
	}

	// Source can contain at maximum one '#'
	urlParts := strings.Split(c.Source, "#")
	if len(urlParts) > 2 {
		return fmt.Errorf("invalid --source '%v'", c.Source)
	}

	// NOTE: There is no explicit check for --registry or --image here, because
	// this logic is baked into core, which will validate the cases and return
	// an fn.ErrNameRequired, fn.ErrImageRequired etc. as needed.

	return
}

// clientOptions returns client options specific to deploy, including the
// appropriate deployer
func (c deployConfig) clientOptions() ([]fn.Option, error) {
	// Start with build config options
	o, err := c.buildConfig.clientOptions()
	if err != nil {
		return o, err
	}

	t := newTransport(c.RegistryInsecure)
	creds := newCredentialsProvider(config.Dir(), t, c.RegistryAuthfile, c.RegistryInsecure)

	// Override the pipelines provider to use custom credentials
	// This is needed for remote builds (deploy --remote)
	o = append(o, fn.WithPipelinesProvider(newTektonPipelinesProvider(creds, c.Verbose, t)))

	// Add the appropriate deployer based on deploy type.
	switch c.Deployer {
	case knative.KnativeDeployerName:
		o = append(o, fn.WithDeployer(newKnativeDeployer(c.Verbose)))
	case k8s.KubernetesDeployerName:
		o = append(o, fn.WithDeployer(newK8sDeployer(c.Verbose)))
	case keda.KedaDeployerName:
		o = append(o, fn.WithDeployer(newKedaDeployer(c.Verbose)))
	default:
		return o, fmt.Errorf("unsupported deploy type: %s (supported: %s, %s, %s)", c.Deployer, knative.KnativeDeployerName, k8s.KubernetesDeployerName, keda.KedaDeployerName)
	}

	return o, nil
}

// printDeployMessages to the output.  Non-error deployment messages.
func printDeployMessages(out io.Writer, f fn.Function) {
	digest, err := isDigested(f.Image)
	if err == nil && digest {
		fmt.Fprintf(out, "Deploying image '%v', which has a digest. Build and push are disabled.\n", f.Image)
	}

	// Namespace
	// ---------
	currentNamespace := f.Deploy.Namespace // will be "" if no initialed f at path.
	targetNamespace := f.Namespace
	if targetNamespace == "" {
		return
	}

	// If creating a duplicate deployed function in a different
	// namespace.
	if targetNamespace != currentNamespace && currentNamespace != "" {
		fmt.Fprintf(out, "Info: chosen namespace has changed from '%s' to '%s'. Undeploying function from '%s' and deploying new in '%s'.\n", currentNamespace, targetNamespace, currentNamespace, targetNamespace)
	}

	// Namespace Changing
	// -------------------
	// If the target namespace is provided but differs from active, warn because
	// the function won't be visible to other commands such as kubectl unless
	// context namespace is switched.
	activeNamespace, err := k8s.GetDefaultNamespace()
	if err == nil && targetNamespace != "" && targetNamespace != activeNamespace {
		fmt.Fprintf(out, "Warning: namespace chosen is '%s', but currently active namespace is '%s'. Continuing with deployment to '%s'.\n", targetNamespace, activeNamespace, targetNamespace)
	}

	// Git Args
	// -----------------
	// Print a warning if the function already contains Git attributes, but the
	// current invocation is not remote.  (providing Git attributes directly
	// via flags without --remote will error elsewhere).
	//
	// When invoking a remote build with --remote, the --git-X arguments
	// are persisted to the local function's source code such that the reference
	// is retained.  Subsequent runs of deploy then need not have these arguments
	// present.
	//
	// However, when building _locally_ thereafter, the deploy command should
	// prefer the local source code, ignoring the values for --source etc.
	// Since this might be confusing, a warning is issued below that the local
	// function source does include a reference to a git repository, but that it
	// will be ignored in favor of the local source code since --remote was not
	// specified.
	if !f.Local.Remote && (f.Build.Source.URL != "" || f.Build.Source.Revision != "" || f.Build.Source.Dir != "") {
		fmt.Fprintf(out, "Warning: source settings are only applicable when running with --remote.  Local source code will be used.")
	}

	// Git Branch Mismatch
	// -------------------
	// When doing a remote build with --revision, warn if the local branch
	// doesn't match, as this can lead to confusion about which func.yaml is used.
	// A function read from the repository (no Root) has no local func.yaml.
	if f.Root != "" && f.Local.Remote && f.Build.Source.URL != "" && f.Build.Source.Revision != "" {
		// Doing a remote build, specified a git repository to pull from, and
		// specified a reference within that remote.
		currentBranch, err := common.DefaultCurrentBranch(f.Root)
		if err != nil {
			fmt.Fprintf(out, "Warning: unable to verify local and remote references match. %v\n", err)
		} else if currentBranch != f.Build.Source.Revision {
			fmt.Fprintf(out, "Warning: Local git branch '%s' does not match --revision '%s'. The local func.yaml will be used for function metadata (name, runtime, etc). Ensure your local branch matches the remote branch to avoid deployment issues.\n", currentBranch, f.Build.Source.Revision)
		}
	}
}

// isDigested checks that the given image reference has a digest. Invalid
// reference return error.
func isDigested(v string) (validDigest bool, err error) {
	ref, err := name.ParseReference(v)
	if err != nil {
		return false, err
	}
	_, ok := ref.(name.Digest)
	return ok, nil
}

// warnExposeIgnore warns when non raw|keda deployer is used with Expose flag
// where it is simply ignored and has no effect. An empty deployer means the
// default (knative), which also ignores expose. Knative has its own exposure
// mechanism.
func warnExposeIgnore(w io.Writer, expose, deployer string) {
	if expose != "" && deployer != k8s.KubernetesDeployerName &&
		deployer != keda.KedaDeployerName {
		fmt.Fprintf(w, "warning: expose %q is ignored - only the raw and keda deployers "+
			"support external exposure via this field.\n", expose)
	}
}

// warnScaleKpaIgnore warns when scale.kpa is set with a deployer that ignores
// it. Only the knative deployer consumes scale.kpa (concurrency/rps
// autoscaling) via setServiceOptions; the raw and keda deployers ignore it. An
// empty deployer means the default (knative), which honors it.
func warnScaleKpaIgnore(w io.Writer, scale *fn.ScaleOptions, deployer string) {
	if scale != nil && scale.KPA != nil && deployer != "" &&
		deployer != knative.KnativeDeployerName {
		fmt.Fprintf(w, "warning: scale.kpa is ignored - only the knative deployer "+
			"supports kpa (concurrency/rps) autoscaling.\n")
	}
}

// gitFlags are the only flags a deployment from a git repository takes:
// those which locate the function, those which the pipeline alone uses or
// which depend on where the function is deployed, and those which are not
// its settings. The function is otherwise deployed as configured by the
// func.yaml committed there.
var gitFlags = []string{"remote", "source", "revision", "source-dir", "builder",
	"registry", "registry-insecure", "registry-authfile", "namespace", "username",
	"password", "token", "management-disabled", "verbose"}

// gitFunction returns the function committed to the git repository cfg
// names, for a remote pipeline which builds the commit it was read at, and
// cfg configured for it. The function is read into memory and has no Root.
// Settings it leaves empty default as for any function, never to those of a
// function in the current directory.
func gitFunction(cmd *cobra.Command, cfg deployConfig) (f fn.Function, _ deployConfig, err error) {
	var extra []string
	cmd.Flags().VisitAll(func(fl *pflag.Flag) {
		if flagGiven(cmd, fl.Name) && !slices.Contains(gitFlags, fl.Name) {
			extra = append(extra, "--"+fl.Name)
		}
	})
	if len(extra) > 0 {
		return f, cfg, fmt.Errorf("%s cannot be used with --source: the function is deployed as "+
			"configured by the func.yaml in the repository. To change it, clone the "+
			"repository, edit it and deploy the working tree", strings.Join(extra, ", "))
	}

	// The revision may also be given as the URL's fragment (<url>#<revision>),
	// which then wins, as it does in Configure.
	source := fn.Source{URL: cfg.Source, Revision: cfg.Revision, Dir: cfg.SourceDir}
	if parts := strings.SplitN(cfg.Source, "#", 2); len(parts) == 2 {
		source.URL, source.Revision = parts[0], parts[1]
	}
	if f, err = fn.NewFunctionFromGit(cmd.Context(), source); err != nil {
		return f, cfg, err
	}
	f.Local.Remote = true

	global, err := config.NewDefault()
	if err != nil {
		return f, cfg, err
	}
	if flagGiven(cmd, "builder") {
		f.Build.Builder = cfg.Builder
	}
	if f.Build.Builder == "" {
		f.Build.Builder = global.Builder
	}
	if flagGiven(cmd, "registry") {
		f.Registry = cfg.Registry
	}
	if f.Registry == "" {
		f.Registry = global.Registry
	}
	if flagGiven(cmd, "registry-insecure") {
		f.RegistryInsecure = cfg.RegistryInsecure
	}
	if flagGiven(cmd, "management-disabled") {
		f.Deploy.ManagementDisabled = cfg.ManagementDisabled
	}
	// The cluster deploys into the namespace the func.yaml names, and only
	// without one into the namespace the pipeline runs in.
	if flagGiven(cmd, "namespace") {
		committed := f.Namespace
		if committed == "" {
			committed = f.Deploy.Namespace
		}
		if committed != "" && committed != cfg.Namespace {
			return f, cfg, fmt.Errorf("--namespace %q conflicts with the namespace %q in the "+
				"repository's func.yaml, which the function is deployed into", cfg.Namespace, committed)
		}
		f.Namespace = cfg.Namespace
	} else {
		f.Namespace = defaultNamespace(f, cfg.Verbose)
	}

	// Check the namespace and domain the function is deployed with, as a
	// local deployment checks them in deployConfig.Validate. Function.Validate
	// checks the rest.
	if f.Namespace != "" && utils.ValidateNamespace(f.Namespace) != nil {
		return f, cfg, wrapValidateError(fn.ErrInvalidNamespace, "deploy")
	}
	if f.Domain != "" && utils.ValidateDomain(f.Domain) != nil {
		return f, cfg, wrapValidateError(fn.ErrInvalidDomain, "deploy")
	}

	// The client is configured by cfg, whose defaults came from the current
	// directory. The deployer is the one the cluster deploys with.
	deployer := deployers.Resolve(f.Deployer, f.Deploy.Deployer)
	cfg.Builder, cfg.Registry, cfg.RegistryInsecure, cfg.Deployer = f.Build.Builder, f.Registry, f.RegistryInsecure, deployer
	return f, cfg, nil
}

// flagGiven reports whether the flag was set on the command line or with its
// environment variable, as opposed to taking its default.
func flagGiven(cmd *cobra.Command, flag string) bool {
	env := "FUNC_" + strings.ToUpper(strings.ReplaceAll(flag, "-", "_"))
	return cmd.Flags().Changed(flag) || os.Getenv(env) != ""
}

// defaultKafkaDeployer deploys a function consuming Kafka (run.kafka) with the
// keda deployer when no deployer was chosen. The Kafka runtime sidecar is
// injected only by the raw and keda deployers, so the knative default rejects
// run.kafka. Without a scale.keda block of its own the function also gets a
// kafka trigger, so that it scales on consumer lag: the http trigger keda
// otherwise defaults to scales on HTTP traffic a consumer never gets, and needs
// the KEDA HTTP add-on. Both are written to func.yaml with the deploy. A chosen
// deployer is kept, knative included.
//
// It returns the note telling the user, to print once the function is known to
// be valid, or "" when no default was applied. When the default is what makes
// the function invalid, explainKafkaDefault says so in the error instead.
//
// It is not applied when the cluster deploys the func.yaml of the source
// repository instead of this one (--remote with build.source.url), as the
// cluster would not see it.
func defaultKafkaDeployer(cmd *cobra.Command, cfg deployConfig, f fn.Function) (deployConfig, fn.Function, string) {
	if f.Run.Kafka == nil || deployerChosen(cmd, f) || (cfg.Remote && cfg.Source != "") {
		return cfg, f, ""
	}
	cfg.Deployer = deployers.Keda
	note := fmt.Sprintf("Info: run.kafka is set and no deployer was chosen. Deploying with the %s deployer, which needs KEDA installed on the cluster", deployers.Keda)
	if f.Scale != nil && f.Scale.KEDA != nil {
		return cfg, f, note + ". deployer: keda is written to func.yaml with the deploy."
	}
	scale := fn.ScaleOptions{}
	if f.Scale != nil {
		scale = *f.Scale
	}
	scale.KEDA = &fn.KEDAScaleOptions{Triggers: []fn.KEDATrigger{{Type: fn.ScalerTypeKafka}}}
	f.Scale = &scale
	return cfg, f, note + ". A kafka trigger scales the function on consumer lag. deployer: keda and the trigger, under scale.keda, are written to func.yaml with the deploy."
}

// explainKafkaDefault adds to err, the error validating f, that the keda
// deployer was picked for f, when that is among the reasons f is not valid:
// when f's scale breaks a rule for keda that its scale before the default did
// not break for the static default deployer. The keda deployer has scale rules
// of its own, such as scale.max >= 1, which a func.yaml written with no
// deployer in mind may not meet. Other errors in f do not hide the reason.
// The raw deployer is suggested only for a function without a scale.keda block
// of its own, which raw would reject.
func explainKafkaDefault(err error, f fn.Function, scale *fn.ScaleOptions) error {
	before := fn.ValidateScale(scale, deployers.Default, f.Run.Kafka)
	for _, e := range fn.ValidateScale(f.Scale, deployers.Keda, f.Run.Kafka) {
		if slices.Contains(before, e) {
			continue
		}
		hint := "change func.yaml to suit it"
		if scale == nil || scale.KEDA == nil {
			hint += fmt.Sprintf(", or choose the %s deployer", deployers.Kubernetes)
		}
		return fmt.Errorf("%w\nThe %s deployer was picked because run.kafka is set and no deployer was chosen: %s",
			err, deployers.Keda, hint)
	}
	return err
}

// deployerChosen reports whether a deployer was chosen for f rather than left
// to the static default: with --deployer or FUNC_DEPLOYER, in func.yaml (the
// deployer requested, or the one it is deployed with), or in the global config.
func deployerChosen(cmd *cobra.Command, f fn.Function) bool {
	if flagGiven(cmd, "deployer") || f.Deployer != "" || f.Deploy.Deployer != "" {
		return true
	}
	// Read the file as is: config.NewDefault fills in the static default.
	global, err := config.Load(config.File())
	return err == nil && global.Deployer != ""
}
