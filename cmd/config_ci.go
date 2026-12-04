package cmd

import (
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/ory/viper"
	"github.com/spf13/cobra"

	"knative.dev/func/cmd/common"
	"knative.dev/func/pkg/ci/github"
	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/version"
)

// gitDescribeSuffix matches the "-N-gHASH" suffix produced by git describe
// on commits that are not exactly on a release tag.
var gitDescribeSuffix = regexp.MustCompile(`-\d+-g[0-9a-f]+$`)

// ciGeneratorFactory creates a CIGenerator from resolved CLI flag values.
// Using a factory allows tests to capture the resolved config and inject
// a mock generator without running the real implementation.
type ciGeneratorFactory func(github.WorkflowConfig, github.WorkflowWriter, io.Writer, bool) fn.CIGenerator

const (
	ConfigCIFeatureFlag              = "FUNC_ENABLE_CI_CONFIG"
	pathFlag                         = "path"
	platformFlag                     = "platform"
	branchFlag                       = "branch"
	workflowNameFlag                 = "workflow-name"
	kubeconfigSecretNameFlag         = "kubeconfig-secret-name"
	registryLoginUrlVariableNameFlag = "registry-login-url-variable-name"
	registryUserVariableNameFlag     = "registry-user-variable-name"
	registryPassSecretNameFlag       = "registry-pass-secret-name"
	registryUrlVariableNameFlag      = "registry-url-variable-name"
	binarySourceFlag                 = "binary-source"
	binarySubpathFlag                = "binary-subpath"
	registryLoginFlag                = "registry-login"
	workflowDispatchFlag             = "workflow-dispatch"
	remoteBuildFlag                  = "remote"
	selfHostedRunnerFlag             = "self-hosted-runner"
	testStepFlag                     = "test-step"
	forceFlag                        = "force"
	verboseFlag                      = "verbose"
)

func NewConfigCICmd(
	loaderSaver common.FunctionLoaderSaver,
	workflowWriter github.WorkflowWriter,
	currentBranch common.CurrentBranchFunc,
	workingDir common.WorkDirFunc,
	newCIGenerator ciGeneratorFactory,
	newClient ClientFactory,
) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ci",
		Short: "Generate a GitHub Workflow for function deployment",
		PreRunE: bindEnv(
			pathFlag,
			platformFlag,
			registryLoginFlag,
			workflowNameFlag,
			kubeconfigSecretNameFlag,
			registryLoginUrlVariableNameFlag,
			registryUserVariableNameFlag,
			registryPassSecretNameFlag,
			registryUrlVariableNameFlag,
			binarySourceFlag,
			binarySubpathFlag,
			workflowDispatchFlag,
			remoteBuildFlag,
			selfHostedRunnerFlag,
			testStepFlag,
			branchFlag,
			forceFlag,
			verboseFlag,
		),
		RunE: func(cmd *cobra.Command, args []string) (err error) {
			// Detect explicit config via CLI flag or env var
			workflowNameExplicit :=
				cmd.Flags().Changed(workflowNameFlag) || viper.IsSet(workflowNameFlag)

			return runConfigCIGitHub(
				cmd,
				workflowWriter,
				loaderSaver,
				currentBranch,
				workingDir,
				workflowNameExplicit,
				newCIGenerator,
				newClient,
			)
		},
	}

	addPathFlag(cmd)

	cmd.Flags().String(
		platformFlag,
		github.DefaultPlatform,
		"Pick a CI/CD platform for which a manifest will be generated. Currently only GitHub is supported.",
	)

	cmd.Flags().String(
		branchFlag,
		"",
		"Use a custom branch name in the workflow",
	)

	cmd.Flags().String(
		workflowNameFlag,
		github.DefaultWorkflowName,
		"Use a custom workflow name",
	)

	cmd.Flags().String(
		kubeconfigSecretNameFlag,
		github.DefaultKubeconfigSecretName,
		"Use a custom secret name in the workflow, e.g. secret.YOUR_CUSTOM_KUBECONFIG",
	)

	cmd.Flags().String(
		registryLoginUrlVariableNameFlag,
		github.DefaultRegistryLoginUrlVariableName,
		"Use a custom registry login url variable name in the workflow, e.g. vars.YOUR_REGISTRY_LOGIN_URL",
	)

	cmd.Flags().String(
		registryUserVariableNameFlag,
		github.DefaultRegistryUserVariableName,
		"Use a custom registry user variable name in the workflow, e.g. vars.YOUR_REGISTRY_USER",
	)

	cmd.Flags().String(
		registryPassSecretNameFlag,
		github.DefaultRegistryPassSecretName,
		"Use a custom registry pass secret name in the workflow, e.g. secret.YOUR_REGISTRY_PASSWORD",
	)

	cmd.Flags().String(
		registryUrlVariableNameFlag,
		github.DefaultRegistryUrlVariableName,
		"Use a custom registry url variable name in the workflow, e.g. vars.YOUR_REGISTRY_URL",
	)

	cmd.Flags().String(
		binarySourceFlag,
		"",
		"Full URL for downloading the func binary in the workflow, overriding the version-based download. Must be curl-able, returning the func binary or a tar.gz holding it (then also set --binary-subpath)",
	)

	cmd.Flags().String(
		binarySubpathFlag,
		"",
		"Path of the func binary inside a tar.gz --binary-source download, e.g. \"bin/func\". Only effective together with --binary-source",
	)

	cmd.Flags().Bool(
		registryLoginFlag,
		github.DefaultRegistryLogin,
		"Add a registry login step in the github workflow",
	)

	cmd.Flags().Bool(
		workflowDispatchFlag,
		github.DefaultWorkflowDispatch,
		"Add a workflow dispatch trigger for manual workflow execution",
	)
	_ = cmd.Flags().MarkHidden(workflowDispatchFlag)

	cmd.Flags().Bool(
		remoteBuildFlag,
		github.DefaultRemoteBuild,
		"Build the function on a Tekton-enabled cluster",
	)

	cmd.Flags().Bool(
		selfHostedRunnerFlag,
		github.DefaultSelfHostedRunner,
		"Use a 'self-hosted' runner instead of the default 'ubuntu-latest' for local runner execution",
	)

	cmd.Flags().Bool(
		testStepFlag,
		github.DefaultTestStep,
		"Add a language-specific test step (supported: go, node, typescript, python, quarkus)",
	)

	cmd.Flags().Bool(
		forceFlag,
		github.DefaultForce,
		"Use to overwrite an existing GitHub workflow",
	)

	addVerboseFlag(cmd, github.DefaultVerbose)

	return cmd
}

