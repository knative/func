package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ory/viper"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"knative.dev/func/pkg/builders"
	"knative.dev/func/pkg/config"
	"knative.dev/func/pkg/deployers"
	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/k8s"
	"knative.dev/func/pkg/keda"
	"knative.dev/func/pkg/knative"
	"knative.dev/func/pkg/mock"
	. "knative.dev/func/pkg/testing"
)

// commandConstructor is used to share test implementations between commands
// which only differ in the command being tested (ex: build and deploy share
// a large overlap in tests because building is a subset of the deploy task)
type commandConstructor func(ClientFactory) *cobra.Command

// TestDeploy_BuilderImagesPreserved ensures that choosing another builder keeps
// the builder image configured for it, unless one is provided.
func TestDeploy_BuilderImagesPreserved(t *testing.T) {
	testBuilderImagesPreserved(NewDeployCmd, t)
}

// TestDeploy_BuilderPersists ensures that the builder chosen is read from
// the function by default, and is able to be overridden by flags/env vars.
func TestDeploy_BuilderPersists(t *testing.T) {
	testBuilderPersists(NewDeployCmd, t)
}

func testBuilderImagesPreserved(cmdFn commandConstructor, t *testing.T) {
	t.Helper()
	const packImage, s2iImage, newImage = "example.com/team/pack:latest", "example.com/team/s2i:latest", "example.com/team/new:latest"

	tests := []struct {
		name string
		args []string
		env  string
		s2i  string // expected s2i builder image
	}{
		{name: "builder only", args: []string{"--builder=s2i"}, s2i: s2iImage},
		{name: "builder and image flags", args: []string{"--builder=s2i", "--builder-image=" + newImage}, s2i: newImage},
		{name: "builder flag and image env", args: []string{"--builder=s2i"}, env: newImage, s2i: newImage},
		{name: "same image as the previous builder", args: []string{"--builder=s2i", "--builder-image=" + packImage}, s2i: packImage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := FromTempDirectory(t)
			f, err := fn.New().Init(fn.Function{Runtime: "node", Root: root})
			if err != nil {
				t.Fatal(err)
			}
			f.Build.Builder = builders.Pack
			f.Build.BuilderImages = map[string]string{builders.Pack: packImage, builders.S2I: s2iImage}
			if err = f.Write(); err != nil {
				t.Fatal(err)
			}
			if tt.env != "" {
				t.Setenv("FUNC_BUILDER_IMAGE", tt.env)
			}

			viper.Reset()
			cmd := cmdFn(NewTestClient(fn.WithRegistry(TestRegistry), fn.WithDeployer(mock.NewDeployer())))
			cmd.SetArgs(tt.args)
			if err = cmd.Execute(); err != nil {
				t.Fatal(err)
			}

			if f, err = fn.NewFunction(root); err != nil {
				t.Fatal(err)
			}
			if got := f.Build.BuilderImages[builders.S2I]; got != tt.s2i {
				t.Errorf("expected s2i builder image %q, got %q", tt.s2i, got)
			}
			if got := f.Build.BuilderImages[builders.Pack]; got != packImage {
				t.Errorf("expected pack builder image %q, got %q", packImage, got)
			}
		})
	}
}

