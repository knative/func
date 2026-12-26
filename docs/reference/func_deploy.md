## func deploy

Deploy a function

### Synopsis


NAME
	func deploy - Deploy a function

SYNOPSIS
	func deploy [-R|--remote] [-r|--registry] [-i|--image] [-n|--namespace]
	             [-e|--env] [-s|--source] [-t|--revision] [-d|--source-dir]
	             [--build] [-b|--builder] [--builder-image] [-u|--push]
	             [--domain] [--platform] [--build-timestamp] [--pvc-size]
	             [--service-account] [-p|--path] [-c|--confirm] [-v|--verbose]
	             [--registry-insecure] [--registry-authfile] [--remote-storage-class]
	             [--build-cafile]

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
	  locally with 'func deploy --build=false --push=false'.

	Remote
	  Building and pushing (deploying) is by default run on localhost.  This
	  process can also be triggered to run remotely in a Tekton-enabled cluster.
	  The --remote flag indicates that a build and deploy pipeline should be
	  invoked in the remote.  Deploying with 'func deploy --remote' will
	  send the function's source code to be built and deployed by the cluster,
	  eliminating the need for a local container engine.  To trigger deployment
	  of a git repository instead of local source, combine with '--source':
	  'func deploy --remote --source=git.example.com/alice/f.git'
	  A branch, tag or commit is given with '--revision':
	  'func deploy --remote --source=git.example.com/alice/f.git --revision=v1.2.0'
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
	  $ func deploy

	o Deploy the function using interactive prompts. This is useful for the first
	  deployment, since most settings will be remembered for future deployments.
	  $ func deploy -c

	o Deploy the function in the current working directory.
	  The function image will be pushed to "ghcr.io/alice/<Function Name>"
	  $ func deploy --registry ghcr.io/alice

	o Deploy the function in the current working directory, manually specifying
	  the final image name and target cluster namespace.
	  $ func deploy --image ghcr.io/alice/myfunc --namespace myns

	o Deploy the current function's source code by sending it to the cluster to
	  be built and deployed:
	  $ func deploy --remote

	o Trigger a remote deploy, which instructs the cluster to build and deploy
	  the function in the specified git repository.
	  $ func deploy --remote --source=https://example.com/alice/myfunc.git

	o Deploy the function, rebuilding the image even if no changes have been
	  detected in the local filesystem (source).
	  $ func deploy --build

	o Deploy without rebuilding, even if changes have been detected in the
	  local filesystem.
	  $ func deploy --build=false

	o Redeploy a function which has already been built and pushed. Works without
	  the use of a local container engine.  For example, if the function was
	  manually deleted from the cluster, it can be quickly redeployed with:
	  $ func deploy --build=false --push=false



```
func deploy
```

### Options

```
      --base-image string                  Override the base image for your function (host builder only)
      --build string[="true"]              Build the function. [auto|true|false]. ($FUNC_BUILD) (default "auto")
      --build-cafile string                Path to a PEM file with one or more CA certificates to trust during the build, for example the CA of a TLS-intercepting proxy. Used at build time only and not added to the function image. Pack builder only. A relative path is resolved against the function directory. Remembered for this copy of the function in .func/local.yaml, not in func.yaml; pass an empty value to clear it. Keep the file outside the function directory, or list it in .funcignore, so it is not copied with the source. REQUESTS_CA_BUNDLE (Python) and GIT_SSL_CAINFO (git) are set for the build to a bundle of the public root certificates and this file, unless set in the build envs, see docs/building-functions/custom-ca.md. ($FUNC_BUILD_CAFILE)
      --build-timestamp[=true|false]       Use the actual time as the created time for the docker image. This is only useful for buildpacks builder.
  -b, --builder string                     Builder to use when creating the function's container. Currently supported builders are "host", "pack" and "s2i". (default "pack")
      --builder-image string               Specify a custom builder image for use by the builder other than its default. ($FUNC_BUILDER_IMAGE)
  -c, --confirm[=true|false]               Prompt to confirm options interactively ($FUNC_CONFIRM)
      --deployer string                    Type of deployment to use: 'knative' for Knative Service, 'raw' for Kubernetes Deployment, or 'keda' for Deployment scaled by KEDA (HTTP or Kafka triggers) ($FUNC_DEPLOYER) (default "knative")
      --domain string                      Domain to use for the function's route.  Cluster must be configured with domain matching for the given domain (ignored if unrecognized) ($FUNC_DOMAIN)
  -e, --env stringArray                    Environment variable to set in the form NAME=VALUE. You may provide this flag multiple times for setting multiple environment variables. To unset, specify the environment variable name followed by a "-" (e.g., NAME-).
      --expose string                      External exposure mode: 'route' for an OpenShift Route (OpenShift clusters only), 'none' for cluster-local. Default: no exposure. Raw and keda deployers only. ($FUNC_EXPOSE)
  -h, --help[=true|false]                  help for deploy
  -i, --image string                       Full image name in the form [registry]/[namespace]/[name]:[tag]@[digest]. This option takes precedence over --registry. Specifying digest is optional, but if it is given, 'build' and 'push' phases are disabled. ($FUNC_IMAGE)
      --image-pull-secret string           Image pull secret to use when the function's image is in a private registry ($FUNC_IMAGE_PULL_SECRET)
      --management-disabled[=true|false]   Disable operator management of this function ($FUNC_MANAGEMENT_DISABLED)
  -n, --namespace string                   Deploy into a specific namespace. Will use the function's current namespace by default if already deployed, and the currently active context if it can be determined. ($FUNC_NAMESPACE) (default "default")
      --password string                    Password to use when pushing to the registry. ($FUNC_PASSWORD)
  -p, --path string                        Path to the function.  Default is current directory ($FUNC_PATH)
      --platform string                    Optionally specify a specific platform to build for (e.g. linux/amd64). ($FUNC_PLATFORM)
  -u, --push[=true|false]                  Push the function image to registry before deploying. ($FUNC_PUSH) (default true)
      --pvc-size string                    When triggering a remote deployment, set a custom volume size to allocate for the build operation ($FUNC_PVC_SIZE)
  -r, --registry string                    Container registry + registry namespace. (ex 'ghcr.io/myuser').  The full image name is automatically determined using this along with function name. ($FUNC_REGISTRY)
      --registry-authfile string           Path to a authentication file containing registry credentials ($FUNC_REGISTRY_AUTHFILE)
      --registry-insecure[=true|false]     Skip TLS certificate verification when communicating in HTTPS with the registry. The value is persisted over consecutive runs ($FUNC_REGISTRY_INSECURE)
  -R, --remote[=true|false]                Trigger a remote deployment. Default is to deploy and build from the local system ($FUNC_REMOTE)
      --remote-storage-class string        Specify a storage class to use for the volume on-cluster during remote builds
  -t, --revision string                    Revision of --source to build: a branch, a tag or a commit (default is the repository's default branch) ($FUNC_REVISION)
      --service-account string             Service account to be used in the deployed function ($FUNC_SERVICE_ACCOUNT)
  -s, --source string                      Repository to build the function from on the cluster, instead of the local directory ($FUNC_SOURCE)
  -d, --source-dir string                  Directory within --source containing the function (default is the root) ($FUNC_SOURCE_DIR)
      --token string                       Token to use when pushing to the registry. ($FUNC_TOKEN)
      --username string                    Username to use when pushing to the registry. ($FUNC_USERNAME)
  -v, --verbose[=true|false]               Print verbose logs ($FUNC_VERBOSE)
```

### SEE ALSO

* [func](func.md)	 - func manages Knative Functions

