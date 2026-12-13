## func delete

Undeploy one or more functions

### Synopsis

Undeploy one or more functions

With no names, undeploy the function in the current directory or at --path.
To undeploy functions by name, specify one or more names in the same namespace.
If a deletion fails, the command tries the remaining names and reports the failures.

No local files are deleted. When undeploying by project (not by name), on success
the local func.yaml is updated to reflect that the function is no longer deployed.


```
func delete [name...]
```

### Examples

```

# Undeploy the function defined in the local directory
func delete

# Undeploy the function 'myfunc' in namespace 'apps'
func delete myfunc --namespace apps

# Undeploy two functions in the same namespace
func delete foo bar

```

### Options

```
  -a, --all string             Delete all resources created for a function, eg. Pipelines, Secrets, etc. ($FUNC_ALL) (allowed values: "true", "false") (default "true")
  -c, --confirm[=true|false]   Prompt to confirm options interactively ($FUNC_CONFIRM)
  -h, --help[=true|false]      help for delete
  -n, --namespace string       The namespace when deleting by name. ($FUNC_NAMESPACE) (default "default")
  -p, --path string            Path to the function.  Default is current directory ($FUNC_PATH)
  -v, --verbose[=true|false]   Print verbose logs ($FUNC_VERBOSE)
```

### SEE ALSO

* [func](func.md)	 - func manages Knative Functions