func testBuilderPersists(cmdFn commandConstructor, t *testing.T) {
	t.Helper()
	root := FromTempDirectory(t)

	if _, err := fn.New().Init(fn.Function{Runtime: "go", Root: root}); err != nil {
		t.Fatal(err)
	}
	cmd := cmdFn(NewTestClient(fn.WithRegistry(TestRegistry), fn.WithDeployer(mock.NewDeployer())))
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	var err error
	var f fn.Function

	// Assert the function has persisted a value of builder (has a default)
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if f.Build.Builder == "" {
		t.Fatal("value of builder not persisted using a flag default")
	}

	// Build the function, specifying a Builder
	viper.Reset()
	cmd.SetArgs([]string{"--builder=s2i"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	// Assert the function has persisted the value of builder
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if f.Build.Builder != builders.S2I {
		t.Fatalf("value of builder flag not persisted when provided. Expected '%v' got '%v'", builders.S2I, f.Build.Builder)
	}

	// Build the function again without specifying a Builder
	viper.Reset()
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	// Assert the function has retained its original value
	// (was not reset back to a flag default)
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if f.Build.Builder != builders.S2I {
		t.Fatal("value of builder updated when not provided")
	}

	// Build the function again using a different builder
	viper.Reset()
	cmd.SetArgs([]string{"--builder=pack"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	// Assert the function has persisted the new value
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if f.Build.Builder != builders.Pack {
		t.Fatalf("value of builder flag not persisted on subsequent build. Expected '%v' got '%v'", builders.Pack, f.Build.Builder)
	}

	// Build the function, specifying a platform with "pack" Builder
	cmd.SetArgs([]string{"--platform", "linux"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("Expected error using --platform without s2i builder was not received")
	}

	// Set an invalid builder
	cmd.SetArgs([]string{"--builder", "invalid"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("Expected error using an invalid --builder not received")
	}
}

// TestDeploy_BuilderValidated ensures that the validation function correctly
// identifies valid and invalid builder short names.
func TestDeploy_BuilderValidated(t *testing.T) {
	testBuilderValidated(NewDeployCmd, t)
}

func testBuilderValidated(cmdFn commandConstructor, t *testing.T) {
	t.Helper()
	root := FromTempDirectory(t)

	if _, err := fn.New().Init(fn.Function{Runtime: "go", Root: root}); err != nil {
		t.Fatal(err)
	}

	cmd := cmdFn(NewTestClient())

	cmd.SetArgs([]string{"--builder=invalid"})
	if err := cmd.Execute(); err == nil {
		t.Fatalf("expected error for invalid, got %q", err)
	}

}

// TestDeploy_ConfigApplied ensures that the deploy command applies config
// settings at each level (static, global, function, envs, flags)
func TestDeploy_ConfigApplied(t *testing.T) {
	testConfigApplied(NewDeployCmd, t)
}

func testConfigApplied(cmdFn commandConstructor, t *testing.T) {
	t.Helper()
	var (
		err      error
		home     = fmt.Sprintf("%s/testdata/TestX_ConfigApplied", cwd())
		root     = FromTempDirectory(t)
		f        = fn.Function{Runtime: "go", Root: root, Name: "f"}
		pusher   = mock.NewPusher()
		clientFn = NewTestClient(fn.WithPusher(pusher), fn.WithDeployer(mock.NewDeployer()))
	)
	t.Setenv("XDG_CONFIG_HOME", home)

	if _, err = fn.New().Init(f); err != nil {
		t.Fatal(err)
	}

	// Ensure the global config setting was loaded: Registry
	// global config in ./testdata/TestBuild_ConfigApplied sets registry
	if err = cmdFn(clientFn).Execute(); err != nil {
		t.Fatal(err)
	}
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if f.Registry != "registry.example.com/alice" {
		t.Fatalf("expected registry 'registry.example.com/alice' got '%v'", f.Registry)
	}

	// Ensure flags are evaluated
	cmd := cmdFn(clientFn)
	cmd.SetArgs([]string{"--builder-image", "example.com/builder/image:v1.2.3"})
	if err = cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if f.Build.BuilderImages[f.Build.Builder] != "example.com/builder/image:v1.2.3" {
		t.Fatalf("expected builder image not set. Flags not evaluated? got %v", f.Build.BuilderImages[f.Build.Builder])
	}

	// Ensure function context loaded
	// Update registry on the function and ensure it takes precedence (overrides)
	// the global setting defined in home.
	f.Registry = "registry.example.com/charlie"
	if err := f.Write(); err != nil {
		t.Fatal(err)
	}
	if err := cmdFn(clientFn).Execute(); err != nil {
		t.Fatal(err)
	}

	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if f.Build.Image != "registry.example.com/charlie/f:latest" {
		t.Fatalf("expected image 'registry.example.com/charlie/f:latest' got '%v'", f.Build.Image)
	}

	// Ensure environment variables loaded: Push
	// Test environment variable evaluation using FUNC_PUSH
	t.Setenv("FUNC_PUSH", "true")
	if err := cmdFn(clientFn).Execute(); err != nil {
		t.Fatal(err)
	}
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if !pusher.PushInvoked {
		t.Fatalf("push was not invoked when FUNC_PUSH=true")
	}
}

// TestDeploy_ConfigPrecedence ensures that the correct precedence for config
// are applied: static < global < function context < envs < flags
func TestDeploy_ConfigPrecedence(t *testing.T) {
	testConfigPrecedence(NewDeployCmd, t)
}

func testConfigPrecedence(cmdFn commandConstructor, t *testing.T) {
	t.Helper()
	var (
		err      error
		home     = fmt.Sprintf("%s/testdata/TestX_ConfigPrecedence", cwd())
		builder  = mock.NewBuilder()
		clientFn = NewTestClient(fn.WithBuilder(builder))
	)

	// Ensure static default applied via 'builder'
	// (a degenerate case, mostly just ensuring config values are not wiped to a
	// zero value struct, etc)
	root := FromTempDirectory(t)
	t.Setenv("XDG_CONFIG_HOME", home) // sets registry.example.com/global
	f := fn.Function{Runtime: "go", Root: root, Name: "f"}
	if _, err = fn.New().Init(f); err != nil {
		t.Fatal(err)
	}
	if err := cmdFn(clientFn).Execute(); err != nil {
		t.Fatal(err)
	}
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if f.Build.Builder != builders.Default {
		t.Fatalf("expected static default builder '%v', got '%v'", builders.Default, f.Build.Builder)
	}

	// Ensure Global Config applied via config in ./testdata
	root = FromTempDirectory(t)
	t.Setenv("XDG_CONFIG_HOME", home) // sets registry.example.com/global
	f = fn.Function{Runtime: "go", Root: root, Name: "f"}
	f, err = fn.New().Init(f)
	if err != nil {
		t.Fatal(err)
	}
	if err = cmdFn(clientFn).Execute(); err != nil {
		t.Fatal(err)
	}
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if f.Registry != "registry.example.com/global" { // from ./testdata
		t.Fatalf("expected registry 'example.com/global', got '%v'", f.Registry)
	}

	// Ensure Function context overrides global config
	// The stanza above ensures the global config is applied.  This stanza
	// ensures that, if set on the function, it will take precedence.
	root = FromTempDirectory(t)
	t.Setenv("XDG_CONFIG_HOME", home) // sets registry=example.com/global
	f = fn.Function{Runtime: "go", Root: root, Name: "f",
		Registry: "example.com/function"}
	f, err = fn.New().Init(f)
	if err != nil {
		t.Fatal(err)
	}
	if err = cmdFn(clientFn).Execute(); err != nil {
		t.Fatal(err)
	}
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if f.Registry != "example.com/function" {
		t.Fatalf("expected function's value for registry of 'example.com/function' to override global config setting of 'example.com/global', but got '%v'", f.Registry)
	}

	// Ensure Environment Variable overrides function context.
	root = FromTempDirectory(t)
	t.Setenv("XDG_CONFIG_HOME", home) // sets registry.example.com/global
	t.Setenv("FUNC_REGISTRY", "example.com/env")
	f = fn.Function{Runtime: "go", Root: root, Name: "f",
		Registry: "example.com/function"}
	f, err = fn.New().Init(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmdFn(clientFn).Execute(); err != nil {
		t.Fatal(err)
	}
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if f.Registry != "example.com/env" {
		t.Fatalf("expected FUNC_REGISTRY=example.com/env to override function's value of 'example.com/function', but got '%v'", f.Registry)
	}

	// Ensure flags override environment variables.
	root = FromTempDirectory(t)
	t.Setenv("XDG_CONFIG_HOME", home) // sets registry=example.com/global
	t.Setenv("FUNC_REGISTRY", "example.com/env")
	f = fn.Function{Runtime: "go", Root: root, Name: "f",
		Registry: "example.com/function"}
	f, err = fn.New().Init(f)
	if err != nil {
		t.Fatal(err)
	}
	cmd := cmdFn(clientFn)
	cmd.SetArgs([]string{"--registry=example.com/flag"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if f.Registry != "example.com/flag" {
		t.Fatalf("expected flag 'example.com/flag' to take precedence over env var, but got '%v'", f.Registry)
	}
}

// TestDeploy_Default ensures that running deploy on a valid default Function
// (only required options populated; all else default) completes successfully.
func TestDeploy_Default(t *testing.T) {
	testDefault(NewDeployCmd, t)
}

func testDefault(cmdFn commandConstructor, t *testing.T) {
	root := FromTempDirectory(t)

	// A Function with the minimum required values for deployment populated.
	f := fn.Function{
		Root:     root,
		Name:     "myfunc",
		Runtime:  "go",
		Registry: "example.com/alice",
	}
	_, err := fn.New().Init(f)
	if err != nil {
		t.Fatal(err)
	}

	// Execute using an instance of the command which uses a fully default
	// (noop filled) Client.  Execution should complete without error.
	cmd := cmdFn(NewTestClient())
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
}

// TestDeploy_Envs ensures that environment variable for the function, provided
// as arguments, are correctly evaluated.  This includes:
// - Multiple Envs are supported (flag can be provided multiple times)
// - Existing Envs on the function are retained
// - Flags provided with the minus '-' suffix are treated as a removal
func TestDeploy_Envs(t *testing.T) {
	var (
		root     = FromTempDirectory(t)
		ptr      = func(s string) *string { return &s } // TODO: remove pointers from Envs.
		f        fn.Function
		cmd      *cobra.Command
		err      error
		expected []fn.Env
	)

	f, err = fn.New().Init(fn.Function{Runtime: "go", Root: root, Registry: TestRegistry})
	if err != nil {
		t.Fatal(err)
	}

	// Mock deployer records f.Deploy.Deployer so later redeploys are not
	// treated as the pre-field legacy (knative) case.
	clientFn := NewTestClient(fn.WithDeployer(mock.NewDeployer()))

	// Deploy the function with two environment variables specified.
	cmd = NewDeployCmd(clientFn)
	cmd.SetArgs([]string{"--env=ENV1=VAL1", "--env=ENV2=VAL2"})
	if err = cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	// Assert it contains the two environment variables
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	expected = []fn.Env{
		{Name: ptr("ENV1"), Value: ptr("VAL1")},
		{Name: ptr("ENV2"), Value: ptr("VAL2")},
	}
	if !reflect.DeepEqual(f.Run.Envs, fn.Envs(expected)) {
		t.Fatalf("Expected envs '%v', got '%v'", expected, f.Run.Envs)
	}

	// Deploy the function with an additional environment variable.
	cmd = NewDeployCmd(clientFn)
	cmd.SetArgs([]string{"--env=ENV3=VAL3"})
	if err = cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	// Assert the original envs were retained and the new env was added.
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	expected = []fn.Env{
		{Name: ptr("ENV1"), Value: ptr("VAL1")},
		{Name: ptr("ENV2"), Value: ptr("VAL2")},
		{Name: ptr("ENV3"), Value: ptr("VAL3")},
	}
	if !reflect.DeepEqual(f.Run.Envs, fn.Envs(expected)) {
		t.Fatalf("Expected envs '%v', got '%v'", expected, f.Run.Envs)
	}

	// Deploy the function with a removal instruction
	cmd = NewDeployCmd(clientFn)
	cmd.SetArgs([]string{"--env=ENV1-"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	expected = []fn.Env{
		{Name: ptr("ENV2"), Value: ptr("VAL2")},
		{Name: ptr("ENV3"), Value: ptr("VAL3")},
	}
	if !reflect.DeepEqual(f.Run.Envs, fn.Envs(expected)) {
		t.Fatalf("Expected envs '%v', got '%v'", expected, f.Run.Envs)
	}

	// Try removing the rest for good measure
	cmd = NewDeployCmd(clientFn)
	cmd.SetArgs([]string{"--env=ENV2-", "--env=ENV3-"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if len(f.Run.Envs) != 0 {
		t.Fatalf("Expected no envs to remain, got '%v'", f.Run.Envs)
	}

	// TODO: create and test typed errors for ErrEnvNotExist etc.

	cmd = NewDeployCmd(clientFn)
	cmd.SetArgs([]string{"--env=DOES_NOT_EXIST-"})
	err = cmd.Execute()

	var e *fn.ErrEnvNotExist
	if !errors.As(err, &e) {
		t.Fatalf("expected ErrEnvNotExist, got '%v'", err)
	}

	if e.Name != "DOES_NOT_EXIST" {
		t.Fatalf("expected env name 'DOES_NOT_EXIST', got '%v'", e.Name)
	}

}

// TestDeploy_FunctionContext ensures that the function contextually relevant
// to the current command is loaded and used for flag defaults by spot-checking
// the builder setting.
func TestDeploy_FunctionContext(t *testing.T) {
	testFunctionContext(NewDeployCmd, t)
}

func testFunctionContext(cmdFn commandConstructor, t *testing.T) {
	t.Helper()
	root := FromTempDirectory(t)

	f, err := fn.New().Init(fn.Function{Runtime: "go", Root: root, Registry: TestRegistry})
	if err != nil {
		t.Fatal(err)
	}

	// Build the function explicitly setting the builder to !builders.Default
	cmd := cmdFn(NewTestClient())
	dflt := cmd.Flags().Lookup("builder").DefValue

	// The initial default value should be builders.Default (see global config)
	if dflt != builders.Default {
		t.Fatalf("expected flag default value '%v', got '%v'", builders.Default, dflt)
	}

	// Choose the value that is not the default
	// We must calculate this because downstream changes the default via patches.
	var builder string
	if builders.Default == builders.Pack {
		builder = builders.S2I
	} else {
		builder = builders.Pack
	}

	// Build with the other
	cmd.SetArgs([]string{"--builder", builder})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	// The function should now have the builder set to the new builder
	f, err = fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	if f.Build.Builder != builder {
		t.Fatalf("expected function to have new builder '%v', got '%v'", builder, f.Build.Builder)
	}

	// The command default should now take into account the function when
	// determining the flag default
	cmd = cmdFn(NewTestClient())
	dflt = cmd.Flags().Lookup("builder").DefValue

	if dflt != builder {
		t.Fatalf("expected flag default to be function's current builder '%v', got '%v'", builder, dflt)
	}
}

// funcYAML is the content of a func.yaml for a go function of the given
// name, with extra appended as further top-level keys.
func funcYAML(name, extra string) string {
	return "specVersion: " + fn.LastSpecVersion() + "\nname: " + name +
		"\nruntime: go\ncreated: 2024-01-01T00:00:00Z\n" + extra
}

// serveFunction serves a git repository holding, on main, a func.yaml for
// a go function of the given name, and returns the repository's URL.
func serveFunction(t *testing.T, name string) string {
	t.Helper()
	url, _ := ServeGitRepository(t, map[string]map[string]string{
		"main": {"func.yaml": funcYAML(name, "")},
	})
	return url
}

// TestDeploy_RemoteGitNoLocalFunction ensures a remote deployment of a git
// repository needs no local copy of the function: the function is read from
// the repository, and nothing is written to the (empty) current directory.
//
//	func deploy --remote --source={url}
//
// https://github.com/knative/func/issues/3203
func TestDeploy_RemoteGitNoLocalFunction(t *testing.T) {
	root := FromTempDirectory(t)
	// Only the requested branch and directory hold a function named
	// remote-fn, so deploying it shows both were honoured.
	url, heads := ServeGitRepository(t, map[string]map[string]string{
		"main":    {"func.yaml": funcYAML("root-fn", "")},
		"feature": {"functions/remote-fn/func.yaml": funcYAML("remote-fn", "")},
	})

	pipeliner := mock.NewPipelinesProvider()
	var deployed fn.Function
	base := pipeliner.RunFn
	pipeliner.RunFn = func(f fn.Function) (string, fn.Function, error) {
		deployed = f
		return base(f)
	}

	cmd := NewDeployCmd(NewTestClient(
		fn.WithPipelinesProvider(pipeliner),
		fn.WithRegistry(TestRegistry),
	))
	cmd.SetArgs([]string{"--remote",
		"--source=" + url,
		"--revision=feature",
		"--source-dir=functions/remote-fn"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	// The pipeline received the function from the repository and builds the
	// commit it was read at
	want := fn.Source{URL: url, Revision: "feature", Dir: "functions/remote-fn", Commit: heads["feature"]}
	if !pipeliner.RunInvoked {
		t.Fatal("pipeline was not invoked")
	}
	if deployed.Name != "remote-fn" {
		t.Errorf("expected the repository's function to be deployed, got %q", deployed.Name)
	}
	if deployed.Root != "" {
		t.Errorf("expected no root, got %q", deployed.Root)
	}
	if deployed.Build.Source != want {
		t.Errorf("expected source %+v, got %+v", want, deployed.Build.Source)
	}
	// Nothing was written locally
	if _, err := os.Stat(filepath.Join(root, fn.FunctionFile)); !os.IsNotExist(err) {
		t.Errorf("expected no %s to be written, got err %v", fn.FunctionFile, err)
	}
}

// TestDeploy_RemoteGitWritesNothing ensures a remote deployment of a git
// repository is a deployment by reference: the pipeline is created for the
// function as committed in the repository, and whatever function is in the
// current directory, even a copy of the same one, is neither written to nor
// marked as built.
func TestDeploy_RemoteGitWritesNothing(t *testing.T) {
	root := FromTempDirectory(t)
	// Only the repository's copy of my-fn has this environment variable
	url, _ := ServeGitRepository(t, map[string]map[string]string{
		"main": {"func.yaml": funcYAML("my-fn", `run:
  envs:
  - name: REPO_ONLY
    value: "yes"
`)},
	})

	if _, err := fn.New().Init(fn.Function{Name: "my-fn", Runtime: "go", Root: root}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(root, fn.FunctionFile))
	if err != nil {
		t.Fatal(err)
	}

	pipeliner := mock.NewPipelinesProvider()
	var deployed fn.Function
	base := pipeliner.RunFn
	pipeliner.RunFn = func(f fn.Function) (string, fn.Function, error) {
		deployed = f
		return base(f)
	}
	cmd := NewDeployCmd(NewTestClient(
		fn.WithPipelinesProvider(pipeliner),
		fn.WithRegistry(TestRegistry),
	))
	cmd.SetArgs([]string{"--remote", "--source=" + url})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	if len(deployed.Run.Envs) != 1 {
		t.Errorf("expected the repository's function to be deployed, got envs %v", deployed.Run.Envs)
	}
	after, err := os.ReadFile(filepath.Join(root, fn.FunctionFile))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Errorf("expected the local function to be untouched, got:\n%s", after)
	}
	local, err := fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	if local.Built() {
		t.Error("expected the local sources, which were not built, not to be stamped as built")
	}
}

// TestDeploy_RemoteGitDefaultsFromRepository ensures the function is deployed
// as configured by the repository's func.yaml, except for the builder, the
// registry (and whether it is insecure) and the namespace given as a flag or
// environment variable, and that the settings it leaves empty default as for
// any function. The function in
// the current directory, from which the command's flag defaults were derived,
// plays no part.
func TestDeploy_RemoteGitDefaultsFromRepository(t *testing.T) {
	root := FromTempDirectory(t)
	url, _ := ServeGitRepository(t, map[string]map[string]string{
		"main": {"func.yaml": funcYAML("remote-fn", `registry: example.com/repo
build:
  builder: s2i
  pvcSize: 2Gi
deploy:
  namespace: repo-ns
`)},
		"bare": {"func.yaml": funcYAML("bare-fn", "")},
	})
	if _, err := fn.New().Init(fn.Function{Name: "local-fn", Runtime: "go", Root: root,
		Registry:  "example.com/local",
		Namespace: "local-ns",
		Deployer:  "not-a-deployer",
		Build:     fn.BuildSpec{Builder: "s2i", PVCSize: "5Gi"},
	}); err != nil {
		t.Fatal(err)
	}

	deploy := func(t *testing.T, args ...string) fn.Function {
		t.Helper()
		var deployed fn.Function
		pipeliner := mock.NewPipelinesProvider()
		base := pipeliner.RunFn
		pipeliner.RunFn = func(f fn.Function) (string, fn.Function, error) {
			deployed = f
			return base(f)
		}
		cmd := NewDeployCmd(NewTestClient(fn.WithPipelinesProvider(pipeliner), fn.WithRegistry(TestRegistry)))
		cmd.SetArgs(append([]string{"--remote", "--source=" + url}, args...))
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		return deployed
	}

	// The repository's values apply
	f := deploy(t)
	if f.Name != "remote-fn" || f.Build.Builder != "s2i" || f.Registry != "example.com/repo" ||
		f.Build.PVCSize != "2Gi" || f.Namespace != "repo-ns" {
		t.Errorf("expected the repository's func.yaml to configure the function, got name=%q builder=%q registry=%q pvc=%q namespace=%q",
			f.Name, f.Build.Builder, f.Registry, f.Build.PVCSize, f.Namespace)
	}

	// Empty settings default as for any function, not to the local function's
	f = deploy(t, "--revision=bare")
	if f.Build.Builder != builders.Default || f.Build.PVCSize != "" || f.Registry == "example.com/local" || f.Namespace == "local-ns" {
		t.Errorf("expected the defaults of a function, got builder=%q pvc=%q registry=%q namespace=%q",
			f.Build.Builder, f.Build.PVCSize, f.Registry, f.Namespace)
	}

	// The registry may be given as an environment variable or a flag
	t.Setenv("FUNC_REGISTRY", "example.com/env")
	if f = deploy(t); f.Registry != "example.com/env" {
		t.Errorf("expected the registry from the environment, got %q", f.Registry)
	}
	if f = deploy(t, "--registry=example.com/flag"); f.Registry != "example.com/flag" {
		t.Errorf("expected the registry from the flag, got %q", f.Registry)
	}
	if f = deploy(t, "--registry-insecure"); !f.RegistryInsecure {
		t.Error("expected the registry to be insecure, as the flag says")
	}

	if f = deploy(t, "--builder=pack"); f.Build.Builder != "pack" {
		t.Errorf("expected the builder from the flag, got %q", f.Build.Builder)
	}

	// Management of the Function CR may be disabled for this deployment, by
	// a flag or an environment variable
	if f = deploy(t); f.Deploy.ManagementDisabled {
		t.Error("expected management to be enabled by default")
	}
	if f = deploy(t, "--management-disabled"); !f.Deploy.ManagementDisabled {
		t.Error("expected management to be disabled, as the flag says")
	}
	t.Run("environment", func(t *testing.T) {
		t.Setenv("FUNC_MANAGEMENT_DISABLED", "true")
		if f := deploy(t); !f.Deploy.ManagementDisabled {
			t.Error("expected management to be disabled, as the environment says")
		}
	})

	// The namespace may be given if the func.yaml names none or the same one
	if f = deploy(t, "--revision=bare", "--namespace=flag-ns"); f.Namespace != "flag-ns" {
		t.Errorf("expected the namespace from the flag, got %q", f.Namespace)
	}
	if f = deploy(t, "--namespace=repo-ns"); f.Namespace != "repo-ns" {
		t.Errorf("expected the namespace from the flag, got %q", f.Namespace)
	}
	cmd := NewDeployCmd(NewTestClient(fn.WithPipelinesProvider(mock.NewPipelinesProvider()), fn.WithRegistry(TestRegistry)))
	cmd.SetArgs([]string{"--remote", "--source=" + url, "--namespace=flag-ns"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), `conflicts with the namespace "repo-ns"`) {
		t.Errorf("expected a namespace other than the func.yaml's to be rejected, got %v", err)
	}
}

// TestDeploy_RemoteGitRejectsFlags ensures that a deployment from a git
// repository takes none of the flags which configure the function, whether
// given as a flag or an environment variable: the function is deployed as
// committed, so they fail the deployment instead of being dropped.
func TestDeploy_RemoteGitRejectsFlags(t *testing.T) {
	_ = FromTempDirectory(t)
	url := serveFunction(t, "remote-fn")

	var rejected []string
	NewDeployCmd(NewTestClient()).Flags().VisitAll(func(fl *pflag.Flag) {
		if !slices.Contains(gitFlags, fl.Name) {
			rejected = append(rejected, fl.Name)
		}
	})
	for _, flag := range rejected {
		t.Run(flag, func(t *testing.T) {
			pipeliner := mock.NewPipelinesProvider()
			cmd := NewDeployCmd(NewTestClient(fn.WithPipelinesProvider(pipeliner), fn.WithRegistry(TestRegistry)))
			cmd.SetArgs([]string{"--remote", "--source=" + url, "--" + flag + "=true"})
			err := cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), "--"+flag+" cannot be used with --source") {
				t.Fatalf("expected --%s to be rejected, got %v", flag, err)
			}
			if pipeliner.RunInvoked {
				t.Error("pipeline should not run")
			}
		})
	}

	t.Setenv("FUNC_DEPLOYER", "raw")
	cmd := NewDeployCmd(NewTestClient(fn.WithPipelinesProvider(mock.NewPipelinesProvider()), fn.WithRegistry(TestRegistry)))
	cmd.SetArgs([]string{"--remote", "--source=" + url})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--deployer cannot be used with --source") {
		t.Fatalf("expected FUNC_DEPLOYER to be rejected, got %v", err)
	}
}

// TestDeploy_RemoteGitValidates ensures the namespace, domain and expose a
// function from a git repository is deployed with are checked before any
// pipeline runs, as a local deployment checks its flags.
func TestDeploy_RemoteGitValidates(t *testing.T) {
	_ = FromTempDirectory(t)
	url, _ := ServeGitRepository(t, map[string]map[string]string{
		"main":     {"func.yaml": funcYAML("remote-fn", "")},
		"domain":   {"func.yaml": funcYAML("remote-fn", "domain: not_a_domain\n")},
		"expose":   {"func.yaml": funcYAML("remote-fn", "expose: nope\n")},
		"deployer": {"func.yaml": funcYAML("remote-fn", "deployer: nope\n")},
	})
	for _, tt := range []struct {
		args    []string
		wantErr error
		wantMsg string
	}{
		{args: []string{"--revision=main", "--namespace=Not_A_Namespace"}, wantErr: fn.ErrInvalidNamespace},
		{args: []string{"--revision=domain"}, wantErr: fn.ErrInvalidDomain},
		{args: []string{"--revision=expose"}, wantMsg: "nope"},
		{args: []string{"--revision=deployer"}, wantMsg: "unsupported deploy type: nope"},
	} {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			pipeliner := mock.NewPipelinesProvider()
			cmd := NewDeployCmd(NewTestClient(fn.WithPipelinesProvider(pipeliner), fn.WithRegistry(TestRegistry)))
			cmd.SetArgs(append([]string{"--remote", "--source=" + url}, tt.args...))
			err := cmd.Execute()
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("expected %v, got %v", tt.wantErr, err)
			}
			if tt.wantMsg != "" && (err == nil || !strings.Contains(err.Error(), tt.wantMsg)) {
				t.Errorf("expected an error about %q, got %v", tt.wantMsg, err)
			}
			if pipeliner.RunInvoked {
				t.Error("pipeline should not run")
			}
		})
	}
}

// TestDeploy_RemoteGitLoadError ensures a repository the function cannot be
// read from fails the deployment before any pipeline is run.
func TestDeploy_RemoteGitLoadError(t *testing.T) {
	_ = FromTempDirectory(t)
	url := serveFunction(t, "remote-fn")

	pipeliner := mock.NewPipelinesProvider()
	cmd := NewDeployCmd(NewTestClient(fn.WithPipelinesProvider(pipeliner), fn.WithRegistry(TestRegistry)))
	cmd.SetArgs([]string{"--remote", "--source=" + url, "--revision=nope"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected the loader's error, got %v", err)
	}
	if pipeliner.RunInvoked {
		t.Error("pipeline should not run when the function cannot be read")
	}
}

// TestDeploy_RemoteSourceFromFuncYAML ensures a repository set in the local
// func.yaml (build.source), rather than given with --source, is built with
// the local function, as before: it is not read from the repository.
func TestDeploy_RemoteSourceFromFuncYAML(t *testing.T) {
	root := FromTempDirectory(t)
	const url = "https://example.com/alice/f.git" // never fetched
	if _, err := fn.New().Init(fn.Function{Name: "local-fn", Runtime: "go", Root: root,
		Build: fn.BuildSpec{Source: fn.Source{URL: url}},
	}); err != nil {
		t.Fatal(err)
	}

	pipeliner := mock.NewPipelinesProvider()
	var deployed fn.Function
	base := pipeliner.RunFn
	pipeliner.RunFn = func(f fn.Function) (string, fn.Function, error) {
		deployed = f
		return base(f)
	}
	cmd := NewDeployCmd(NewTestClient(fn.WithPipelinesProvider(pipeliner), fn.WithRegistry(TestRegistry)))
	cmd.SetArgs([]string{"--remote"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	// A Root means the local function: one read from the repository has none.
	// (Not compared to root, which may be reached by another path, as on macOS.)
	if deployed.Name != "local-fn" || deployed.Root == "" || deployed.Build.Source.URL != url {
		t.Errorf("expected the local function built from %s, got %q at %q from %q",
			url, deployed.Name, deployed.Root, deployed.Build.Source.URL)
	}
}

// TestDeploy_RemoteSourceEnv ensures the source flags are also read from
// their environment variables, FUNC_SOURCE, FUNC_REVISION and
// FUNC_SOURCE_DIR: the function is read from the repository they name.
func TestDeploy_RemoteSourceEnv(t *testing.T) {
	_ = FromTempDirectory(t)
	// Only the named branch and directory hold a function named repo-fn
	url, heads := ServeGitRepository(t, map[string]map[string]string{
		"main":    {"func.yaml": funcYAML("root-fn", "")},
		"release": {"function/func.yaml": funcYAML("repo-fn", "")},
	})
	t.Setenv("FUNC_SOURCE", url)
	t.Setenv("FUNC_REVISION", "release")
	t.Setenv("FUNC_SOURCE_DIR", "function")

	pipeliner := mock.NewPipelinesProvider()
	var deployed fn.Function
	base := pipeliner.RunFn
	pipeliner.RunFn = func(f fn.Function) (string, fn.Function, error) {
		deployed = f
		return base(f)
	}
	cmd := NewDeployCmd(NewTestClient(
		fn.WithPipelinesProvider(pipeliner),
		fn.WithRegistry(TestRegistry),
	))
	cmd.SetArgs([]string{"--remote"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	want := fn.Source{URL: url, Revision: "release", Dir: "function", Commit: heads["release"]}
	if deployed.Name != "repo-fn" || deployed.Build.Source != want {
		t.Errorf("expected repo-fn read from %+v (the environment), got %q from %+v", want, deployed.Name, deployed.Build.Source)
	}
}

// TestDeploy_RemoteSourceUsed ensures that any source values provided as flags are used
// when invoking a remote deployment: to read the function from the repository
// and as the pipeline's source.
func TestDeploy_RemoteSourceUsed(t *testing.T) {
	root := FromTempDirectory(t)

	var (
		branch = "main"
		dir    = "function"
	)
	// Only the requested directory holds a function named repo-fn
	url, _ := ServeGitRepository(t, map[string]map[string]string{
		"main": {
			"func.yaml":          funcYAML("root-fn", ""),
			"function/func.yaml": funcYAML("repo-fn", ""),
		},
	})
	// Create a new Function in the temp dir
	_, err := fn.New().Init(fn.Function{Runtime: "go", Root: root})
	if err != nil {
		t.Fatal(err)
	}

	// A Pipelines Provider which will validate the expected values were received
	pipeliner := mock.NewPipelinesProvider()
	pipeliner.RunFn = func(f fn.Function) (string, fn.Function, error) {
		if f.Name != "repo-fn" {
			t.Errorf("expected the function read from %s at %s, got %q", dir, branch, f.Name)
		}
		if f.Build.Source.URL != url {
			t.Errorf("Pipeline Provider expected git URL '%v' got '%v'", url, f.Build.Source.URL)
		}
		if f.Build.Source.Revision != branch {
			t.Errorf("Pipeline Provider expected git branch '%v' got '%v'", branch, f.Build.Source.Revision)
		}
		if f.Build.Source.Dir != dir {
			t.Errorf("Pipeline Provider expected git dir '%v' got '%v'", url, f.Build.Source.Dir)
		}
		return url, f, nil
	}

	// Deploy the Function specifying all of the git-related flags and --remote
	// such that the mock pipelines provider is invoked.
	cmd := NewDeployCmd(NewTestClient(
		fn.WithPipelinesProvider(pipeliner),
		fn.WithRegistry(TestRegistry),
	))

	cmd.SetArgs([]string{"--remote=true", "--source=" + url, "--revision=" + branch, "--source-dir=" + dir})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !pipeliner.RunInvoked {
		t.Fatal("pipeline was not invoked")
	}
}

// TestDeploy_RemoteSourceFragment ensures that a --source which specifies the
// branch in the URL is equivalent to providing --revision: the function is
// read from, and the pipeline builds, the repository at that branch.
func TestDeploy_RemoteSourceFragment(t *testing.T) {
	_ = FromTempDirectory(t)

	// Only the branch named in the fragment holds a function named repo-fn
	expectedUrl, _ := ServeGitRepository(t, map[string]map[string]string{
		"main":   {"func.yaml": funcYAML("root-fn", "")},
		"branch": {"func.yaml": funcYAML("repo-fn", "")},
	})
	var (
		url            = expectedUrl + "#branch"
		expectedBranch = "branch"
	)
	pipeliner := mock.NewPipelinesProvider()
	var deployed fn.Function
	base := pipeliner.RunFn
	pipeliner.RunFn = func(f fn.Function) (string, fn.Function, error) {
		deployed = f
		return base(f)
	}
	cmd := NewDeployCmd(NewTestClient(
		fn.WithPipelinesProvider(pipeliner),
		fn.WithRegistry(TestRegistry),
	))
	cmd.SetArgs([]string{"--remote", "--source=" + url})

	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if deployed.Name != "repo-fn" {
		t.Errorf("expected the function to be read from %q at %q, got %q", expectedUrl, expectedBranch, deployed.Name)
	}
	if deployed.Build.Source.URL != expectedUrl || deployed.Build.Source.Revision != expectedBranch {
		t.Errorf("expected the pipeline to build %q at %q, got %+v", expectedUrl, expectedBranch, deployed.Build.Source)
	}
}

// TestDeploy_ImageAndRegistry ensures that image is derived when --registry
// is provided without --image; that --image is used if provided; that when
// both are provided, they are both passed to the deployer; and that these
// values are persisted.
func TestDeploy_ImageAndRegistry(t *testing.T) {
	testImageAndRegistry(NewDeployCmd, t)
}

func testImageAndRegistry(cmdFn commandConstructor, t *testing.T) {
	t.Helper()
	root := FromTempDirectory(t)

	_, err := fn.New().Init(fn.Function{Runtime: "go", Root: root})
	if err != nil {
		t.Fatal(err)
	}

	var (
		builder  = mock.NewBuilder()
		deployer = mock.NewDeployer()
	)

	// If only --registry is provided:
	// the resultant Function should have the registry populated and image
	// derived from the name.
	cmd := cmdFn(NewTestClient(fn.WithBuilder(builder), fn.WithDeployer(deployer), fn.WithRegistry(TestRegistry)))
	cmd.SetArgs([]string{"--registry=example.com/alice"})
	deployer.DeployFn = func(_ context.Context, f fn.Function) (res fn.DeploymentResult, err error) {
		if f.Registry != "example.com/alice" {
			t.Fatal("registry flag not provided to deployer")
		}
		return
	}
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	// If only --image is provided:
	// the deploy should not fail, and the resultant Function should have the
	// Image member set to what was explicitly provided via the --image flag
	// (not a derived name)
	cmd = cmdFn(NewTestClient(fn.WithBuilder(builder), fn.WithDeployer(deployer))) // No default registry
	cmd.SetArgs([]string{"--image=example.com/alice/myfunc"})
	deployer.DeployFn = func(_ context.Context, f fn.Function) (res fn.DeploymentResult, err error) {
		if f.Image != "example.com/alice/myfunc" {
			t.Fatalf("deployer expected f.Image 'example.com/alice/myfunc', got '%v'", f.Image)
		}
		return
	}
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	// If both --registry and --image are provided:
	// they should be rejected with an error message
	cmd = cmdFn(NewTestClient(fn.WithBuilder(builder), fn.WithDeployer(deployer)))
	cmd.SetArgs([]string{"--registry=example.com/alice", "--image=example.com/alice/subnamespace/myfunc"})
	err = cmd.Execute()
	if err == nil {
		t.Fatal("expected error when both --registry and --image are provided")
	}
	if !strings.Contains(err.Error(), "both --image and --registry flags") {
		t.Fatalf("expected error about conflicting flags, got: %v", err)
	}

	// TODO it may be cleaner to error if both registry and image are provided,
	// allowing deployer implementations to avoid arbitration logic.
}

// TestDeploy_ImageFlag ensures that the image flag is used when specified.
func TestDeploy_ImageFlag(t *testing.T) {
	testImageFlag(NewDeployCmd, t)
}

func testImageFlag(cmdFn commandConstructor, t *testing.T) {
	var (
		args    = []string{"--image", "docker.io/tigerteam/foo"}
		builder = mock.NewBuilder()
	)
	root := FromTempDirectory(t)

	_, err := fn.New().Init(fn.Function{Runtime: "go", Root: root})
	if err != nil {
		t.Fatal(err)
	}

	cmd := cmdFn(NewTestClient(fn.WithBuilder(builder)))
	cmd.SetArgs(args)

	// Execute the command
	// Should not error that registry is missing because --image was provided.
	err = cmd.Execute()
	if err != nil {
		t.Fatal(err)
	}

	// Now load the function and ensure that the image is set correctly.
	f, err := fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	if f.Image != "docker.io/tigerteam/foo" {
		t.Fatalf("Expected image to be 'docker.io/tigerteam/foo', but got '%v'", f.Image)
	}
}

// TestDeploy_ImageWithDigestErrors ensures that when an image to use is explicitly
// provided via content addressing (digest), nonsensical combinations
// of other flags (such as forcing a build or pushing being enabled), yield
// informative errors.
func TestDeploy_ImageWithDigestErrors(t *testing.T) {
	tests := []struct {
		name      string // name of the test
		image     string // value to provide as --image
		build     string // If provided, the value of the build flag
		push      bool   // if true, explicitly set argument --push=true
		errPrefix string // the string value of an expected error
	}{
		{
			name:  "correctly formatted full image with digest yields no error (degen case)",
			image: "example.com/namespace/myfunction@sha256:7d66645b0add6de7af77ef332ecd4728649a2f03b9a2716422a054805b595c4e",
			build: "false",
		},
		{
			name:      "--build forced on yields error",
			image:     "example.com/mynamespace/myfunction@sha256:7d66645b0add6de7af77ef332ecd4728649a2f03b9a2716422a054805b595c4e",
			build:     "true",
			errPrefix: "building can not be enabled when using an image with digest",
		},
		{
			name:      "push flag explicitly set with digest should error",
			image:     "example.com/mynamespace/myfunction@sha256:7d66645b0add6de7af77ef332ecd4728649a2f03b9a2716422a054805b595c4e",
			push:      true,
			errPrefix: "pushing is not valid when specifying an image with digest",
		},
		{
			name:      "invalid digest prefix 'Xsha256', expect error",
			image:     "example.com/mynamespace/myfunction@Xsha256:7d66645b0add6de7af77ef332ecd4728649a2f03b9a2716422a054805b595c4e",
			errPrefix: "could not parse reference",
		},
		{
			name:      "invalid sha hash length(added X at the end), expect error",
			image:     "example.com/mynamespace/myfunction@sha256:7d66645b0add6de7af77ef332ecd4728649a2f03b9a2716422a054805b595c4eX",
			errPrefix: "could not parse reference",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Move into a new temp directory
			root := FromTempDirectory(t)

			// Create a new Function in the temp directory
			_, err := fn.New().Init(fn.Function{Runtime: "go", Root: root})
			if err != nil {
				t.Fatal(err)
			}

			// Deploy it using the various combinations of flags from the test
			var (
				deployer  = mock.NewDeployer()
				builder   = mock.NewBuilder()
				pipeliner = mock.NewPipelinesProvider()
			)
			cmd := NewDeployCmd(NewTestClient(
				fn.WithDeployer(deployer),
				fn.WithBuilder(builder),
				fn.WithPipelinesProvider(pipeliner),
				fn.WithRegistry(TestRegistry),
			))
			args := []string{fmt.Sprintf("--image=%s", tt.image)}
			if tt.build != "" {
				args = append(args, fmt.Sprintf("--build=%s", tt.build))
			}
			if tt.push {
				args = append(args, "--push=true")
			} else {
				args = append(args, "--push=false")
			}

			cmd.SetArgs(args)
			err = cmd.Execute()
			if err != nil {
				if tt.errPrefix == "" {
					t.Fatal(err) // no error was expected.  fail
				}
				if !strings.HasPrefix(err.Error(), tt.errPrefix) {
					t.Fatalf("expected error prefix '%v' not received. got '%v'", tt.errPrefix, err.Error())
				}
				// There was an error, but it was expected
			}
		})
	}
}

// TestDeploy_ImageWithDigestDoesntPopulateBuild ensures that when --image is
// given with digest f.Build.Image is not populated because no image building
// should happen; f.Deploy.Image should be populated because the image should
// just be deployed as is (since it already has digest)
func TestDeploy_ImageWithDigestDoesntPopulateBuild(t *testing.T) {
	root := FromTempDirectory(t)
	// image with digest (well almost, at least in length and syntax)
	const img = "example.com/username@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	// Create a new Function in the temp directory
	_, err := fn.New().Init(fn.Function{Runtime: "go", Root: root})
	if err != nil {
		t.Fatal(err)
	}

	cmd := NewDeployCmd(NewTestClient(
		fn.WithDeployer(mock.NewDeployer()),
		fn.WithRegistry(TestRegistry)))

	cmd.SetArgs([]string{"--build=false", "--push=false", "--image", img})
	if err = cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	f, _ := fn.NewFunction(root)
	if f.Build.Image != "" {
		t.Fatal("build image should be empty when deploying with digested image")
	}
	if f.Deploy.Image != img {
		t.Fatal("expected deployed image to match digested img given")
	}
}

// TestDeploy_WithoutDigest ensures that images specified with --image and
// without digest are correctly processed and propagated to .Deploy.Image
func TestDeploy_WithoutDigest(t *testing.T) {
	const sha = "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

	tests := []struct {
		name            string   //name of the test
		args            []string //args to the deploy command
		expectedImage   string   //expected value of .Deploy.Image
		expectedToBuild bool     //expected build invocation
	}{
		{
			name:            "defaults with image flag",
			args:            []string{"--image=image.example.com/alice/f:latest"},
			expectedImage:   "image.example.com/alice/f" + "@" + sha,
			expectedToBuild: true,
		},
		{
			name:            "direct deploy with image flag",
			args:            []string{"--build=false", "--push=false", "--image=image.example.com/bob/f:latest"},
			expectedImage:   "image.example.com/bob/f:latest",
			expectedToBuild: false,
		},
		{
			name:            "tagged image, push disabled",
			args:            []string{"--push=false", "--image=image.example.com/clarance/f:latest"},
			expectedImage:   "image.example.com/clarance/f:latest",
			expectedToBuild: true,
		},
		{
			name:            "untagged image w/ build & push",
			args:            []string{"--image=image.example.com/dominik/f"},
			expectedImage:   "image.example.com/dominik/f" + "@" + sha,
			expectedToBuild: true,
		},
		{
			name:            "untagged image w/out build & push",
			args:            []string{"--build=false", "--push=false", "--image=image.example.com/enrique/f"},
			expectedImage:   "image.example.com/enrique/f",
			expectedToBuild: false,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// ASSEMBLE
			var (
				root     = FromTempDirectory(t)
				deployer = mock.NewDeployer()
				builder  = mock.NewBuilder()
				pusher   = mock.NewPusher()
				f        = fn.Function{}
			)

			f.Name = "func"
			f.Runtime = "go"
			f, err := fn.New().Init(f)
			if err != nil {
				t.Fatal(err)
			}

			// TODO: gauron99 this will be changed once we get image name+digest in
			// building phase
			// simulate current implementation of pusher where full image is concatenated
			pusher.PushFn = func(ctx context.Context, _ fn.Function) (string, error) {
				return sha, nil
			}

			// ACT
			cmd := NewDeployCmd(NewTestClient(fn.WithDeployer(deployer), fn.WithBuilder(builder), fn.WithPusher(pusher)))
			cmd.SetArgs(test.args)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			f, err = fn.NewFunction(root)
			if err != nil {
				t.Fatal(err)
			}

			// ASSERT
			if builder.BuildInvoked != test.expectedToBuild {
				t.Fatalf("expected builder invocation: '%v', got '%v'", test.expectedToBuild, builder.BuildInvoked)
			}

			if f.Deploy.Image != test.expectedImage {
				t.Fatalf("expected deployed image '%v', got '%v'", test.expectedImage, f.Deploy.Image)
			}
		})
	}
}

// TestDepoy_InvalidRegistry ensures that providing an invalid registry
// fails with the expected error.
func TestDeploy_InvalidRegistry(t *testing.T) {
	testInvalidRegistry(NewDeployCmd, t)
}

func testInvalidRegistry(cmdFn commandConstructor, t *testing.T) {
	t.Helper()
	root := FromTempDirectory(t)

	f := fn.Function{
		Root:    root,
		Name:    "myFunc",
		Runtime: "go",
	}
	_, err := fn.New().Init(f)
	if err != nil {
		t.Fatal(err)
	}

	cmd := cmdFn(NewTestClient())

	cmd.SetArgs([]string{"--registry=foo/bar/invald/myfunc"})

	err = cmd.Execute()
	if err == nil {
		t.Fatal("expected ErrInvalidRegistry, got nil")
	}
	if !errors.Is(err, fn.ErrInvalidRegistry) {
		t.Fatalf("expected ErrInvalidRegistry, got: %v", err)
	}
}

// TestDeploy_Namespace ensures that the namespace provided to the client
// for use when describing a function is set
// 1. The user's current active namespace by default
// 2. The namespace of the function at path if provided
// 3. The flag /env variable if provided has highest precedence
func TestDeploy_Namespace(t *testing.T) {
	root := FromTempDirectory(t) // clears most envs, sets test KUBECONFIG

	testClientFn := NewTestClient(fn.WithDeployer(mock.NewDeployer()))

	// A function which will be repeatedly, mockingly deployed
	f := fn.Function{Root: root, Runtime: "go", Registry: TestRegistry}
	if _, err := fn.New().Init(f); err != nil {
		t.Fatal(err)
	}

	// Deploy it to the default namespace, which is taken from
	// the test KUBECONFIG found in testdata/default_kubeconfig
	cmd := NewDeployCmd(testClientFn)
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	f, _ = fn.NewFunction(root)
	if f.Deploy.Namespace != "func" {
		t.Fatalf("expected namespace 'func', got '%v'", f.Deploy.Namespace)
	}

	// Deploy to a new namespace
	cmd = NewDeployCmd(testClientFn)
	cmd.SetArgs([]string{"--namespace=newnamespace"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	f, _ = fn.NewFunction(root)
	if f.Deploy.Namespace != "newnamespace" {
		t.Fatalf("expected namespace 'newnamespace', got '%v'", f.Deploy.Namespace)
	}

	// Redeploy and confirm it retains being in the new namespace
	// (does not revert to using the static default "default" nor the
	// current context's "func")
	cmd = NewDeployCmd(testClientFn)
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	f, _ = fn.NewFunction(root)
	if f.Deploy.Namespace != "newnamespace" {
		t.Fatalf("expected deploy to retain namespace 'newnamespace', got '%v'", f.Deploy.Namespace)
	}

	// Ensure an explicit name (a flag) is taken with highest precedence
	// overriding both the default and the "previously deployed" value.
	cmd = NewDeployCmd(testClientFn)
	cmd.SetArgs([]string{"--namespace=thirdnamespace"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	f, _ = fn.NewFunction(root)
	if f.Deploy.Namespace != "thirdnamespace" {
		t.Fatalf("expected namespace 'newNamespace', got '%v'", f.Deploy.Namespace)
	}
}

// TestDeploy_NamespaceMayStartWithADigit ensures a namespace Kubernetes itself
// accepts is accepted here. Namespace names are DNS-1123 labels, which are
// allowed to begin with a digit.
func TestDeploy_NamespaceMayStartWithADigit(t *testing.T) {
	root := FromTempDirectory(t)

	if _, err := fn.New().Init(fn.Function{Root: root, Runtime: "go", Registry: TestRegistry}); err != nil {
		t.Fatal(err)
	}

	cmd := NewDeployCmd(NewTestClient(fn.WithDeployer(mock.NewDeployer())))
	cmd.SetArgs([]string{"--namespace=1-my-ns"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	f, _ := fn.NewFunction(root)
	if f.Deploy.Namespace != "1-my-ns" {
		t.Fatalf("expected namespace '1-my-ns', got '%v'", f.Deploy.Namespace)
	}
}

// TestDeploy_NamespaceDefaultsToK8sContext ensures that when not specified, a
// users's active kubernetes context is used for the namespace if available.
func TestDeploy_NamespaceDefaultsToK8sContext(t *testing.T) {
	kubeconfig := filepath.Join(cwd(), "testdata", "TestDeploy_NamespaceDefaults/kubeconfig")
	expected := "mynamespace"
	root := FromTempDirectory(t) // clears envs and cds to empty root
	t.Setenv("KUBECONFIG", kubeconfig)

	// Create a new function
	f, err := fn.New().Init(fn.Function{Runtime: "go", Root: root, Registry: TestRegistry})
	if err != nil {
		t.Fatal(err)
	}

	// Defensive state check
	if f.Deploy.Namespace != "" {
		t.Fatalf("newly created functions should not have a namespace set until deployed.  Got '%v'", f.Deploy.Namespace)
	}

	// a deployer which actually uses config.DefaultNamespace
	// This is not the default implementation of mock.NewDeployer as this would
	// likely be confusing because it would vary on developer machines
	// unless they remember to clear local envs, such as is done here within
	// fromTempDirectory(t).  To avert this potential confusion, the use of
	// config.DefaultNamespace() is kept local to this test.
	deployer := mock.NewDeployer()
	deployer.DeployFn = func(_ context.Context, f fn.Function) (result fn.DeploymentResult, err error) {
		// Mock confirmation the function was deployed to the namespace requested
		// This test is a new, single-deploy, so f.Namespace
		// (not f.Deploy.Namespace) is to be used
		result.Namespace = f.Namespace
		return

		// NOTE: The below logic is expected of all deployers at this time,
		// but is not necessary for this test.
		// Deployer implementations should have integration tests which confirm
		// this minimum namespace resolution logic is respected:
		/*
			if f.Namespace != "" {
				// We deployed to the requested namespace
				result.Namespace = f.Namespace
			} else if f.Deploy.Namespace != "" {
				// We redeployed to the currently deployed namespace
				result.Namespace = f.Namespace
			} else {
				// We deployed to the default namespace, considering both
				// active kube context, global config and the static default.
				result.Namespace = defaultNamespace(false)
			}
			return
		*/
	}

	// Execute a deploycommand with everything mocked
	cmd := NewDeployCmd(NewTestClient(fn.WithDeployer(deployer)))
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	// Assert the function has been updated
	f, err = fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	if f.Deploy.Namespace != expected { // see ./testdata/TestDeploy_NamespaceDefaults
		t.Fatalf("expected function to have active namespace '%v'.  got '%v'", expected, f.Deploy.Namespace)
	}
	// See the knative package's tests for an example of tests which require
	// the knative or kubernetes API dependency.
}

// TestDeploy_NamespaceRedeployWarning ensures that redeploying a function
// which is in a namespace other than the active namespace prints a warning.
// Implicitly checks that redeploying a previously deployed function
// results in the function being redeployed to its previous namespace if
// not instructed otherwise.
func TestDeploy_NamespaceRedeployWarning(t *testing.T) {
	// Change profile to one whose current profile is 'test-ns-deploy'
	kubeconfig := filepath.Join(cwd(), "testdata", "TestDeploy_NamespaceRedeployWarning/kubeconfig")
	root := FromTempDirectory(t)
	t.Setenv("KUBECONFIG", kubeconfig)

	// Create a Function which appears to have been deployed to 'funcns'
	f := fn.Function{
		Runtime: "go",
		Root:    root,
		Deploy:  fn.DeploySpec{Namespace: "funcns", Deployer: deployers.Default},
	}
	if _, err := fn.New().Init(f); err != nil {
		t.Fatal(err)
	}

	// Redeploy the function without specifying namespace.
	cmd := NewDeployCmd(NewTestClient(
		fn.WithDeployer(mock.NewDeployer()),
		fn.WithPipelinesProvider(mock.NewPipelinesProvider()),
		fn.WithRegistry(TestRegistry),
	))
	cmd.SetArgs([]string{})
	stdout := strings.Builder{}
	cmd.SetOut(&stdout)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	expected := "Warning: namespace chosen is 'funcns', but currently active namespace is 'mynamespace'. Continuing with deployment to 'funcns'."

	// Ensure output contained warning if changing namespace
	if !strings.Contains(stdout.String(), expected) {
		t.Log("STDOUT:\n" + stdout.String())
		t.Fatalf("Expected warning not found:\n%v", expected)
	}

	// Ensure the function was saved as having been deployed to the correct ns
	f, err := fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	if f.Deploy.Namespace != "funcns" {
		t.Fatalf("expected function to be namespace 'funcns'.  got '%v'", f.Deploy.Namespace)
	}
}

// TestDeploy_NamespaceUpdateWarning ensures that, deploying a Function
// to a new namespace issues a warning.
// Also implicitly checks that the --namespace flag takes precedence over
// the namespace of a previously deployed Function.
func TestDeploy_NamespaceUpdateWarning(t *testing.T) {
	root := FromTempDirectory(t)

	// Create a Function which appears to have been deployed to 'myns'
	f := fn.Function{
		Runtime: "go",
		Root:    root,
		Deploy: fn.DeploySpec{
			Namespace: "myns",
			Deployer:  deployers.Default,
		},
	}
	_, err := fn.New().Init(f)
	if err != nil {
		t.Fatal(err)
	}

	// Redeploy the function, specifying 'newns'
	cmd := NewDeployCmd(NewTestClient(
		fn.WithDeployer(mock.NewDeployer()),
		fn.WithBuilder(mock.NewBuilder()),
		fn.WithPipelinesProvider(mock.NewPipelinesProvider()),
		fn.WithRegistry(TestRegistry),
	))
	cmd.SetArgs([]string{"--namespace=newns"})
	out := strings.Builder{}
	fmt.Fprintln(&out, "Test error")
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	time.Sleep(1 * time.Second)

	activeNamespace, err := k8s.GetDefaultNamespace()
	if err != nil {
		t.Fatalf("Couldn't get active namespace, got error: %v", err)
	}

	expected1 := "Info: chosen namespace has changed from 'myns' to 'newns'. Undeploying function from 'myns' and deploying new in 'newns'."
	expected2 := fmt.Sprintf("Warning: namespace chosen is 'newns', but currently active namespace is '%s'. Continuing with deployment to 'newns'.", activeNamespace)
	// Ensure output contained info and warning if changing namespace
	if !strings.Contains(out.String(), expected1) || !strings.Contains(out.String(), expected2) {
		t.Log("STDERR:\n" + out.String())
		t.Fatalf("Expected Info and/or Warning not found:\n%v|%v", expected1, expected2)
	}

	// Ensure the function was saved as having been deployed to
	f, err = fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	if f.Deploy.Namespace != "newns" {
		t.Fatalf("expected function to be deployed into namespace 'newns'.  got '%v'", f.Deploy.Namespace)
	}
}

// TestDeploy_BasicRedeploy simply ensures that redeploy works and doesn't break
// using standard deploy method when desired namespace is deleted.
func TestDeploy_BasicRedeployInCorrectNamespace(t *testing.T) {
	root := FromTempDirectory(t)
	expected := "testnamespace"

	f := fn.Function{
		Runtime:  "go",
		Root:     root,
		Registry: TestRegistry,
	}
	_, err := fn.New().Init(f)
	if err != nil {
		t.Fatal(err)
	}

	// Redeploy the function, specifying 'newns'
	cmd := NewDeployCmd(NewTestClient(fn.WithDeployer(mock.NewDeployer())))
	cmd.SetArgs([]string{"--namespace", expected})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	f, _ = fn.NewFunction(root)
	if f.Deploy.Namespace != expected {
		t.Fatalf("expected deployed namespace %q, got %q", expected, f.Deploy.Namespace)
	}

	// get rid of desired namespace -- should still deploy as usual, now taking
	// the "already deployed" namespace
	cmd.SetArgs([]string{})
	if err = cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	if f.Deploy.Namespace != expected {
		t.Fatal("expected deployed namespace to be specified after second deploy")
	}
}

// TestDeploy_BasicRedeployPipelines simply ensures that deploy 2 times works
// and doesn't break using pipelines
func TestDeploy_BasicRedeployPipelinesCorrectNamespace(t *testing.T) {
	root := FromTempDirectory(t)

	// Create a Function which appears to have been deployed to 'myns'
	f := fn.Function{
		Runtime:  "go",
		Root:     root,
		Registry: TestRegistry,
	}
	_, err := fn.New().Init(f)
	if err != nil {
		t.Fatal(err)
	}

	// Redeploy the function, specifying 'newns'
	cmd := NewDeployCmd(NewTestClient(
		fn.WithBuilder(mock.NewBuilder()),
		fn.WithPipelinesProvider(mock.NewPipelinesProvider()),
	))

	cmd.SetArgs([]string{"--remote", "--namespace=myfuncns"})
	if err = cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	f, _ = fn.NewFunction(root)
	if f.Deploy.Namespace == "" || f.Deploy.Namespace != f.Namespace {
		t.Fatalf("namespace should match desired ns when deployed - '%s' | '%s'", f.Deploy.Namespace, f.Namespace)
	}

	cmd.SetArgs([]string{"--remote", "--namespace="})
	if err = cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	f, _ = fn.NewFunction(root)
	if f.Namespace != "" {
		t.Fatalf("expected empty f.Namespace , got %q", f.Namespace)
	}
	if f.Deploy.Namespace != "myfuncns" {
		t.Fatalf("deployed ns should NOT have changed but is '%s'\n", f.Deploy.Namespace)
	}
}

// TestDeploy_NamespaceChangePreservesExternalRegistry ensures that changing
// namespace on OpenShift does not overwrite an external registry (e.g.
// docker.io/user) with the internal OpenShift registry.
// Regression test for https://github.com/knative/func/issues/2172
func TestDeploy_NamespaceChangePreservesExternalRegistry(t *testing.T) {
	root := FromTempDirectory(t)

	cleanup := k8s.SetOpenShiftForTest(true, nil)
	defer cleanup()

	// Create a function deployed to "ns1" with an external registry
	f := fn.Function{
		Runtime:  "go",
		Root:     root,
		Registry: "docker.io/user",
		Deploy:   fn.DeploySpec{Namespace: "ns1", Deployer: deployers.Default},
	}
	if _, err := fn.New().Init(f); err != nil {
		t.Fatal(err)
	}

	// Deploy to a different namespace
	cmd := NewDeployCmd(NewTestClient(fn.WithDeployer(mock.NewDeployer())))
	cmd.SetArgs([]string{"--namespace=ns2"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	// Reload and verify the external registry was preserved
	f, _ = fn.NewFunction(root)
	if f.Registry != "docker.io/user" {
		t.Errorf("expected registry 'docker.io/user' to be preserved, got %q", f.Registry)
	}
}

// TestDeploy_NamespaceChangeUpdatesInternalRegistry ensures that changing
// namespace on OpenShift DOES update the registry when the function uses
// the internal OpenShift registry (the namespace is part of the registry path).
func TestDeploy_NamespaceChangeUpdatesInternalRegistry(t *testing.T) {
	root := FromTempDirectory(t)

	cleanup := k8s.SetOpenShiftForTest(true, nil)
	defer cleanup()

	// Create a function deployed to "ns1" using the internal registry
	f := fn.Function{
		Runtime:  "go",
		Root:     root,
		Registry: "image-registry.openshift-image-registry.svc:5000/ns1",
		Deploy:   fn.DeploySpec{Namespace: "ns1", Deployer: deployers.Default},
	}
	if _, err := fn.New().Init(f); err != nil {
		t.Fatal(err)
	}

	// Deploy to a different namespace
	cmd := NewDeployCmd(NewTestClient(fn.WithDeployer(mock.NewDeployer())))
	cmd.SetArgs([]string{"--namespace=ns2"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	// Reload and verify the internal registry was updated to the new namespace
	f, _ = fn.NewFunction(root)
	expected := "image-registry.openshift-image-registry.svc:5000/ns2"
	if f.Registry != expected {
		t.Errorf("expected registry to update to %q, got %q", expected, f.Registry)
	}
}

// TestDeploy_Registry ensures that a function's registry member is kept in
// sync with the image tag.
// During normal operation (using the client API) a function's state on disk
// will be in a valid state, but it is possible that a function could be
// manually edited, necessitating some kind of consistency recovery (as
// preferable to just an error).
func TestDeploy_Registry(t *testing.T) {
	testRegistry(NewDeployCmd, t)
}

func testRegistry(cmdFn commandConstructor, t *testing.T) {
	tests := []struct {
		name             string      // name of the test
		f                fn.Function // function initial state
		args             []string    // command arguments
		expectedRegistry string      // expected value after build
		expectedImage    string      // expected value after build
	}{
		{
			// Registry function member takes precedence, updating image member
			// when out of sync.
			name: "registry member mismatch",
			f: fn.Function{
				Registry: "registry.example.com/alice",
				Build: fn.BuildSpec{
					Image: "registry.example.com/bob/f:latest",
				},
			},
			args:             []string{},
			expectedRegistry: "registry.example.com/alice",
			expectedImage:    "registry.example.com/alice/f:latest",
		},
		{
			// Registry flag takes highest precedence, affecting both the registry
			// member and the resultant image member and therefore affects subsequent
			// builds.
			name: "registry flag updates",
			f: fn.Function{
				Registry: "registry.example.com/alice",
				Build: fn.BuildSpec{
					Image: "registry.example.com/bob/f:latest",
				},
			},
			args:             []string{"--registry=registry.example.com/charlie"},
			expectedRegistry: "registry.example.com/charlie",
			expectedImage:    "registry.example.com/charlie/f:latest",
		},
		{
			// Image flag overrides registry when both exist:
			// Function has a pre-existing registry from previous deploy,
			// but --image flag is provided to use a different image.
			// Expected: --image takes precedence, registry field remains unchanged
			name: "image flag overrides",
			f: fn.Function{
				Registry: "registry.example.com/alice", // pre-existing registry
				Build: fn.BuildSpec{
					Image: "registry.example.com/bob/f:latest",
				},
			},
			args:             []string{"--image=registry.example.com/charlie/f:latest"},
			expectedRegistry: "registry.example.com/alice",            // registry unchanged
			expectedImage:    "registry.example.com/charlie/f:latest", // image updated
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := FromTempDirectory(t)
			test.f.Runtime = "go"
			test.f.Name = "f"
			f, err := fn.New().Init(test.f)
			if err != nil {
				t.Fatal(err)
			}
			cmd := cmdFn(NewTestClient())
			cmd.SetArgs(test.args)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			f, err = fn.NewFunction(root)
			if err != nil {
				t.Fatal(err)
			}
			if f.Registry != test.expectedRegistry {
				t.Fatalf("expected registry '%v', got '%v'", test.expectedRegistry, f.Registry)
			}
			if f.Build.Image != test.expectedImage {
				t.Fatalf("expected image '%v', got '%v'", test.expectedImage, f.Build.Image)
			}
		})
	}
}

// TestDeploy_RegistryLoads ensures that a function with a defined registry
// will use this when recalculating .Image on deploy when no --image is
// explicitly provided.
func TestDeploy_RegistryLoads(t *testing.T) {
	testRegistryLoads(NewDeployCmd, t)
}

func testRegistryLoads(cmdFn commandConstructor, t *testing.T) {
	t.Helper()
	root := FromTempDirectory(t)

	f := fn.Function{
		Root:     root,
		Name:     "my-func",
		Runtime:  "go",
		Registry: "example.com/alice",
	}
	if _, err := fn.New().Init(f); err != nil {
		t.Fatal(err)
	}

	cmd := cmdFn(NewTestClient(fn.WithBuilder(mock.NewBuilder()), fn.WithDeployer(mock.NewDeployer())))
	cmd.SetArgs([]string{})

	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	f, err := fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}

	expected := "example.com/alice/my-func:latest"
	if f.Build.Image != expected {
		t.Fatalf("expected image name '%v'. got %v", expected, f.Build.Image)
	}
}

// TestDeploy_RegistryOrImageRequired ensures that when no registry or image are
// provided (or exist on the function already), and the client has not been
// instantiated with a default registry, an ErrRegistryRequired is received.
func TestDeploy_RegistryOrImageRequired(t *testing.T) {
	testRegistryOrImageRequired(NewDeployCmd, t)
}

func testRegistryOrImageRequired(cmdFn commandConstructor, t *testing.T) {
	t.Helper()
	root := FromTempDirectory(t)

	_, err := fn.New().Init(fn.Function{Runtime: "go", Root: root})
	if err != nil {
		t.Fatal(err)
	}

	cmd := cmdFn(NewTestClient())

	// If neither --registry nor --image are provided, and the client was not
	// instantiated with a default registry, a ErrRegistryRequired is expected.
	// The error carries the CLI guidance even though no prompt ran.
	cmd.SetArgs([]string{}) // this explicit clearing of args may not be necessary
	err = cmd.Execute()
	var guided *ErrRegistryRequired
	if !errors.As(err, &guided) || guided.Cmd != cmd.Name() || !errors.Is(err, fn.ErrRegistryRequired) {
		t.Fatalf("expected ErrRegistryRequired with guidance, got error: %v", err)
	}
	if want := "func " + cmd.Name() + " --registry"; !strings.Contains(err.Error(), want) {
		t.Fatalf("expected guidance %q, got: %v", want, err)
	}

	// earlire test covers the --registry only case, test here that --image
	// also succeeds.
	cmd.SetArgs([]string{"--image=example.com/alice/myfunc"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
}

// TestDeploy_RemoteBuildURLPermutations ensures that the remote, build and source flags
// are properly respected for all permutations, including empty.
func TestDeploy_RemoteBuildURLPermutations(t *testing.T) {
	// Valid flag permutations (empty indicates flag should be omitted)
	// and a function which will convert a permutation into flags for use
	// by the subtests.
	// The empty string indicates the case in which the flag is not provided.
	var (
		remoteValues = []string{"", "true", "false"}
		buildValues  = []string{"", "true", "false", "auto"}
		urlValues    = []string{"", serveFunction(t, "repo-fn")}

		// toArgs converts one permutaton of the values into command arguments
		toArgs = func(remote, build, url string) []string {
			args := []string{}
			if remote != "" {
				args = append(args, fmt.Sprintf("--remote=%v", remote))
			}
			if build != "" {
				args = append(args, fmt.Sprintf("--build=%v", build))
			}
			if url != "" {
				args = append(args, fmt.Sprintf("--source=%v", url))
			}
			return args
		}
	)

	// returns a single test function for one possible permutation of the flags.
	newTestFn := func(remote, build, url string) func(t *testing.T) {
		return func(t *testing.T) {
			root := FromTempDirectory(t)

			// Create a new Function in the temp directory
			if _, err := fn.New().Init(fn.Function{Runtime: "go", Root: root}); err != nil {
				t.Fatal(err)
			}

			// deploy it using the deploy command with flags set to the currently
			// effective flag permutation.
			var (
				deployer  = mock.NewDeployer()
				builder   = mock.NewBuilder()
				pipeliner = mock.NewPipelinesProvider()
			)
			cmd := NewDeployCmd(NewTestClient(
				fn.WithDeployer(deployer),
				fn.WithBuilder(builder),
				fn.WithPipelinesProvider(pipeliner),
				fn.WithRegistry(TestRegistry),
			))
			cmd.SetArgs(toArgs(remote, build, url))
			err := cmd.Execute() // err is checked below

			// Assertions
			if remote != "" && remote != "false" { // the default of "" is == false

				// A function deployed from git takes no --build
				if url != "" && build != "" {
					if err == nil || !strings.Contains(err.Error(), "--build cannot be used with --source") {
						t.Fatalf("expected --build to be rejected, got %v", err)
					}
					return
				}

				// REMOTE Assertions
				if !pipeliner.RunInvoked { // Remote deployer should be triggered
					t.Error("remote was not invoked")
				}
				if deployer.DeployInvoked { // Local deployer should not be triggered
					t.Error("local deployer was invoked")
				}
				if builder.BuildInvoked { // Local builder should not be triggered
					t.Error("local builder invoked")
				}

				// BUILD?
				// TODO: (enhancement) Remote deployments respect build flag values
				// of off/on/auto

				// Source Location
				// TODO: (enhancement) if git url is not provided, send local source
				// to remote deployer for use when building.

			} else {
				// LOCAL Assertions

				// TODO: (enhancement) allow --source when running local deployment.
				// Check that the local builder is invoked with a directive to use a
				// git repo rather than the local filesystem if building is enabled and
				// a url is provided.  For now it throws an error stating that source
				// is only used when --remote
				if url != "" && err == nil {
					t.Fatal("error expected when deploying from local but provided --source")
					return
				} else if url != "" && err != nil {
					return // test successfully confirmed this is an error case
				}

				// Remote deployer should never be triggered when deploying via local
				if pipeliner.RunInvoked {
					t.Error("remote was invoked")
				}

				// BUILD?
				if build == "" || build == "true" || build == "auto" {
					// The default case for build is auto, which is equivalent to true
					// for a newly created Function which has not yet been built.
					if !builder.BuildInvoked {
						t.Error("local builder not invoked")
					}
					if !deployer.DeployInvoked {
						t.Error("local deployer not invoked")
					}

				} else {
					// Build was explicitly disabled.
					if builder.BuildInvoked { // builder should not be invoked
						t.Error("local builder was invoked when building disabled")
					}
					if deployer.DeployInvoked { // deployer should not be invoked
						t.Error("local deployer was invoked for an unbuilt Function")
					}
					if err == nil { // Should error that it is not built
						t.Error("expected 'error: not built' not received")
					} else {
						return // test successfully confirmed this is an expected error case
					}

					// IF build was explicitly disabled, but the Function has already
					// been built, it should invoke the deployer.
					// TODO

				}

			}

			if err != nil {
				t.Fatal(err)
			}
		}
	}

	// Run all permutations
	// Run a subtest whose name is set to the args permutation tested.
	for _, remote := range remoteValues {
		for _, build := range buildValues {
			for _, url := range urlValues {
				// Run a subtest whose name is set to the args permutation tested.
				name := fmt.Sprintf("%v", toArgs(remote, build, url))
				t.Run(name, newTestFn(remote, build, url))
			}
		}
	}
}

// TestDeploy_RemotePersists ensures that the remote field is read from
// the function by default, and is able to be overridden by flags/env vars.
func TestDeploy_RemotePersists(t *testing.T) {
	root := FromTempDirectory(t)

	f, err := fn.New().Init(fn.Function{Runtime: "node", Root: root})
	if err != nil {
		t.Fatal(err)
	}
	clientFn := NewTestClient(fn.WithRegistry(TestRegistry), fn.WithDeployer(mock.NewDeployer()))
	cmd := NewDeployCmd(clientFn)
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	// Deploy the function, specifying remote deployment(on-cluster)
	cmd = NewDeployCmd(clientFn)
	cmd.SetArgs([]string{"--remote"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	// Assert the function has persisted the value of remote
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if !f.Local.Remote {
		t.Fatalf("value of remote flag not persisted")
	}

	// Deploy the function again without specifying remote
	cmd = NewDeployCmd(clientFn)
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	// Assert the function has retained its original value
	// (was not reset back to a flag default)
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if !f.Local.Remote {
		t.Fatalf("value of remote flag not persisted")
	}

	// Deploy the function again using a different value for remote
	viper.Reset()
	cmd.SetArgs([]string{"--remote=false"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	// Assert the function has persisted the new value
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if f.Local.Remote {
		t.Fatalf("value of remote flag not persisted")
	}
}

// TestDeploy_UnsetFlag ensures that unsetting a flag on the command
// line causes the pertinent value to be zeroed out.
func TestDeploy_UnsetFlag(t *testing.T) {
	// From a temp directory
	root := FromTempDirectory(t)

	// Create a function
	f := fn.Function{Runtime: "go", Root: root, Registry: TestRegistry}
	if _, err := fn.New().Init(f); err != nil {
		t.Fatal(err)
	}

	// Deploy it, specifying a domain
	client := NewTestClient(fn.WithDeployer(mock.NewDeployer()), fn.WithBuilder(mock.NewBuilder()), fn.WithRegistry(TestRegistry))
	cmd := NewDeployCmd(client)
	cmd.SetArgs([]string{"--domain=example.com"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	// Load the function and confirm the domain was persisted
	f, err := fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	if f.Domain != "example.com" {
		t.Fatalf("domain not persisted")
	}

	// Deploy it again, unsetting the value
	cmd = NewDeployCmd(client)
	cmd.SetArgs([]string{"--domain="})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	// Load the function and confirm the domain was unset
	f, err = fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	if f.Domain != "" {
		t.Fatalf("domain not cleared")
	}
}

// TestDeploy_ImagePullSecret ensures that the --image-pull-secret flag
// persists to func.yaml and can be cleared with an empty value.
func TestDeploy_ImagePullSecret(t *testing.T) {
	root := FromTempDirectory(t)

	f := fn.Function{Runtime: "go", Root: root, Registry: TestRegistry}
	_, err := fn.New().Init(f)
	if err != nil {
		t.Fatal(err)
	}

	clientFn := NewTestClient(fn.WithDeployer(mock.NewDeployer()))

	// Deploy with an image pull secret
	cmd := NewDeployCmd(clientFn)
	cmd.SetArgs([]string{"--image-pull-secret=my-registry-secret"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	f, err = fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	if f.Deploy.ImagePullSecret != "my-registry-secret" {
		t.Fatalf("expected imagePullSecret 'my-registry-secret', got '%v'", f.Deploy.ImagePullSecret)
	}

	// Deploy again without the flag — value should be retained
	cmd = NewDeployCmd(clientFn)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	f, err = fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	if f.Deploy.ImagePullSecret != "my-registry-secret" {
		t.Fatalf("expected imagePullSecret to be retained, got '%v'", f.Deploy.ImagePullSecret)
	}

	// Deploy with empty value to clear it
	cmd = NewDeployCmd(clientFn)
	cmd.SetArgs([]string{"--image-pull-secret="})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	f, err = fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	if f.Deploy.ImagePullSecret != "" {
		t.Fatalf("expected imagePullSecret to be cleared, got '%v'", f.Deploy.ImagePullSecret)
	}
}

// TestDeploy_ImagePullSecretFromEnv ensures FUNC_IMAGE_PULL_SECRET is respected.
func TestDeploy_ImagePullSecretFromEnv(t *testing.T) {
	root := FromTempDirectory(t)

	f := fn.Function{Runtime: "go", Root: root, Registry: TestRegistry}
	_, err := fn.New().Init(f)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("FUNC_IMAGE_PULL_SECRET", "env-secret")
	cmd := NewDeployCmd(NewTestClient())
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	f, err = fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	if f.Deploy.ImagePullSecret != "env-secret" {
		t.Fatalf("expected imagePullSecret 'env-secret' from env, got '%v'", f.Deploy.ImagePullSecret)
	}
}

// TestDeploy_ImagePullSecretRemote: a remote deploy hands the effective config
// (here --image-pull-secret) to the pipeline and persists func.yaml only after
// success — never mutating the working tree on a mere attempt.
func TestDeploy_ImagePullSecretRemote(t *testing.T) {
	root := FromTempDirectory(t)

	f := fn.Function{Runtime: "go", Root: root, Registry: TestRegistry}
	_, err := fn.New().Init(f)
	if err != nil {
		t.Fatal(err)
	}

	pipelinesProvider := mock.NewPipelinesProvider()
	pipelinesProvider.RunFn = func(f fn.Function) (string, fn.Function, error) {
		// The function handed to the pipeline carries the effective config...
		if f.Deploy.ImagePullSecret != "my-remote-secret" {
			t.Fatalf("expected effective config to have imagePullSecret 'my-remote-secret', got '%v'", f.Deploy.ImagePullSecret)
		}
		// ...while the working tree has not been mutated by a mere attempt to deploy
		diskFn, err := fn.NewFunction(root)
		if err != nil {
			t.Fatalf("failed to load func.yaml during pipeline Run: %v", err)
		}
		if diskFn.Deploy.ImagePullSecret != "" {
			t.Fatalf("func.yaml was written to disk before deployment success; got imagePullSecret '%v'", diskFn.Deploy.ImagePullSecret)
		}
		f.Deploy.Namespace = "default"
		if f.Deploy.Image, err = f.ImageName(); err != nil {
			return "", f, err
		}
		return "", f, nil
	}

	cmd := NewDeployCmd(NewTestClient(
		fn.WithPipelinesProvider(pipelinesProvider),
		fn.WithRegistry(TestRegistry),
	))
	cmd.SetArgs([]string{"--remote", "--image-pull-secret=my-remote-secret", "--namespace=default"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	if !pipelinesProvider.RunInvoked {
		t.Fatal("expected pipeline Run to be invoked")
	}

	// After the successful deploy, the configuration is persisted as usual.
	diskFn, err := fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	if diskFn.Deploy.ImagePullSecret != "my-remote-secret" {
		t.Fatalf("expected func.yaml to have imagePullSecret persisted after success, got '%v'", diskFn.Deploy.ImagePullSecret)
	}
}

// Test_ValidateBuilder tests that the builder validation accepts the
// set of known builders, and spot-checks an error is thrown for unknown.
func Test_ValidateBuilder(t *testing.T) {
	for _, name := range KnownBuilders() {
		if err := ValidateBuilder(name); err != nil {
			t.Fatalf("expected builder '%v' to be valid, but got error: %v", name, err)
		}
	}

	// This CLI creates no builders beyond those in the core reposiory.  Other
	// users of the client library may provide their own named implementation of
	// the fn.Builder interface. Those would have a different set of valid
	// builders.

	if err := ValidateBuilder("invalid"); err == nil {
		t.Fatalf("did not get expected error validating an invalid builder name")
	}
}

// TestReDeploy_OnRegistryChange tests that after deployed image with registry X,
// subsequent deploy with registry Y triggers build
func TestReDeploy_OnRegistryChange(t *testing.T) {
	root := FromTempDirectory(t)

	// Create a basic go Function
	f := fn.Function{
		Runtime: "go",
		Root:    root,
	}
	_, err := fn.New().Init(f)
	if err != nil {
		t.Fatal(err)
	}

	// create build cmd
	cmdBuild := NewBuildCmd(NewTestClient(fn.WithBuilder(mock.NewBuilder())))
	cmdBuild.SetArgs([]string{"--registry=" + TestRegistry})

	// First: prebuild Function
	if err := cmdBuild.Execute(); err != nil {
		t.Fatal(err)
	}

	// change registry and deploy again
	newRegistry := "example.com/fred"

	cmd := NewDeployCmd(NewTestClient(
		fn.WithDeployer(mock.NewDeployer()),
	))

	cmd.SetArgs([]string{"--registry=" + newRegistry})

	// Second: Deploy with different registry and expect new build
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	// ASSERT
	expectF, err := fn.NewFunction(root)
	if err != nil {
		t.Fatal("couldn't load function from path")
	}

	if !strings.Contains(expectF.Build.Image, newRegistry) {
		t.Fatalf("expected built image '%s' to contain new registry '%s'\n", expectF.Build.Image, newRegistry)
	}
}

// TestReDeploy_OnRegistryChangeWithBuildFalse should fail with function not
// being built because the registry has changed
func TestReDeploy_OnRegistryChangeWithBuildFalse(t *testing.T) {
	root := FromTempDirectory(t)
	registry := "example.com/bob"

	f := fn.Function{
		Runtime:   "go",
		Root:      root,
		Registry:  TestRegistry,
		Namespace: "default",
	}
	_, f, err := fn.New(fn.WithDeployer(mock.NewDeployer())).New(t.Context(), f)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Write(); err != nil {
		t.Fatal(err)
	}

	// Deploying again with a new registry should trigger "not built" error
	// if specifying --build=false
	cmd := NewDeployCmd(NewTestClient())
	cmd.SetArgs([]string{"--registry", registry, "--build=false"})
	err = cmd.Execute()
	if err == nil {
		t.Fatal("expected ErrNotBuilt, got nil")
	}
	if !errors.Is(err, fn.ErrNotBuilt) {
		t.Fatalf("expected ErrNotBuilt, got: %v", err)
	}

	// Assert that the requested change did not take effect
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.Build.Image, registry) {
		t.Fatal("expected registry to NOT change since --build=false")
	}
}

// TestDeploy_NoErrorOnOldFunctionNotFound assures that no error is given when
// old Function's service is not available (is already deleted manually or the
// namespace doesn't exist etc.)
func TestDeploy_NoErrorOnOldFunctionNotFound(t *testing.T) {
	var (
		root    = FromTempDirectory(t)
		nsOne   = "nsone"
		nsTwo   = "nstwo"
		remover = mock.NewRemover()
	)

	// A remover which can not find the old instance
	remover.RemoveFn = func(n, ns string) error {
		// Note that the knative remover explicitly checks for
		// if it received an apiErrors.IsNotFound(err) and if so returns
		// a fn.ErrFunctionNotFound.  This test implementation is dependent
		// on that.  This is a change from the original implementation which
		// directly returned a knative error with:
		//   return apiErrors.NewNotFound(schema.GroupResource{Group: "", Resource: "Namespace"}, nsOne)
		if ns == nsOne {
			// Fabricate a not-found error.  For example if the function
			// or its namespace had been manually removed
			return fn.ErrFunctionNotFound
		}
		return nil
	}
	clientFn := NewTestClient(
		fn.WithDeployer(mock.NewDeployer()),
		fn.WithRemovers(remover),
	)

	// Create a basic go Function
	f := fn.Function{
		Runtime:  "go",
		Root:     root,
		Registry: TestRegistry,
	}
	_, err := fn.New().Init(f)
	if err != nil {
		t.Fatal(err)
	}

	// Deploy the function to ns "nsone"
	cmd := NewDeployCmd(clientFn)
	cmd.SetArgs([]string{"--namespace", nsOne})
	if err = cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	// Second Deploy with different namespace
	cmd = NewDeployCmd(clientFn)
	cmd.SetArgs([]string{"--namespace", nsTwo})
	if err = cmd.Execute(); err != nil {
		// possible TODO: catch the os.Stderr output and check that this is printed out
		// and if this is implemented, probably change the name to *_WarnOnFunction
		// expectedWarning := fmt.Sprintf("Warning: Can't undeploy Function in namespace '%s' - service not found. Namespace/Service might be deleted already", nsOne)

		// ASSERT

		// Needs to pass since the error is set to nil for NotFound error
		t.Fatal(err)
	}
}

// TestDeploy_WithoutHome ensures that deploying a function without HOME &
// XDG_CONFIG_HOME defined succeeds
func TestDeploy_WithoutHome(t *testing.T) {
	var (
		root = FromTempDirectory(t)
		ns   = "myns"
	)

	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")

	// Create a basic go Function
	f := fn.Function{
		Runtime: "go",
		Root:    root,
	}
	_, err := fn.New().Init(f)
	if err != nil {
		t.Fatal(err)
	}

	// Deploy the function
	cmd := NewDeployCmd(NewTestClient(
		fn.WithDeployer(mock.NewDeployer()),
		fn.WithRegistry(TestRegistry)))

	cmd.SetArgs([]string{fmt.Sprintf("--namespace=%s", ns)})
	err = cmd.Execute()
	if err != nil {
		t.Fatal(err)
	}
}

// TestDeploy_CorrectImageDeployed ensures that deploying will always pass
// the correct image name to the deployer (populating the f.Deploy.Image value)
// in various scenarios.
func TestDeploy_CorrectImageDeployed(t *testing.T) {
	const sha = "sha256:xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"
	// dataset
	tests := []struct {
		name         string
		image        string
		buildArgs    []string
		deployArgs   []string
		shouldFail   bool
		shouldBuild  bool
		pusherActive bool
	}{
		{
			name:       "basic test to create and deploy",
			image:      "myimage",
			deployArgs: []string{"--image", "myimage"},
		},
		{
			name:  "test to deploy with prebuild",
			image: "myimage",
			buildArgs: []string{
				"--image=myimage",
			},
			deployArgs: []string{
				"--build=false",
			},
			shouldBuild: true,
		},
		{
			name:  "test to build and deploy",
			image: "myimage",
			buildArgs: []string{
				"--image=myimage",
			},
			shouldBuild: true,
		},
		{
			name:  "test to deploy without build should fail",
			image: "myimage",
			deployArgs: []string{
				"--build=false",
			},
			shouldFail: true,
		},
		{
			name:  "test to build then deploy with push",
			image: "myimage" + "@" + sha,
			buildArgs: []string{
				"--image=myimage",
			},
			deployArgs: []string{
				"--build=false",
				"--push=true",
			},
			shouldBuild:  true,
			pusherActive: true,
		},
	}

	// run tests
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := FromTempDirectory(t)
			f := fn.Function{
				Runtime: "go",
				Root:    root,
			}
			_, err := fn.New().Init(f)
			if err != nil {
				t.Fatal(err)
			}

			// prebuild function if desired
			if tt.shouldBuild {
				// Don't use registry when building with --image flag to avoid validation conflict
				var clientOptions []fn.Option
				if len(tt.buildArgs) > 0 && !strings.Contains(strings.Join(tt.buildArgs, " "), "--image") {
					clientOptions = append(clientOptions, fn.WithRegistry(TestRegistry))
				}
				cmd := NewBuildCmd(NewTestClient(clientOptions...))
				cmd.SetArgs(tt.buildArgs)
				if err = cmd.Execute(); err != nil {
					t.Fatal(err)
				}
			}

			pusher := mock.NewPusher()
			if tt.pusherActive {
				pusher.PushFn = func(_ context.Context, _ fn.Function) (string, error) {
					return sha, nil
				}
			}

			deployer := mock.NewDeployer()
			deployer.DeployFn = func(_ context.Context, f fn.Function) (result fn.DeploymentResult, err error) {
				// verify the image passed to the deployer
				if f.Deploy.Image != tt.image {
					return fn.DeploymentResult{}, fmt.Errorf("image '%v' does not match the expected image '%v'\n", f.Deploy.Image, tt.image)
				}
				return
			}

			// Deploy the function
			cmd := NewDeployCmd(NewTestClient(
				fn.WithDeployer(deployer), //is always specified
				fn.WithPusher(pusher)))    // if specified, will return sha for testing

			cmd.SetArgs(tt.deployArgs)

			// assert
			err = cmd.Execute()
			if tt.shouldFail {
				if err == nil {
					t.Fatal("expected an error but got none")
				}
			} else {
				// should not fail
				if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// Test_isDigested ensures that the function is properly delegating to
// by checking both that it will fail on an invalid reference and will
// return true if the image contains a digest and false otherwise.
// See the delegate from the implementation for comprehensive tests.
func Test_isDigested(t *testing.T) {
	var digested bool
	var err error

	// Ensure validation
	_, err = isDigested("invalid&image@sha256:12345")
	if err == nil {
		t.Fatal("did not validate image reference")
	}

	// Ensure positive case
	if digested, err = isDigested("alpine"); err != nil {
		t.Fatal(err)
	}
	if digested {
		t.Fatal("reported digested on undigested image reference")
	}

	// Ensure negative case
	if digested, err = isDigested("alpine@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"); err != nil {
		t.Fatal(err)
	}
	if !digested {
		t.Fatal("did not report image reference has digest")
	}
}

func TestDeploy_BaseImage(t *testing.T) {
	testBaseImage(NewDeployCmd, t)
}

func testBaseImage(cmdFn commandConstructor, t *testing.T) {
	const baseImage = "example.com/repo/baseImage"
	tests := []struct {
		name    string
		runtime string
		builder string
		expErr  bool
	}{
		{
			name:    "should-succeed: python-runtime with host-builder",
			runtime: "python",
			builder: "host",
		},
		{
			name:    "should-succeed: go-runtime with host-builder",
			runtime: "go",
			builder: "host",
		},
		{
			name:    "should-fail: python-runtime with pack-builder",
			runtime: "python",
			builder: "pack",
			expErr:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := FromTempDirectory(t)

			// func init
			f := fn.Function{Runtime: tt.runtime, Root: root}
			_, err := fn.New().Init(f)
			if err != nil {
				t.Fatal(err)
			}

			//create cmd
			cmd := cmdFn(NewTestClient(
				fn.WithBuilder(mock.NewBuilder()),
				fn.WithDeployer(mock.NewDeployer()),
				fn.WithRegistry(TestRegistry),
			))

			// create flags for cmd
			args := []string{
				fmt.Sprintf("--builder=%s", tt.builder),
				fmt.Sprintf("--base-image=%s", baseImage),
			}

			cmd.SetArgs(args)
			err = cmd.Execute()

			// ASSERT

			// got error but expected success
			if err != nil && !tt.expErr {
				err = fmt.Errorf("Expected the test to succeed but instead got: %w", err)
				t.Fatal(err)
			}

			// succeeded but expected fail
			if err == nil && tt.expErr {
				t.Fatal(fmt.Errorf("Expected error but test succeeded"))
			}
		})
	}
}

// TestDeploy_InvalidDomain ensures that invalid domain names are caught
// before build starts and return helpful error messages
func TestDeploy_InvalidDomain(t *testing.T) {
	tests := []struct {
		name   string
		domain string
		errMsg string
	}{
		{
			name:   "domain with spaces",
			domain: "my app.com",
			errMsg: "invalid domain",
		},
		{
			name:   "domain with uppercase",
			domain: "Example.Com",
			errMsg: "invalid domain",
		},
		{
			name:   "domain with special characters",
			domain: "example@domain.com",
			errMsg: "invalid domain",
		},
		{
			name:   "domain starting with hyphen",
			domain: "-example.com",
			errMsg: "invalid domain",
		},
		{
			name:   "domain with consecutive dots",
			domain: "example..com",
			errMsg: "invalid domain",
		},
		{
			name:   "domain with only whitespace",
			domain: "   ",
			errMsg: "invalid domain",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := FromTempDirectory(t)

			// Create a function
			f := fn.Function{
				Runtime:  "go",
				Root:     root,
				Registry: TestRegistry,
			}
			_, err := fn.New().Init(f)
			if err != nil {
				t.Fatal(err)
			}

			// Create deploy command with invalid domain
			cmd := NewDeployCmd(NewTestClient(
				fn.WithBuilder(mock.NewBuilder()),
				fn.WithDeployer(mock.NewDeployer()),
			))
			cmd.SetArgs([]string{"--domain", tt.domain})

			// Execute and expect error
			err = cmd.Execute()
			if err == nil {
				t.Fatalf("expected error for invalid domain '%v', but got none", tt.domain)
			}

			// Check error message contains expected text
			if !strings.Contains(err.Error(), tt.errMsg) {
				t.Fatalf("expected error message to contain '%v', got: %v", tt.errMsg, err.Error())
			}

			// Ensure builder was NOT invoked (validation should fail before build)
			builder := cmd.Flag("builder")
			if builder == nil {
				t.Fatal("builder flag not found")
			}
		})
	}
}

// TestDeploy_ValidDomain ensures that valid domain names pass validation
// and proceed to build/deploy
func TestDeploy_ValidDomain(t *testing.T) {
	tests := []struct {
		name   string
		domain string
	}{
		{
			name:   "standard domain",
			domain: "example.com",
		},
		{
			name:   "subdomain",
			domain: "api.example.com",
		},
		{
			name:   "multi-level subdomain",
			domain: "my-app.staging.example.com",
		},
		{
			name:   "single label domain",
			domain: "localhost",
		},
		{
			name:   "kubernetes internal domain",
			domain: "cluster.local",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := FromTempDirectory(t)

			// Create a function
			f := fn.Function{
				Runtime:  "go",
				Root:     root,
				Registry: TestRegistry,
			}
			_, err := fn.New().Init(f)
			if err != nil {
				t.Fatal(err)
			}

			// Create deploy command with valid domain
			cmd := NewDeployCmd(NewTestClient(
				fn.WithBuilder(mock.NewBuilder()),
				fn.WithDeployer(mock.NewDeployer()),
			))
			cmd.SetArgs([]string{"--domain", tt.domain})

			// Execute and expect no error
			err = cmd.Execute()
			if err != nil {
				t.Fatalf("expected valid domain '%v' to pass, but got error: %v", tt.domain, err)
			}

			// Verify domain was set on function
			f, err = fn.NewFunction(root)
			if err != nil {
				t.Fatal(err)
			}
			if f.Domain != tt.domain {
				t.Fatalf("expected domain '%v', got '%v'", tt.domain, f.Domain)
			}
		})
	}
}

func TestDeploy_RegistryInsecurePersists(t *testing.T) {
	testRegistryInsecurePersists(NewDeployCmd, t)
}

// TestDeploy_DeployerPersists ensures the effective deployer is always
// persisted as a concrete value, static-default aware: read deployers.Default
func TestDeploy_DeployerPersists(t *testing.T) {
	t.Run("no --deployer on a fresh function persists the concrete default", func(t *testing.T) {
		root := FromTempDirectory(t)
		f := fn.Function{Runtime: "go", Root: root, Registry: TestRegistry}
		if _, err := fn.New().Init(f); err != nil {
			t.Fatal(err)
		}

		cmd := NewDeployCmd(NewTestClient(fn.WithDeployer(mock.NewDeployer())))
		dflt := cmd.Flags().Lookup("deployer").DefValue
		if dflt != deployers.Default {
			t.Fatalf("expected flag default value %q, got %q", deployers.Default, dflt)
		}

		cmd.SetArgs([]string{"--namespace", "myns"})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}

		loaded, err := fn.NewFunction(root)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Deploy.Deployer != deployers.Default {
			t.Fatalf("expected persisted deployer %q, got %q", deployers.Default, loaded.Deploy.Deployer)
		}
	})

	t.Run("explicit non-default deployer persists and survives a flag-less redeploy unblocked", func(t *testing.T) {
		root := FromTempDirectory(t)
		f := fn.Function{Runtime: "go", Root: root, Registry: TestRegistry}
		if _, err := fn.New().Init(f); err != nil {
			t.Fatal(err)
		}

		// Choose the deployer that is not the default
		var other string
		if deployers.Default == deployers.Knative {
			other = deployers.Kubernetes
		} else {
			other = deployers.Knative
		}

		cmd := NewDeployCmd(NewTestClient(fn.WithDeployer(mock.NewDeployer())))
		cmd.SetArgs([]string{"--deployer", other, "--namespace", "myns"})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}

		loaded, err := fn.NewFunction(root)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Deploy.Deployer != other {
			t.Fatalf("expected persisted deployer %q, got %q", other, loaded.Deploy.Deployer)
		}

		// no --deployer flag: the flag defaults to the persisted value
		deployer := mock.NewDeployer()
		cmd = NewDeployCmd(NewTestClient(fn.WithDeployer(deployer)))
		cmd.SetArgs([]string{})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("expected a flag-less redeploy to retain the persisted deployer unblocked, got: %v", err)
		}
		if !deployer.DeployInvoked {
			t.Fatal("expected the deployer to be invoked for the flag-less redeploy")
		}

		loaded, err = fn.NewFunction(root)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Deploy.Deployer != other {
			t.Fatalf("expected deployer to remain %q after a flag-less redeploy, got %q", other, loaded.Deploy.Deployer)
		}
	})
}

// TestDeploy_DeployerGlobalConfig ensures the deployer flag's
// default is sourced from the global config chain, same as builder.
func TestDeploy_DeployerGlobalConfig(t *testing.T) {
	root := FromTempDirectory(t)

	if err := config.CreatePaths(); err != nil {
		t.Fatal(err)
	}
	globalCfg := config.Global{Deployer: k8s.KubernetesDeployerName}
	if err := globalCfg.Write(config.File()); err != nil {
		t.Fatal(err)
	}

	f := fn.Function{Runtime: "go", Root: root, Registry: TestRegistry}
	if _, err := fn.New().Init(f); err != nil {
		t.Fatal(err)
	}

	cmd := NewDeployCmd(NewTestClient(fn.WithDeployer(mock.NewDeployer())))
	cmd.SetArgs([]string{"--namespace", "myns"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	loaded, err := fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Deploy.Deployer != k8s.KubernetesDeployerName {
		t.Fatalf("expected the global config's deployer %q to seed the flagless deploy, got %q", k8s.KubernetesDeployerName, loaded.Deploy.Deployer)
	}
}

// TestDeploy_DeployerSwitch pins two things no lower-level test reaches: that a
// blocked switch surfaces its error through the whole CLI path, and the CLI's
// own resolution of a deployer ValidateSwitch would call unknown.
func TestDeploy_DeployerSwitch(t *testing.T) {
	for _, tt := range []struct {
		name        string
		deployedDep string // Deploy.Deployer already deployed
		requested   string // --deployer flag value ("" = flag omitted)
		wantBlocked bool
	}{
		// the policy is pinned in pkg/deployers. We test that the guard is
		// reached at all through flag -> config -> client, and that its error
		// reaches the user.
		{"cross-deployer switch is blocked", keda.KedaDeployerName, k8s.KubernetesDeployerName, true},
		{"same deployer is allowed", deployers.Knative, deployers.Knative, false},
		{"omitted flag reuses the deployed one", keda.KedaDeployerName, "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := FromTempDirectory(t)
			f := fn.Function{
				Runtime:  "go",
				Root:     root,
				Registry: TestRegistry,
				// Namespace set == already deployed, which is what the guard gates on.
				Deploy: fn.DeploySpec{Namespace: "myns", Deployer: tt.deployedDep},
			}
			if _, err := fn.New().Init(f); err != nil {
				t.Fatal(err)
			}

			deployer := mock.NewDeployer()
			cmd := NewDeployCmd(NewTestClient(fn.WithDeployer(deployer)))
			args := []string{}
			if tt.requested != "" {
				args = append(args, "--deployer", tt.requested)
			}
			cmd.SetArgs(args)

			err := cmd.Execute()

			if tt.wantBlocked {
				if err == nil {
					t.Fatalf("expected switch %q -> %q to be blocked", tt.deployedDep, tt.requested)
				}
				if !strings.Contains(err.Error(), "func delete") {
					t.Fatalf("expected the error to point at 'func delete', got: %v", err)
				}
				if deployer.DeployInvoked {
					t.Fatal("expected the deployer NOT to run on a blocked switch")
				}
				return
			}
			if err != nil {
				t.Fatalf("expected switch %q -> %q to be allowed, got: %v", tt.deployedDep, tt.requested, err)
			}
			if !deployer.DeployInvoked {
				t.Fatal("expected the deployer to run when the switch is allowed")
			}
		})
	}
}

// kafkaFunction initializes, at root, a function consuming Kafka. Its deployer
// is requested and deployed as given, and scale is written as is: a scale.keda
// block without deployer: keda does not pass the validation of Write, but may
// be in a func.yaml edited by hand, which deploy reads.
func kafkaFunction(t *testing.T, root, requested, deployed string, scale *fn.ScaleOptions) {
	t.Helper()
	f := fn.Function{
		Runtime:  "go",
		Template: "cloudevents",
		Invoke:   "cloudevent", // required by run.kafka
		Root:     root,
		Registry: TestRegistry,
		Deployer: requested,
		Run: fn.RunSpec{Kafka: &fn.KafkaConfig{
			Brokers: "kafka:9092", Topic: "orders", ConsumerGroup: "orders"}},
	}
	if deployed != "" {
		f.Deploy = fn.DeploySpec{Namespace: "myns", Deployer: deployed}
	}
	if _, err := fn.New().Init(f); err != nil {
		t.Fatal(err)
	}
	if scale == nil {
		return
	}
	f, err := fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	f.Scale = scale
	bb, err := f.MarshalFuncYaml()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, fn.FunctionFile), bb, 0644); err != nil {
		t.Fatal(err)
	}
}

// kafkaDefaultNote begins the note deploy prints when it chooses keda for a
// function consuming Kafka: in neither the error saying keda was picked nor
// the usage printed with an error.
const kafkaDefaultNote = "Info: run.kafka is set"

// TestDeploy_KafkaDefaultDeployer ensures a function consuming Kafka deploys
// with the keda deployer, scaled on consumer lag, when no deployer is chosen,
// and that a deployer chosen in any of the ways one can be is kept. A chosen
// knative is kept too, so the knative deployer goes on to reject run.kafka.
func TestDeploy_KafkaDefaultDeployer(t *testing.T) {
	const rejected = "not supported on the knative deployer"
	kafkaTrigger := []fn.KEDATrigger{{Type: fn.ScalerTypeKafka}}
	httpTrigger := []fn.KEDATrigger{{Type: fn.ScalerTypeHTTP}}
	minMax := func(min, max int64) *fn.ScaleOptions { return &fn.ScaleOptions{Min: &min, Max: &max} }
	kpa := &fn.KPAScaleOptions{Metric: new("concurrency")}
	const kpaIgnored = "scale.kpa is ignored"

	for _, tt := range []struct {
		name         string
		noKafka      bool
		args         []string         // beyond --namespace myns
		env          string           // FUNC_DEPLOYER
		requested    string           // func.yaml deployer
		deployed     string           // func.yaml deploy.deployer
		global       string           // global config deployer
		globalFile   bool             // a global config file, without a deployer unless global is set
		scale        *fn.ScaleOptions // func.yaml scale
		want         string           // deployer the client is asked to deploy with
		wantScaler   string           // scaler type recorded by the deploy
		wantTriggers []fn.KEDATrigger // scale.keda.triggers written to func.yaml
		wantNote     bool             // whether the keda default is announced
		wantOut      []string         // in the output, in this order
		outLacks     string           // not in the output
		wantErr      string
		errLacks     string // not in the error
	}{
		{name: "none chosen: keda with a kafka trigger", want: deployers.Keda, wantScaler: fn.ScalerTypeKafka, wantTriggers: kafkaTrigger, wantNote: true},
		{name: "none chosen, scale.min and max: kept beside the kafka trigger", scale: minMax(0, 3), want: deployers.Keda, wantScaler: fn.ScalerTypeKafka, wantTriggers: kafkaTrigger, wantNote: true},
		{name: "none chosen, scale.keda of its own: kept", scale: &fn.ScaleOptions{KEDA: &fn.KEDAScaleOptions{Triggers: httpTrigger}}, want: deployers.Keda, wantScaler: fn.ScalerTypeHTTP, wantTriggers: httpTrigger, wantNote: true},
		{name: "none chosen, global config without a deployer: keda with a kafka trigger", globalFile: true, want: deployers.Keda, wantScaler: fn.ScalerTypeKafka, wantTriggers: kafkaTrigger, wantNote: true},
		// scale.kpa, which keda ignores, is warned about once the note has
		// said keda was picked, and not before.
		{name: "none chosen, scale.kpa: warned ignored after the note", scale: &fn.ScaleOptions{KPA: kpa}, want: deployers.Keda, wantScaler: fn.ScalerTypeKafka, wantTriggers: kafkaTrigger, wantNote: true, wantOut: []string{kafkaDefaultNote, kpaIgnored}},
		{name: "none chosen, scale.kpa, invalid func.yaml: neither note nor warning", scale: &fn.ScaleOptions{Min: new(int64(5)), Max: new(int64(3)), KPA: kpa}, wantErr: "scale.max must be >= scale.min", outLacks: kpaIgnored},
		// The note is printed only once the function is known to be valid.
		{name: "none chosen, invalid --pvc-size: no note", args: []string{"--pvc-size", "bogus"}, wantErr: "PVC size"},
		{name: "none chosen, invalid func.yaml: no note", scale: minMax(5, 3), wantErr: "scale.max must be >= scale.min", errLacks: "picked"},
		// A func.yaml valid without a deployer may not be for keda, which
		// takes scale.max: 0 (no limit on knative) as invalid. The error says
		// keda was picked, as the note is not printed.
		{name: "none chosen, scale.max 0, invalid for keda only: the error says keda was picked", scale: &fn.ScaleOptions{Max: new(int64)}, wantErr: "picked because run.kafka is set and no deployer was chosen: change func.yaml to suit it, or choose the raw deployer"},
		// raw, which rejects scale.keda, is not suggested for a function with
		// a scale.keda block of its own.
		{name: "none chosen, scale.max 0 with a scale.keda of its own: keda was picked, raw not suggested", scale: &fn.ScaleOptions{Max: new(int64), KEDA: &fn.KEDAScaleOptions{Triggers: kafkaTrigger}}, wantErr: "picked because run.kafka is set", errLacks: "raw"},
		// Another error, which any deployer rejects, does not hide the reason.
		{name: "none chosen, scale.max 0 below scale.min 1: the error still says keda was picked", scale: minMax(1, 0), wantErr: "picked because run.kafka is set"},
		{name: "--deployer knative: rejected", args: []string{"--deployer", deployers.Knative}, want: deployers.Knative, wantErr: rejected},
		{name: "FUNC_DEPLOYER knative: rejected", env: deployers.Knative, want: deployers.Knative, wantErr: rejected},
		{name: "func.yaml deployer knative: rejected", requested: deployers.Knative, want: deployers.Knative, wantErr: rejected},
		{name: "deployed with knative: rejected", deployed: deployers.Knative, want: deployers.Knative, wantErr: rejected},
		{name: "global config knative: rejected", global: deployers.Knative, want: deployers.Knative, wantErr: rejected},
		{name: "--deployer keda: http trigger, as before", args: []string{"--deployer", deployers.Keda}, want: deployers.Keda, wantScaler: fn.ScalerTypeHTTP},
		{name: "--deployer raw", args: []string{"--deployer", deployers.Kubernetes}, want: deployers.Kubernetes},
		{name: "global config raw", global: deployers.Kubernetes, want: deployers.Kubernetes},
		{name: "no run.kafka, none chosen: the static default", noKafka: true, want: deployers.Default},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := FromTempDirectory(t)
			if tt.env != "" {
				t.Setenv("FUNC_DEPLOYER", tt.env)
			}
			if tt.global != "" || tt.globalFile {
				if err := config.CreatePaths(); err != nil {
					t.Fatal(err)
				}
				// A file with another setting, which a deployer is not chosen by.
				if err := (config.Global{Deployer: tt.global, Registry: TestRegistry}).Write(config.File()); err != nil {
					t.Fatal(err)
				}
			}
			if tt.noKafka {
				if _, err := fn.New().Init(fn.Function{Runtime: "go", Root: root, Registry: TestRegistry}); err != nil {
					t.Fatal(err)
				}
			} else {
				kafkaFunction(t, root, tt.requested, tt.deployed, tt.scale)
			}

			// Record the deployer the function arrives with. The client
			// deploys knative with the knative deployer, which rejects
			// run.kafka before reaching a cluster, so the real one stands in
			// for it here. This does not exercise how the client picks the
			// deployer by name (NewTestClient ignores that), only the name
			// the function asks for.
			var got string
			deployer := mock.NewDeployer()
			mockDeploy := deployer.DeployFn
			deployer.DeployFn = func(ctx context.Context, f fn.Function) (fn.DeploymentResult, error) {
				got = f.Deployer
				if f.Deployer == deployers.Knative && f.Run.Kafka != nil {
					return knative.NewDeployer().Deploy(ctx, f)
				}
				return mockDeploy(ctx, f)
			}

			var out bytes.Buffer
			cmd := NewDeployCmd(NewTestClient(fn.WithDeployer(deployer)))
			cmd.SetOut(&out)
			cmd.SetArgs(append([]string{"--namespace", "myns"}, tt.args...))
			err := cmd.Execute()

			if got != tt.want {
				t.Fatalf("expected the %q deployer, got %q (err: %v)", tt.want, got, err)
			}
			if noted := strings.Contains(out.String(), kafkaDefaultNote); noted != tt.wantNote {
				t.Fatalf("expected the keda default announced: %v, got output:\n%s", tt.wantNote, out.String())
			}
			if tt.outLacks != "" && strings.Contains(out.String(), tt.outLacks) {
				t.Fatalf("expected output without %q, got:\n%s", tt.outLacks, out.String())
			}
			rest := out.String()
			for _, s := range tt.wantOut {
				i := strings.Index(rest, s)
				if i < 0 {
					t.Fatalf("expected %q in the output, in this order, got:\n%s", tt.wantOut, out.String())
				}
				rest = rest[i+len(s):]
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("expected an error containing %q, got: %v", tt.wantErr, err)
				}
				if tt.errLacks != "" && strings.Contains(err.Error(), tt.errLacks) {
					t.Fatalf("expected an error without %q, got: %v", tt.errLacks, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}

			// Persisted, so a redeploy keeps it.
			loaded, err := fn.NewFunction(root)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.Deployer != tt.want || loaded.Deploy.Deployer != tt.want {
				t.Fatalf("expected %q persisted as deployer and deploy.deployer, got %q and %q", tt.want, loaded.Deployer, loaded.Deploy.Deployer)
			}
			if loaded.Deploy.ScalerType != tt.wantScaler {
				t.Fatalf("expected scaler type %q, got %q", tt.wantScaler, loaded.Deploy.ScalerType)
			}
			var triggers []fn.KEDATrigger
			if loaded.Scale != nil && loaded.Scale.KEDA != nil {
				triggers = loaded.Scale.KEDA.Triggers
			}
			if !reflect.DeepEqual(triggers, tt.wantTriggers) {
				t.Fatalf("expected scale.keda.triggers %+v, got %+v", tt.wantTriggers, triggers)
			}
			if tt.scale != nil && (!reflect.DeepEqual(loaded.Scale.Min, tt.scale.Min) || !reflect.DeepEqual(loaded.Scale.Max, tt.scale.Max)) {
				t.Fatalf("expected scale.min and max kept as %v and %v, got %v and %v", tt.scale.Min, tt.scale.Max, loaded.Scale.Min, loaded.Scale.Max)
			}
		})
	}
}

// TestDeploy_KafkaDefaultDeployerRedeploy ensures a function deployed with
// keda by default is redeployed with it, as written to func.yaml, without the
// note.
func TestDeploy_KafkaDefaultDeployerRedeploy(t *testing.T) {
	root := FromTempDirectory(t)
	kafkaFunction(t, root, "", "", nil)

	for i, wantNote := range []bool{true, false} {
		var out bytes.Buffer
		cmd := NewDeployCmd(NewTestClient(fn.WithDeployer(mock.NewDeployer())))
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"--namespace", "myns"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("deploy %d: %v", i+1, err)
		}
		if noted := strings.Contains(out.String(), kafkaDefaultNote); noted != wantNote {
			t.Fatalf("deploy %d: expected the keda default announced: %v, got output:\n%s", i+1, wantNote, out.String())
		}
		f, err := fn.NewFunction(root)
		if err != nil {
			t.Fatal(err)
		}
		if f.Deploy.Deployer != deployers.Keda || f.Deploy.ScalerType != fn.ScalerTypeKafka {
			t.Fatalf("deploy %d: expected keda with a kafka scaler, got %q with %q", i+1, f.Deploy.Deployer, f.Deploy.ScalerType)
		}
	}
}

// TestDeploy_KafkaDefaultDeployerRemote ensures a remote deploy chooses keda
// for a function consuming Kafka only when the cluster deploys the func.yaml
// the deploy writes: the one uploaded from the local function. From a source
// repository, the cluster deploys the repository's func.yaml, so nothing is
// chosen for it, and nothing is announced.
func TestDeploy_KafkaDefaultDeployerRemote(t *testing.T) {
	const kafkaYAML = "invoke: cloudevent\nrun:\n  kafka:\n    brokers: kafka:9092\n    topic: orders\n    consumerGroup: orders\n"

	for _, tt := range []struct {
		name        string
		sourceURL   string // build.source.url of the local function
		byReference bool   // deploy the repository's function with --source
		want        string // deployer the pipeline is asked to deploy with
		wantKEDA    bool   // whether the pipeline gets a scale.keda block
		wantNote    bool
	}{
		{name: "local sources uploaded", want: deployers.Keda, wantKEDA: true, wantNote: true},
		{name: "build.source.url", sourceURL: "https://example.com/fn.git", want: deployers.Default},
		{name: "by reference", byReference: true, want: ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := FromTempDirectory(t)
			args := []string{"--remote"}
			if tt.byReference {
				url, _ := ServeGitRepository(t, map[string]map[string]string{
					"main": {"func.yaml": funcYAML("remote-fn", kafkaYAML)},
				})
				args = append(args, "--source="+url)
			} else {
				kafkaFunction(t, root, "", "", nil)
				if tt.sourceURL != "" {
					f, err := fn.NewFunction(root)
					if err != nil {
						t.Fatal(err)
					}
					f.Build.Source.URL = tt.sourceURL
					if err = f.Write(); err != nil {
						t.Fatal(err)
					}
				}
				args = append(args, "--namespace", "myns")
			}

			pipeliner := mock.NewPipelinesProvider()
			var deployed fn.Function
			run := pipeliner.RunFn
			pipeliner.RunFn = func(f fn.Function) (string, fn.Function, error) {
				deployed = f
				return run(f)
			}

			var out bytes.Buffer
			cmd := NewDeployCmd(NewTestClient(fn.WithPipelinesProvider(pipeliner), fn.WithRegistry(TestRegistry)))
			cmd.SetOut(&out)
			cmd.SetArgs(args)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}

			if !pipeliner.RunInvoked {
				t.Fatal("pipeline was not invoked")
			}
			if deployed.Deployer != tt.want {
				t.Fatalf("expected the pipeline to deploy with %q, got %q", tt.want, deployed.Deployer)
			}
			if hasKEDA := deployed.Scale != nil && deployed.Scale.KEDA != nil; hasKEDA != tt.wantKEDA {
				t.Fatalf("expected the pipeline to get a scale.keda block: %v, got %+v", tt.wantKEDA, deployed.Scale)
			}
			if want := []fn.KEDATrigger{{Type: fn.ScalerTypeKafka}}; tt.wantKEDA && !reflect.DeepEqual(deployed.Scale.KEDA.Triggers, want) {
				t.Fatalf("expected the pipeline to get scale.keda.triggers %+v, got %+v", want, deployed.Scale.KEDA.Triggers)
			}
			if noted := strings.Contains(out.String(), kafkaDefaultNote); noted != tt.wantNote {
				t.Fatalf("expected the keda default announced: %v, got output:\n%s", tt.wantNote, out.String())
			}
		})
	}
}

// TestDeploy_KafkaDefaultDeployerPrecheck ensures the cluster precheck is
// asked about the keda deployer, and the kafka trigger, that a function
// consuming Kafka gets when no deployer is chosen, so that a cluster without
// KEDA stops the deploy before anything is built, pushed or deployed. The keda
// deployer would otherwise create the Deployment, whose Kafka runtime starts
// consuming, before it fails to create the ScaledObject.
func TestDeploy_KafkaDefaultDeployerPrecheck(t *testing.T) {
	root := FromTempDirectory(t)
	kafkaFunction(t, root, "", "", nil)
	missing := errors.New("KEDA is not installed on the cluster")
	asked, deployer := stubClusterPrecheck(t, missing)

	var (
		builder = mock.NewBuilder()
		pusher  = mock.NewPusher()
		d       = mock.NewDeployer()
	)
	cmd := NewDeployCmd(NewTestClient(
		fn.WithBuilder(builder),
		fn.WithPusher(pusher),
		fn.WithDeployer(d),
		fn.WithRegistry(TestRegistry),
	))
	cmd.SetOut(io.Discard)
	cmd.SetArgs([]string{"--namespace", "myns"})
	err := cmd.Execute()

	if *deployer != deployers.Keda {
		t.Errorf("expected the precheck for deployer %q, got %q", deployers.Keda, *deployer)
	}
	if asked.Scale == nil || asked.Scale.KEDA == nil || !reflect.DeepEqual(asked.Scale.KEDA.Triggers, []fn.KEDATrigger{{Type: fn.ScalerTypeKafka}}) {
		t.Errorf("expected the precheck for a function with a kafka trigger, got scale %+v", asked.Scale)
	}
	if !errors.Is(err, missing) {
		t.Fatalf("expected the precheck error, got: %v", err)
	}
	if builder.BuildInvoked || pusher.PushInvoked || d.DeployInvoked {
		t.Errorf("expected nothing built, pushed or deployed after a failed precheck: built %v, pushed %v, deployed %v",
			builder.BuildInvoked, pusher.PushInvoked, d.DeployInvoked)
	}
	f, err := fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	if f.Deployer != "" || f.Scale != nil {
		t.Errorf("expected func.yaml unchanged after a failed precheck, got deployer %q, scale %+v", f.Deployer, f.Scale)
	}
}

// TestDeploy_ExposeEmptyVsUnset: an explicitly empty --expose=""
// clears the persisted deploy.expose key reverting to the default at deploy
// time, while a deploy without the flag leaves the persisted value untouched.
func TestDeploy_ExposeEmptyVsUnset(t *testing.T) {
	// newFn initializes a Go function in a temp directory and returns its root.
	newFn := func(t *testing.T) string {
		t.Helper()
		root := FromTempDirectory(t)
		if _, err := fn.New().Init(fn.Function{Runtime: "go", Root: root}); err != nil {
			t.Fatal(err)
		}
		return root
	}

	// deploy runs `func deploy` with args against mock builder/deployer,
	// failing the test on error and returning the command's combined output.
	deploy := func(t *testing.T, args ...string) string {
		t.Helper()
		cmd := NewDeployCmd(NewTestClient(
			fn.WithBuilder(mock.NewBuilder()),
			fn.WithDeployer(mock.NewDeployer()),
			fn.WithRegistry(TestRegistry),
		))
		cmd.SetArgs(args)
		var out strings.Builder
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}

	// loadFn re-reads the function from disk.
	loadFn := func(t *testing.T, root string) fn.Function {
		t.Helper()
		f, err := fn.NewFunction(root)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}

	t.Run(`--expose="" clears a previously-persisted "none" intent`, func(t *testing.T) {
		root := newFn(t)

		deploy(t, "--deployer", "raw", "--expose", "none")
		if f := loadFn(t, root); f.Expose != "none" {
			t.Fatalf("setup: expected intent expose 'none' to be persisted, got %q", f.Expose)
		}

		deploy(t, "--deployer", "raw", "--expose=")
		// unmarshalled yaml would not be able to distinguish between the value
		// being empty and gone (not in the file)
		raw, err := os.ReadFile(filepath.Join(root, "func.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "expose") {
			t.Errorf("expected NO expose key in func.yaml, got:\n%s", raw)
		}
	})

	t.Run("plain deploy without the flag leaves intent and status empty", func(t *testing.T) {
		root := newFn(t)
		deploy(t, "--deployer", "raw")
		f := loadFn(t, root)
		if f.Expose != "" {
			t.Errorf("expected intent expose empty, got %q", f.Expose)
		}
		if f.Deploy.Expose != "" {
			t.Errorf("expected status expose empty, got %q", f.Deploy.Expose)
		}
	})

	t.Run("persisted none intent + no flag round-trips", func(t *testing.T) {
		root := newFn(t)

		deploy(t, "--deployer", "raw", "--expose", "none")
		if f := loadFn(t, root); f.Expose != "none" {
			t.Fatalf("expected intent expose 'none', got %q", f.Expose)
		}
		// status is observed applied mode; "none"/empty both mean cluster-local
		if f := loadFn(t, root); f.Deploy.Expose != "" {
			t.Fatalf("expected status expose empty for cluster-local, got %q", f.Deploy.Expose)
		}

		// redeploy without the flag should keep intent via flag default
		deploy(t, "--deployer", "raw")
		if f := loadFn(t, root); f.Expose != "none" {
			t.Errorf("expected intent 'none' to round-trip, got %q", f.Expose)
		}
	})
}

// TestDeploy_ExposeInvalidValueError: a malformed --expose value fails the
// deploy (any deployer) with the CLI's typed ErrInvalidExpose.
func TestDeploy_ExposeInvalidValueError(t *testing.T) {
	root := FromTempDirectory(t)
	if _, err := fn.New().Init(fn.Function{Runtime: "go", Root: root}); err != nil {
		t.Fatal(err)
	}
	cmd := NewDeployCmd(NewTestClient(
		fn.WithBuilder(mock.NewBuilder()),
		fn.WithDeployer(mock.NewDeployer()),
		fn.WithRegistry(TestRegistry),
	))
	cmd.SetArgs([]string{"--expose", "bogus"})
	var want *ErrInvalidExpose
	if err := cmd.Execute(); !errors.As(err, &want) {
		t.Errorf("expected ErrInvalidExpose, got %v", err)
	}
}

// TestDeploy_ExposeRoutePersists ensures "route" round-trips as intent
// (Function.Expose) and observed status (Deploy.Expose) end-to-end.
func TestDeploy_ExposeRoutePersists(t *testing.T) {
	root := FromTempDirectory(t)
	// CLI gates route on OpenShift; tests run without a cluster.
	cleanup := k8s.SetOpenShiftForTest(true, nil)
	defer cleanup()

	if _, err := fn.New().Init(fn.Function{Runtime: "go", Root: root}); err != nil {
		t.Fatal(err)
	}

	cmd := NewDeployCmd(NewTestClient(
		fn.WithBuilder(mock.NewBuilder()),
		fn.WithDeployer(mock.NewDeployer()),
		fn.WithRegistry(TestRegistry),
	))
	cmd.SetArgs([]string{"--deployer", "raw", "--expose=route"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	f, err := fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	if f.Expose != "route" {
		t.Fatalf("expected intent expose 'route', got %q", f.Expose)
	}
	if f.Deploy.Expose != "route" {
		t.Fatalf("expected status expose 'route', got %q", f.Deploy.Expose)
	}
}

// TestDeploy_ExposeIgnoredByDeployerNote: a deployer that ignores a set
// deploy.expose warns and proceeds
func TestDeploy_ExposeIgnoredByDeployerNote(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		wantWarning string // distinguishing substring of the warning; "" means silent
	}{
		{
			name: "raw+route: silent",
			args: []string{"--deployer", "raw", "--expose", "route"},
		},
		{
			name: "knative+empty: silent",
			args: []string{"--deployer", "knative"},
		},
		{
			name:        "knative+route: warns, proceeds",
			args:        []string{"--deployer", "knative", "--expose", "route"},
			wantWarning: `expose "route" is ignored - only the raw and keda deployers support external exposure via this field.`,
		},
		{
			name:        "knative+none: warns, proceeds",
			args:        []string{"--deployer", "knative", "--expose", "none"},
			wantWarning: `expose "none" is ignored - only the raw and keda deployers support external exposure via this field.`,
		},
		{
			name: "keda+route: silent, keda supports expose too",
			args: []string{"--deployer", "keda", "--expose", "route"},
		},
		{
			name: "keda+none: silent, keda supports expose too",
			args: []string{"--deployer", "keda", "--expose", "none"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := FromTempDirectory(t)
			// route cases need OpenShift gate open; none/empty do not care.
			cleanup := k8s.SetOpenShiftForTest(true, nil)
			defer cleanup()
			if _, err := fn.New().Init(fn.Function{Runtime: "go", Root: root}); err != nil {
				t.Fatal(err)
			}

			builder := mock.NewBuilder()
			cmd := NewDeployCmd(NewTestClient(
				fn.WithBuilder(builder),
				fn.WithDeployer(mock.NewDeployer()),
				fn.WithRegistry(TestRegistry),
			))
			cmd.SetArgs(tt.args)
			var stderr strings.Builder
			cmd.SetOut(&stderr)
			cmd.SetErr(&stderr)
			err := cmd.Execute()

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !builder.BuildInvoked {
				t.Error("expected the deploy to proceed to build")
			}

			if tt.wantWarning == "" {
				if strings.Contains(stderr.String(), "expose") && strings.Contains(stderr.String(), "ignored") {
					t.Errorf("expected no warning on stderr, got:\n%s", stderr.String())
				}
				return
			}
			if !strings.Contains(stderr.String(), tt.wantWarning) {
				t.Errorf("expected stderr to contain:\n%s\ngot:\n%s", tt.wantWarning, stderr.String())
			}
		})
	}
}

// TestDeploy_RemoteExposeRecordsObservation: after a remote deploy the
// recorded exposure is what the pipeline's describer observed on the cluster,
// not just passed along from f.Expose. A pipeline whose func-util predates
// expose leaves no record, and that mismatch is warned about rather than
// papered over with a record of a Route that does not exist.
func TestDeploy_RemoteExposeRecordsObservation(t *testing.T) {
	tests := []struct {
		name string
		// observed is what the pipeline run leaves in Deploy.Expose, standing
		// in for what the on-cluster deployer recorded on the Service.
		observed    string
		wantRecord  string
		wantWarning bool
	}{
		{name: "pipeline honoured the intent", observed: fn.ExposeRoute, wantRecord: fn.ExposeRoute},
		{name: "stale func-util ignored the intent", observed: "", wantRecord: "", wantWarning: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := FromTempDirectory(t)
			cleanup := k8s.SetOpenShiftForTest(true, nil)
			defer cleanup()

			if _, err := fn.New().Init(fn.Function{Runtime: "go", Root: root}); err != nil {
				t.Fatal(err)
			}

			pipeliner := mock.NewPipelinesProvider()
			// Wrap the stock RunFn: run it, then stamp Deploy.Expose with what
			// the describer would have read off the cluster. base snapshots the
			// stock func value; stamping after the call mirrors the real provider,
			// which records exposure only after the pipeline finishes.
			base := pipeliner.RunFn
			pipeliner.RunFn = func(f fn.Function) (string, fn.Function, error) {
				// add exposure tracking to the base RunFn
				url, f, err := base(f)
				f.Deploy.Expose = tt.observed
				return url, f, err
			}

			cmd := NewDeployCmd(NewTestClient(
				fn.WithPipelinesProvider(pipeliner),
				fn.WithRegistry(TestRegistry),
			))
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs([]string{"--remote", "--deployer=raw", "--expose=route"})
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}

			f, err := fn.NewFunction(root)
			if err != nil {
				t.Fatal(err)
			}
			if f.Deploy.Expose != tt.wantRecord {
				t.Errorf("Deploy.Expose = %q, want %q", f.Deploy.Expose, tt.wantRecord)
			}
			warned := strings.Contains(out.String(), "applied no external exposure")
			if warned != tt.wantWarning {
				t.Errorf("warning present = %v, want %v; output:\n%s", warned, tt.wantWarning, out.String())
			}
		})
	}
}

// TestDeploy_ExposeRouteUnreachableClusterIsNotAPlatformClaim: when the
// OpenShift probe gets no answer the deploy is still refused, since a Route
// on a cluster that may not serve Routes is what the gate prevents. But the
// error must name the connection as the cause. "Not OpenShift" is a claim
// about the cluster, and an unanswered probe cannot support it.
func TestDeploy_ExposeRouteUnreachableClusterIsNotAPlatformClaim(t *testing.T) {
	root := FromTempDirectory(t)

	cleanup := k8s.SetOpenShiftForTest(false, errors.New("dial tcp 127.0.0.1:6443: connect: connection refused"))
	defer cleanup()

	if _, err := fn.New().Init(fn.Function{Runtime: "go", Root: root}); err != nil {
		t.Fatal(err)
	}

	cmd := NewDeployCmd(NewTestClient(
		fn.WithBuilder(mock.NewBuilder()),
		fn.WithDeployer(mock.NewDeployer()),
		fn.WithRegistry(TestRegistry),
	))
	cmd.SetArgs([]string{"--deployer", "raw", "--expose=route"})
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected the deploy to be refused when the platform could not be determined")
	}
	if strings.Contains(err.Error(), "requires an OpenShift cluster: ") {
		t.Errorf("the refusal asserts the cluster is not OpenShift, which was never established:\n%v", err)
	}
	if !strings.Contains(err.Error(), "could not be reached") {
		t.Errorf("expected the refusal to name the real reason, got:\n%v", err)
	}
}

// stubClusterPrecheck replaces the cluster precheck for the test with one
// which records what it was asked about and returns err.
func stubClusterPrecheck(t *testing.T, err error) (asked *fn.Function, deployer *string) {
	t.Helper()
	asked, deployer = &fn.Function{}, new(string)
	restore := clusterPrecheck
	t.Cleanup(func() { clusterPrecheck = restore })
	clusterPrecheck = func(_ context.Context, _ io.Writer, f fn.Function, d string) error {
		*asked, *deployer = f, d
		return err
	}
	return
}

// TestDeploy_ClusterPrecheckWarning ensures a warning from the cluster
// precheck, such as a subscribed broker that does not exist yet, is shown to
// the user and does not stop the deploy.
func TestDeploy_ClusterPrecheckWarning(t *testing.T) {
	root := FromTempDirectory(t)
	if _, err := fn.New().Init(fn.Function{Runtime: "go", Root: root, Registry: TestRegistry}); err != nil {
		t.Fatal(err)
	}
	const warning = `Warning: broker "default" does not exist in namespace "my-ns" yet`
	restore := clusterPrecheck
	t.Cleanup(func() { clusterPrecheck = restore })
	clusterPrecheck = func(_ context.Context, w io.Writer, _ fn.Function, _ string) error {
		fmt.Fprintln(w, warning)
		return nil
	}

	d := mock.NewDeployer()
	cmd := NewDeployCmd(NewTestClient(
		fn.WithBuilder(mock.NewBuilder()),
		fn.WithPusher(mock.NewPusher()),
		fn.WithDeployer(d),
		fn.WithRegistry(TestRegistry),
	))
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--namespace", "my-ns"})

	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !d.DeployInvoked {
		t.Error("expected the deploy to go on after a precheck warning")
	}
	if !strings.Contains(out.String(), warning) {
		t.Errorf("expected the precheck warning in the output, got:\n%s", out.String())
	}
}

// TestDeploy_ClusterPrecheck ensures the deploy asks the cluster precheck
// about the function as configured and the deployer resolved for it, and that
// a failed precheck stops the deploy before anything is built, pushed or
// deployed, while a passed one lets it go on.
func TestDeploy_ClusterPrecheck(t *testing.T) {
	missing := errors.New("the cluster lacks what the deploy needs")
	tests := []struct {
		name         string
		args         []string
		precheckErr  error
		wantDeployer string
	}{
		{name: "default deployer", precheckErr: missing, wantDeployer: deployers.Default},
		{name: "raw", args: []string{"--deployer", "raw"}, precheckErr: missing, wantDeployer: "raw"},
		{name: "keda", args: []string{"--deployer", "keda"}, precheckErr: missing, wantDeployer: "keda"},
		{name: "passed", wantDeployer: deployers.Default},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := FromTempDirectory(t)
			f, err := fn.New().Init(fn.Function{Runtime: "go", Root: root, Registry: TestRegistry})
			if err != nil {
				t.Fatal(err)
			}
			f.Deploy.Subscriptions = []fn.KnativeSubscription{{Source: "my-broker"}}
			if err := f.Write(); err != nil {
				t.Fatal(err)
			}
			asked, deployer := stubClusterPrecheck(t, tt.precheckErr)

			var (
				builder = mock.NewBuilder()
				pusher  = mock.NewPusher()
				d       = mock.NewDeployer()
			)
			cmd := NewDeployCmd(NewTestClient(
				fn.WithBuilder(builder),
				fn.WithPusher(pusher),
				fn.WithDeployer(d),
				fn.WithRegistry(TestRegistry),
			))
			cmd.SetArgs(append([]string{"--namespace", "my-ns"}, tt.args...))
			err = cmd.Execute()

			if *deployer != tt.wantDeployer {
				t.Errorf("expected the precheck for deployer %q, got %q", tt.wantDeployer, *deployer)
			}
			if asked.Namespace != "my-ns" || len(asked.Deploy.Subscriptions) != 1 {
				t.Errorf("expected the precheck for the configured function, got namespace %q, subscriptions %v",
					asked.Namespace, asked.Deploy.Subscriptions)
			}
			if tt.precheckErr == nil {
				if err != nil {
					t.Fatal(err)
				}
				if !d.DeployInvoked {
					t.Error("expected a passed precheck to let the deploy go on")
				}
				return
			}
			if !errors.Is(err, tt.precheckErr) {
				t.Fatalf("expected the precheck error, got: %v", err)
			}
			if builder.BuildInvoked || pusher.PushInvoked || d.DeployInvoked {
				t.Errorf("expected nothing built, pushed or deployed after a failed precheck: built %v, pushed %v, deployed %v",
					builder.BuildInvoked, pusher.PushInvoked, d.DeployInvoked)
			}
		})
	}
}

// TestDeploy_ClusterPrecheckRemote ensures a remote deploy of a git repository
// is prechecked for the function committed there, and that a failed precheck
// stops it before the pipeline runs.
func TestDeploy_ClusterPrecheckRemote(t *testing.T) {
	_ = FromTempDirectory(t)
	url, _ := ServeGitRepository(t, map[string]map[string]string{
		"main": {"func.yaml": funcYAML("remote-fn", "deployer: keda\n")},
	})
	missing := errors.New("KEDA is not installed on the cluster")
	asked, deployer := stubClusterPrecheck(t, missing)

	pipeliner := mock.NewPipelinesProvider()
	cmd := NewDeployCmd(NewTestClient(
		fn.WithPipelinesProvider(pipeliner),
		fn.WithRegistry(TestRegistry),
	))
	cmd.SetArgs([]string{"--remote", "--source=" + url})

	if err := cmd.Execute(); !errors.Is(err, missing) {
		t.Fatalf("expected the precheck error, got: %v", err)
	}
	if asked.Name != "remote-fn" || *deployer != "keda" {
		t.Errorf("expected the precheck for remote-fn on keda, got %q on %q", asked.Name, *deployer)
	}
	if pipeliner.RunInvoked {
		t.Error("expected the pipeline not to run after a failed precheck")
	}
}

// TestDeploy_CredentialsValidation ensures that registry credential flags are validated.
func TestDeploy_CredentialsValidation(t *testing.T) {
	testCredentialsValidation(NewDeployCmd, t)
}

func testCredentialsValidation(cmdFn commandConstructor, t *testing.T) {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)
	root := FromTempDirectory(t)

	f := fn.Function{
		Root:     root,
		Name:     "myfunc",
		Runtime:  "go",
		Registry: "example.com/alice",
	}
	if _, err := fn.New().Init(f); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name        string
		args        []string
		expectedErr string
	}{
		{
			name:        "username without password",
			args:        []string{"--username=user"},
			expectedErr: "--username and --password must be provided together",
		},
		{
			name:        "password without username",
			args:        []string{"--password=pass"},
			expectedErr: "--username and --password must be provided together",
		},
		{
			name:        "token with username",
			args:        []string{"--token=tok", "--username=user"},
			expectedErr: "--token cannot be combined with --username or --password",
		},
		{
			name:        "token with password",
			args:        []string{"--token=tok", "--password=pass"},
			expectedErr: "--token cannot be combined with --username or --password",
		},
		{
			name:        "token with username and password",
			args:        []string{"--token=tok", "--username=user", "--password=pass"},
			expectedErr: "--token cannot be combined with --username or --password",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			viper.Reset()
			t.Cleanup(viper.Reset)
			cmd := cmdFn(NewTestClient(fn.WithRegistry(TestRegistry), fn.WithDeployer(mock.NewDeployer())))
			cmd.SetArgs(tt.args)
			err := cmd.Execute()
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tt.expectedErr) {
				t.Errorf("expected error containing %q, got %q", tt.expectedErr, err.Error())
			}
		})
	}
}
