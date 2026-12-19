## func build

Build a function container

### Synopsis


NAME
	func build - Build a function container locally without deploying

SYNOPSIS
	func build [-r|--registry] [--builder] [--builder-image]
		         [--push] [--username] [--password] [--token]
	             [--platform] [-p|--path] [-c|--confirm] [-v|--verbose]
		         [--build-timestamp] [--registry-insecure] [--registry-authfile]
		         [--build-cafile]

DESCRIPTION

	Builds a function's container image and optionally pushes it to the
	configured container registry.

	By default building is handled automatically when deploying (see the deploy
	subcommand). However, sometimes it is useful to build a function container
	outside of this normal deployment process, for example for testing or during
	composition when integrating with other systems. Additionally, the container
	can be pushed to the configured registry using the --push option.

	When building a function for the first time, either a registry or explicit
	image name is required.  Subsequent builds will reuse these option values.

EXAMPLES

	o Build a function container using the given registry.
	  The full image name will be calculated using the registry and function name.
	  $ func build --registry registry.example.com/alice

	o Build a function container using an explicit image name, ignoring registry
	  and function name.
	  $ func build --image registry.example.com/alice/f:latest

	o Rebuild a function using prior values to determine container name.
	  $ func build

	o Build a function specifying the Source-to-Image (S2I) builder
	  $ func build --builder=s2i

	o Build a function specifying the Pack builder with a custom Buildpack
	  builder image.
	  $ func build --builder=pack --builder-image=cnbs/sample-builder:bionic



```
func build
```

### Options

```
      --base-image string                Override the base image for your function (host builder only)
      --build-cafile string              Path to a PEM file with one or more CA certificates to trust during the build, for example the CA of a TLS-intercepting proxy. Used at build time only and not added to the function image. Pack builder only. A relative path is resolved against the function directory. Remembered for this copy of the function in .func/local.yaml, not in func.yaml; pass an empty value to clear it. Keep the file outside the function directory, or list it in .funcignore, so it is not copied with the source. REQUESTS_CA_BUNDLE (Python) and GIT_SSL_CAINFO (git) are set for the build to a bundle of the public root certificates and this file, unless set in the build envs, see docs/building-functions/custom-ca.md. ($FUNC_BUILD_CAFILE)
      --build-timestamp[=true|false]     Use the actual time as the created time for the docker image. This is only useful for buildpacks builder.
  -b, --builder string                   Builder to use when creating the function's container. Currently supported builders are "host", "pack" and "s2i". ($FUNC_BUILDER) (default "pack")
      --builder-image string             Specify a custom builder image for use by the builder other than its default. ($FUNC_BUILDER_IMAGE)
  -c, --confirm[=true|false]             Prompt to confirm options interactively ($FUNC_CONFIRM)
  -h, --help[=true|false]                help for build
  -i, --image string                     Full image name in the form [registry]/[namespace]/[name]:[tag] (optional). This option takes precedence over --registry ($FUNC_IMAGE)
      --password string                  Password to use when pushing to the registry. ($FUNC_PASSWORD)
  -p, --path string                      Path to the function.  Default is current directory ($FUNC_PATH)
      --platform string                  Optionally specify a target platform, for example "linux/amd64" when using the s2i or pack build strategy
  -u, --push[=true|false]                Attempt to push the function image to the configured registry after being successfully built
  -r, --registry string                  Container registry + registry namespace. (ex 'ghcr.io/myuser').  The full image name is automatically determined using this along with function name. ($FUNC_REGISTRY)
      --registry-authfile string         Path to a authentication file containing registry credentials ($FUNC_REGISTRY_AUTHFILE)
      --registry-insecure[=true|false]   Skip TLS certificate verification when communicating in HTTPS with the registry. The value is persisted over consecutive runs ($FUNC_REGISTRY_INSECURE)
      --token string                     Token to use when pushing to the registry. ($FUNC_TOKEN)
      --username string                  Username to use when pushing to the registry. ($FUNC_USERNAME)
  -v, --verbose[=true|false]             Print verbose logs ($FUNC_VERBOSE)
```

### SEE ALSO

* [func](func.md)	 - func manages Knative Functions

