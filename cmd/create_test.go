package cmd

import (
	"errors"
	"strings"
	"testing"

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

// TestCreate_PathAndPositionalConflict ensures that specifying both --path and a positional
// argument returns an error.
func TestCreate_PathAndPositionalConflict(t *testing.T) {
	_ = FromTempDirectory(t)

	cmd := NewCreateCmd(NewClient)
	cmd.SetArgs([]string{"--language", "go", "--path", "pathA", "pathB"})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected error when both --path and positional argument are specified, got nil")
	}
	if !strings.Contains(err.Error(), "cannot specify both --path and a positional argument") {
		t.Fatalf("expected error to contain 'cannot specify both --path and a positional argument', got: %v", err)
	}
}

// TestCreate_MultiplePositionalArgs ensures that specifying more than one positional argument returns an error.
func TestCreate_MultiplePositionalArgs(t *testing.T) {
	_ = FromTempDirectory(t)

	cmd := NewCreateCmd(NewClient)
	cmd.SetArgs([]string{"--language", "go", "arg1", "arg2"})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected error when multiple positional arguments are specified, got nil")
	}
	if !strings.Contains(err.Error(), "accepts at most 1 positional argument") {
		t.Fatalf("expected error to contain 'accepts at most 1 positional argument', got: %v", err)
	}
}

// TestCreate_CaseInsensitiveRuntime ensures that runtime flag is matched case-insensitively.
func TestCreate_CaseInsensitiveRuntime(t *testing.T) {
	for _, rt := range []string{"Go", "GO", "Python", "PYTHON", "Node"} {
		t.Run(rt, func(t *testing.T) {
			_ = FromTempDirectory(t)
			cmd := NewCreateCmd(NewClient)
			cmd.SetArgs([]string{"--language", rt, "myfunc"})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("expected create to succeed for runtime %q, got error: %v", rt, err)
			}
		})
	}
}

// TestCreate_CaseInsensitiveTemplate ensures that template flag is matched case-insensitively.
func TestCreate_CaseInsensitiveTemplate(t *testing.T) {
	for _, tmpl := range []string{"HTTP", "Http", "CloudEvents", "cloudevents"} {
		t.Run(tmpl, func(t *testing.T) {
			_ = FromTempDirectory(t)
			cmd := NewCreateCmd(NewClient)
			cmd.SetArgs([]string{"--language", "go", "--template", tmpl, "myfunc"})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("expected create to succeed for template %q, got error: %v", tmpl, err)
			}
		})
	}
}
