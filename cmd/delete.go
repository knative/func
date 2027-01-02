package cmd

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/AlecAivazis/survey/v2"
	"github.com/ory/viper"
	"github.com/spf13/cobra"

	"knative.dev/func/pkg/config"
	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/utils"
)

func NewDeleteCmd(newClient ClientFactory) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "delete [name...]",
		Short: "Undeploy one or more functions",
		Long: `Undeploy one or more functions

With no names, undeploy the function in the current directory or at --path.
To undeploy functions by name, specify one or more names in the same namespace.
If a deletion fails, the command tries the remaining names and reports the failures.

No local files are deleted. When undeploying by project (not by name), on success
the local func.yaml is updated to reflect that the function is no longer deployed.
`,
		Example: `
# Undeploy the function defined in the local directory
{{rootCmdUse}} delete

# Undeploy the function 'myfunc' in namespace 'apps'
{{rootCmdUse}} delete myfunc --namespace apps

# Undeploy two functions in the same namespace
{{rootCmdUse}} delete foo bar
`,
		SuggestFor:        []string{"remove", "del"},
		Aliases:           []string{"rm"},
		ValidArgsFunction: CompleteFunctionList,
		PreRunE:           bindEnv("path", "confirm", "all", "namespace", "verbose"),
		SilenceUsage:      true, // no usage dump on error
		RunE: func(cmd *cobra.Command, args []string) error {
			// Layer 2: Catch technical errors and provide CLI-specific user-friendly messages
			return wrapDeleteError(runDelete(cmd, args, newClient))
		},
	}

	// Config
	cfg, err := config.NewDefault()
	if err != nil {
		fmt.Fprintf(cmd.OutOrStdout(), "error loading config at '%v'. %v\n", config.File(), err)
	}

	// Flags
	cmd.Flags().StringP("namespace", "n", defaultNamespace(fn.Function{}, false), "The namespace when deleting by name. ($FUNC_NAMESPACE)")
	cmd.Flags().StringP("all", "a", "true", "Delete all resources created for a function, eg. Pipelines, Secrets, etc. ($FUNC_ALL) (allowed values: \"true\", \"false\")")
	addConfirmFlag(cmd, cfg.Confirm)
	addPathFlag(cmd)
	addVerboseFlag(cmd, cfg.Verbose)

	return cmd
}

func runDelete(cmd *cobra.Command, args []string, newClient ClientFactory) (err error) {
	cfg, err := newDeleteConfig(cmd, args)
	if err != nil {
		return
	}

	// If no name provided, check if function exists BEFORE prompting or connecting to cluster
	if len(cfg.Names) == 0 {
		f, err := fn.NewFunction(cfg.Path)
		if err != nil {
			return err
		}
		if !f.Initialized() {
			return NewErrNotInitializedFromPath(f.Root, "delete")
		}
	}

	if cfg, err = cfg.Prompt(); err != nil {
		return
	}

	client, done := newClient(ClientConfig{Verbose: cfg.Verbose})
	defer done()

	if len(cfg.Names) > 0 {
		var errs []error
		seen := make(map[string]bool)
		for _, name := range cfg.Names {
			if seen[name] {
				continue
			}
			seen[name] = true
			_, err := client.Remove(cmd.Context(), name, cfg.Namespace, fn.Function{}, cfg.All)
			if err != nil {
				if len(cfg.Names) == 1 {
					return err
				}
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
			}
		}
		return errors.Join(errs...)
	} else { // Otherwise; delete the function at path (cwd by default)
		f, err := fn.NewFunction(cfg.Path)
		if err != nil {
			return err
		}
		// updates f.Deploy.<Deployer|Namespace> (clears them on success)
		f, err = client.Remove(cmd.Context(), "", "", f, cfg.All)
		if err != nil {
			return err
		}
		return f.Write()
	}
}

type deleteConfig struct {
	Names     []string
	Namespace string
	Path      string
	All       bool
	Verbose   bool
}

// newDeleteConfig returns a config populated from the current execution context
// (args, flags and environment variables)
func newDeleteConfig(cmd *cobra.Command, args []string) (cfg deleteConfig, err error) {
	allStr := viper.GetString("all")
	all, err := strconv.ParseBool(allStr)
	if err != nil {
		return cfg, fmt.Errorf("invalid value for --all: %q (allowed values: \"true\", \"false\")", allStr)
	}

	cfg = deleteConfig{
		All:       all,
		Names:     args,
		Namespace: viper.GetString("namespace"),
		Path:      viper.GetString("path"),
		Verbose:   viper.GetBool("verbose"), // defined on root
	}

	for _, name := range cfg.Names {
		if err = utils.ValidateFunctionName(name); err != nil {
			return cfg, err
		}
	}

	if len(cfg.Names) == 0 && cmd.Flags().Changed("namespace") {
		// logically inconsistent to supply only a namespace.
		// Either use the function's local state in its entirety, or specify
		// both a name and a namespace to ignore any local function source.
		err = fmt.Errorf("must also specify a name when specifying namespace")
		return
	}
	if len(cfg.Names) > 0 && cmd.Flags().Changed("path") {
		// logically inconsistent to provide both a name and a path to source.
		// Either use the function's local state on disk (--path), or specify
		// a name and a namespace to ignore any local function source.
		err = ErrNameAndPathConflict
		return
	}
	return
}

// Prompt the user with value of config members, allowing for interaractive changes.
// Skipped if not in an interactive terminal (non-TTY), or if --yes (agree to
// all prompts) was explicitly set.
func (c deleteConfig) Prompt() (deleteConfig, error) {
	if !interactiveTerminal() || !viper.GetBool("confirm") {
		return c, nil
	}

	dc := c
	defaultName := deriveName(strings.Join(c.Names, " "), c.Path)
	var qs = []*survey.Question{
		{
			Name: "name",
			Prompt: &survey.Input{
				Message: "Function names to remove (space-separated):",
				Default: defaultName},
			Validate: func(val interface{}) error {
				if err := survey.Required(strings.TrimSpace(val.(string))); err != nil {
					return err
				}
				for _, name := range strings.Fields(val.(string)) {
					if err := utils.ValidateFunctionName(name); err != nil {
						return err
					}
				}
				return nil
			},
		},
		{
			Name: "all",
			Prompt: &survey.Confirm{
				Message: "Do you want to delete all resources?",
				Default: c.All,
			},
		},
	}
	answers := struct {
		Name string
		All  bool
	}{}

	err := survey.Ask(qs, &answers)
	if err != nil {
		return dc, err
	}

	dc.Names = resolveDeleteNames(c.Names, answers.Name, defaultName)
	dc.All = answers.All

	return dc, err
}

// resolveDeleteNames decides which function names to delete after the
// interactive --confirm prompt.
//
// When the command was invoked without any explicit names and the user
// accepts the derived default (the name of the function at --path), no names
// are returned so that runDelete deletes that function from its local state,
// honoring its own deployed namespace and updating func.yaml. Returning the
// accepted default as a name instead would switch runDelete to the
// delete-by-name path, which targets the active namespace rather than the
// namespace the function is deployed in. See issue #4386.
func resolveDeleteNames(explicitNames []string, answer, derivedDefault string) []string {
	if len(explicitNames) == 0 && derivedDefault != "" &&
		strings.TrimSpace(answer) == derivedDefault {
		return nil
	}
	return strings.Fields(answer)
}
