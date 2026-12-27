package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/ory/viper"

	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/mock"
	. "knative.dev/func/pkg/testing"
)

// TestConfigGitRemove_Path ensures that the function at the path provided via
// either --path or FUNC_PATH is the one whose Git settings are removed, and that
// a function in the current working directory is left untouched.
func TestConfigGitRemove_Path(t *testing.T) {
	tests := []struct {
		name string
		env  bool // provide values via environment variables rather than flags
	}{
		{name: "flag"},
		{name: "env", env: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// viper.HasChanged, which decides whether to prompt, compares with
			// values read by any previous run within the same process.
			viper.Reset()
			t.Cleanup(viper.Reset)

			cwdRoot := FromTempDirectory(t)
			otherRoot := t.TempDir()

			// Two functions, both with Git settings: one in the current
			// working directory and one elsewhere.
			source := fn.Source{URL: "https://example.com/repo.git", Revision: "main", Dir: "sub"}
			for name, root := range map[string]string{"cwd-func": cwdRoot, "other-func": otherRoot} {
				f, err := fn.New().Init(fn.Function{Root: root, Name: name, Runtime: "go", Registry: TestRegistry})
				if err != nil {
					t.Fatal(err)
				}
				f.Build.Source = source
				if err = f.Write(); err != nil {
					t.Fatal(err)
				}
			}
			cwdBefore, err := os.ReadFile(filepath.Join(cwdRoot, fn.FunctionFile))
			if err != nil {
				t.Fatal(err)
			}

			// Provider which confirms it receives the function at the given path.
			provider := mock.NewPipelinesProvider()
			provider.RemovePACFn = func(f fn.Function) error {
				if f.Name != "other-func" {
					t.Errorf("expected Git resources of 'other-func' to be removed, got '%v'", f.Name)
				}
				return nil
			}

			var verbose bool
			newClient := func(cfg ClientConfig, _ ...fn.Option) (*fn.Client, func()) {
				verbose = cfg.Verbose
				return fn.New(fn.WithPipelinesProvider(provider)), func() {}
			}

			args := []string{"--delete-local"} // explicit, so as not to prompt
			if test.env {
				t.Setenv("FUNC_PATH", otherRoot)
				t.Setenv("FUNC_VERBOSE", "true")
			} else {
				args = append(args, "--path", otherRoot, "--verbose")
			}

			cmd := NewConfigGitRemoveCmd(newClient)
			cmd.SetArgs(args)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}

			if !provider.RemovePACInvoked {
				t.Error("pipelines provider's RemovePAC not invoked")
			}
			if !verbose {
				t.Error("verbose was not passed to the client")
			}

			other, err := fn.NewFunction(otherRoot)
			if err != nil {
				t.Fatal(err)
			}
			if other.Build.Source != (fn.Source{}) {
				t.Errorf("expected Git settings of the function at path to be removed, got %+v", other.Build.Source)
			}

			cwdAfter, err := os.ReadFile(filepath.Join(cwdRoot, fn.FunctionFile))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(cwdBefore, cwdAfter) {
				t.Errorf("function in the current directory was modified.\nbefore:\n%s\nafter:\n%s", cwdBefore, cwdAfter)
			}
		})
	}
}
