package cmd

import (
	"errors"
	"path/filepath"
	"testing"

	fn "knative.dev/func/pkg/functions"
	. "knative.dev/func/pkg/testing"
	"knative.dev/func/pkg/utils"
)

// TestCreate_Execute ensures that an invocation of create with minimal settings
// and valid input completes without error; degenerate case.
func TestCreate_Execute(t *testing.T) {
	_ = FromTempDirectory(t)

	cmd := NewCreateCmd(NewClient)
	cmd.SetArgs([]string{"--language", "go", "myfunc"})

	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
}

// TestCreate_NoRuntime ensures that an invocation of create must be
// done with a runtime.
func TestCreate_NoRuntime(t *testing.T) {
	_ = FromTempDirectory(t)

	cmd := NewCreateCmd(NewClient)
	cmd.SetArgs([]string{"myfunc"}) // Do not use test command args

	err := cmd.Execute()
	var e ErrNoRuntime
	if !errors.As(err, &e) {
		t.Fatalf("Did not receive ErrNoRuntime. Got %v", err)
	}
}

// TestCreate_WithNoRuntime ensures that an invocation of create must be
// done with one of the valid runtimes only.
func TestCreate_WithInvalidRuntime(t *testing.T) {
	_ = FromTempDirectory(t)

	cmd := NewCreateCmd(NewClient)
	cmd.SetArgs([]string{"--language", "invalid", "myfunc"})

	err := cmd.Execute()
	var e ErrInvalidRuntime
	if !errors.As(err, &e) {
		t.Fatalf("Did not receive ErrInvalidRuntime. Got %v", err)
	}
}

// TestCreate_InvalidTemplate ensures that an invocation of create must be
// done with one of the valid templates only.
func TestCreate_InvalidTemplate(t *testing.T) {
	_ = FromTempDirectory(t)

	cmd := NewCreateCmd(NewClient)
	cmd.SetArgs([]string{"--language", "go", "--template", "invalid", "myfunc"})

	err := cmd.Execute()
	var e ErrInvalidTemplate
	if !errors.As(err, &e) {
		t.Fatalf("Did not receive ErrInvalidTemplate. Got %v", err)
	}
}

// TestCreate_ValidatesName ensures that the create command only accepts
// DNS-1123 labels for function name.
func TestCreate_ValidatesName(t *testing.T) {
	_ = FromTempDirectory(t)

	// Execute the command with a function name containing invalid characters and
	// confirm the expected error is returned
	cmd := NewCreateCmd(NewClient)
	cmd.SetArgs([]string{"invalid!"})
	err := cmd.Execute()
	var e utils.ErrInvalidFunctionName
	if !errors.As(err, &e) {
		t.Fatalf("Did not receive ErrInvalidFunctionName. Got %v", err)
	}
}

// TestCreate_ConfigOptional ensures that the system can be used without
// any additional configuration being required.
func TestCreate_ConfigOptional(t *testing.T) {
	_ = FromTempDirectory(t)

	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	cmd := NewCreateCmd(NewClient)
	cmd.SetArgs([]string{"--language=go", "myfunc"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	// Not failing is success. Config files or settings beyond what are
	// automatically written to the given config home are currently optional.
}

// TestCreate_NameFromCleanPath ensures that the function name comes from the
// directory that is created, not from the raw path argument.
func TestCreate_NameFromCleanPath(t *testing.T) {
	sep := string(filepath.Separator)
	for _, tc := range []struct {
		arg string // path passed to create
		dir string // directory the function is created in
	}{
		{"myfunc" + sep + ".", "myfunc"},
		{"myfunc" + sep + "sub" + sep + "..", "myfunc"},
		{"sub/myfunc", filepath.Join("sub", "myfunc")}, // "/" on Windows
	} {
		t.Run(tc.arg, func(t *testing.T) {
			root := FromTempDirectory(t)

			cmd := NewCreateCmd(NewClient)
			cmd.SetArgs([]string{"--language", "go", tc.arg})
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}

			f, err := fn.NewFunction(filepath.Join(root, tc.dir))
			if err != nil {
				t.Fatal(err)
			}
			if f.Name != "myfunc" {
				t.Fatalf("expected name %q, got %q", "myfunc", f.Name)
			}
		})
	}
}
