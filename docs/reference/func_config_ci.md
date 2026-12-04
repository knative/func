## func config ci

Generate a GitHub Workflow for function deployment

```
func config ci
```

### Options

```
      --binary-source string                      Full URL for downloading the func binary in the workflow, overriding the version-based download. Must be curl-able, returning the func binary or a tar.gz holding it (then also set --binary-subpath)
      --binary-subpath string                     Path of the func binary inside a tar.gz --binary-source download, e.g. "bin/func". Only effective together with --binary-source
      --branch string                             Use a custom branch name in the workflow
      --force[=true|false]                        Use to overwrite an existing GitHub workflow
  -h, --help[=true|false]                         help for ci
      --kubeconfig-secret-name string             Use a custom secret name in the workflow, e.g. secret.YOUR_CUSTOM_KUBECONFIG (default "KUBECONFIG")
  -p, --path string                               Path to the function.  Default is current directory ($FUNC_PATH)
      --platform string                           Pick a CI/CD platform for which a manifest will be generated. Currently only GitHub is supported. (default "github")
      --registry-login[=true|false]               Add a registry login step in the github workflow (default true)
      --registry-login-url-variable-name string   Use a custom registry login url variable name in the workflow, e.g. vars.YOUR_REGISTRY_LOGIN_URL (default "REGISTRY_LOGIN_URL")
      --registry-pass-secret-name string          Use a custom registry pass secret name in the workflow, e.g. secret.YOUR_REGISTRY_PASSWORD (default "REGISTRY_PASSWORD")
      --registry-url-variable-name string         Use a custom registry url variable name in the workflow, e.g. vars.YOUR_REGISTRY_URL (default "REGISTRY_URL")
      --registry-user-variable-name string        Use a custom registry user variable name in the workflow, e.g. vars.YOUR_REGISTRY_USER (default "REGISTRY_USERNAME")
      --remote[=true|false]                       Build the function on a Tekton-enabled cluster
      --self-hosted-runner[=true|false]           Use a 'self-hosted' runner instead of the default 'ubuntu-latest' for local runner execution
      --test-step[=true|false]                    Add a language-specific test step (supported: go, node, typescript, python, quarkus) (default true)
  -v, --verbose[=true|false]                      Print verbose logs ($FUNC_VERBOSE)
      --workflow-name string                      Use a custom workflow name (default "Func Deploy")
```

### SEE ALSO

* [func config](func_config.md)	 - Configure a function