func runConfigCIGitHub(
	cmd *cobra.Command,
	workflowWriter github.WorkflowWriter,
	fnLoaderSaver common.FunctionLoaderSaver,
	currentBranch common.CurrentBranchFunc,
	workingDir common.WorkDirFunc,
	workflowNameExplicit bool,
	newCIGenerator ciGeneratorFactory,
	newClient ClientFactory,
) error {
	cfg, f, err := newConfigAndLoadedFunc(
		fnLoaderSaver,
		currentBranch,
		workingDir,
		workflowNameExplicit,
	)
	if err != nil {
		return err
	}

	verbose := viper.GetBool(verboseFlag)
	ciGenerator := newCIGenerator(cfg, workflowWriter, cmd.OutOrStdout(), verbose)

	client, done := newClient(
		ClientConfig{Verbose: verbose},
		fn.WithCIGenerator(ciGenerator),
	)
	defer done()

	if err := client.GenerateCIWorkflow(cmd.Context(), f); err != nil {
		return err
	}

	return nil
}

func newConfigAndLoadedFunc(
	fnLoader common.FunctionLoader,
	currentBranch common.CurrentBranchFunc,
	workingDir common.WorkDirFunc,
	workflowNameExplicit bool,
) (github.WorkflowConfig, fn.Function, error) {
	if err := resolvePlatform(); err != nil {
		return github.WorkflowConfig{}, fn.Function{}, err
	}

	path, err := resolvePath(workingDir)
	if err != nil {
		return github.WorkflowConfig{}, fn.Function{}, err
	}

	branch, err := resolveBranch(path, currentBranch)
	if err != nil {
		return github.WorkflowConfig{}, fn.Function{}, err
	}

	workflowName := resolveWorkflowName(workflowNameExplicit)

	if err := resolveBinarySourceFlags(); err != nil {
		return github.WorkflowConfig{}, fn.Function{}, err
	}

	f, err := fnLoader.Load(path)
	if err != nil {
		return github.WorkflowConfig{}, fn.Function{}, err
	}

	return github.WorkflowConfig{
		GithubWorkflowDir:      github.DefaultGitHubWorkflowDir,
		GithubWorkflowFilename: github.DefaultGitHubWorkflowFilename,
		Branch:                 branch,
		WorkflowName:           workflowName,
		KubeconfigSecret:       viper.GetString(kubeconfigSecretNameFlag),
		RegistryLoginUrlVar:    viper.GetString(registryLoginUrlVariableNameFlag),
		RegistryUserVar:        viper.GetString(registryUserVariableNameFlag),
		RegistryPassSecret:     viper.GetString(registryPassSecretNameFlag),
		RegistryUrlVar:         viper.GetString(registryUrlVariableNameFlag),
		FuncCliVersion:         gitDescribeSuffix.ReplaceAllString(version.Kver, ""),
		BinarySource:           viper.GetString(binarySourceFlag),
		BinarySubpath:          viper.GetString(binarySubpathFlag),
		RegistryLogin:          viper.GetBool(registryLoginFlag),
		SelfHostedRunner:       viper.GetBool(selfHostedRunnerFlag),
		RemoteBuild:            viper.GetBool(remoteBuildFlag),
		WorkflowDispatch:       viper.GetBool(workflowDispatchFlag),
		TestStep:               viper.GetBool(testStepFlag),
		Force:                  viper.GetBool(forceFlag),
	}, f, nil
}

func resolvePlatform() error {
	platform := viper.GetString(platformFlag)
	if platform == "" {
		return fmt.Errorf("platform must not be empty, supported: %s", github.DefaultPlatform)
	}
	if strings.ToLower(platform) != github.DefaultPlatform {
		return fmt.Errorf("%s support is not implemented, supported: %s", platform, github.DefaultPlatform)
	}

	return nil
}

func resolvePath(workingDir common.WorkDirFunc) (string, error) {
	path := viper.GetString(pathFlag)
	if path != "" && path != "." {
		return path, nil
	}

	cwd, err := workingDir()
	if err != nil {
		return "", err
	}

	return cwd, nil
}

func resolveBranch(path string, currentBranch common.CurrentBranchFunc) (string, error) {
	branch := viper.GetString(branchFlag)
	if branch != "" {
		return branch, nil
	}

	branch, err := currentBranch(path)
	if err != nil {
		return "", err
	}

	return branch, nil
}

// resolveBinarySourceFlags validates the binary source flag combination.
// --binary-subpath denotes the path of the binary inside a tar.gz download
// and is only meaningful together with --binary-source.
func resolveBinarySourceFlags() error {
	if viper.GetString(binarySubpathFlag) != "" && viper.GetString(binarySourceFlag) == "" {
		return fmt.Errorf(
			"--%s requires --%s to be set as well, it denotes the path of the binary inside a tar.gz --%s download",
			binarySubpathFlag, binarySourceFlag, binarySourceFlag)
	}

	return nil
}

func resolveWorkflowName(explicit bool) string {
	workflowName := viper.GetString(workflowNameFlag)
	if explicit {
		return workflowName
	}

	if viper.GetBool(remoteBuildFlag) {
		return github.DefaultRemoteBuildWorkflowName
	}

	return github.DefaultWorkflowName
}

// NewCIGeneratorFactory returns the default production factory that
// constructs a github.WorkflowGenerator from resolved flag values.
func NewCIGeneratorFactory() ciGeneratorFactory {
	return func(cfg github.WorkflowConfig, ww github.WorkflowWriter, mw io.Writer, v bool) fn.CIGenerator {
		return github.NewWorkflowGenerator(
			github.WithWorkflowConfig(cfg),
			github.WithWorkflowWriter(ww),
			github.WithMessageWriter(mw),
			github.WithVerbose(v),
		)
	}
}

// NewTestCIGeneratorFactory returns a test factory that captures the resolved
// WorkflowConfig and returns the given mock as the CIGenerator.
func NewTestCIGeneratorFactory(mock *github.WorkflowGeneratorMock) ciGeneratorFactory {
	return func(cfg github.WorkflowConfig, _ github.WorkflowWriter, _ io.Writer, _ bool) fn.CIGenerator {
		mock.Config = cfg
		return mock
	}
}
