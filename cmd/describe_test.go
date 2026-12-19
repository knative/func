package cmd

import (
	"context"
	"errors"
	"strings"
	"testing"

	"knative.dev/func/pkg/deployers"
	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/mock"
	. "knative.dev/func/pkg/testing"
)

// Test_routeMarker pins the human-facing route labels. Only the raw and keda
// deployers get markers; their describers list the external route first when
// one exists. Knative manages its own exposure and gets no label.
func Test_routeMarker(t *testing.T) {
	tests := []struct {
		name     string
		deployer string
		expose   string
		idx      int
		want     string
	}{
		{"knative is never marked", deployers.Knative, "", 0, ""},
		{"raw exposed: external route first", deployers.Kubernetes, fn.ExposeRoute, 0, " (exposed)"},
		{"raw exposed: internal route second", deployers.Kubernetes, fn.ExposeRoute, 1, " (cluster-local)"},
		{"raw cluster-local", deployers.Kubernetes, "", 0, " (cluster-local)"},
		{"keda exposed: external route first", deployers.Keda, fn.ExposeRoute, 0, " (exposed)"},
		{"keda cluster-local", deployers.Keda, "", 0, " (cluster-local)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			i := info{Deployer: tt.deployer, Expose: tt.expose}
			if got := i.routeMarker(tt.idx); got != tt.want {
				t.Errorf("routeMarker(%d) = %q, want %q", tt.idx, got, tt.want)
			}
		})
	}
}

// TestDescribe_Default ensures that running describe when there is no
// function in the given directory fails correctly.
func TestDescribe_Default(t *testing.T) {
	_ = FromTempDirectory(t)
	describer := mock.NewDescriber()

	cmd := NewDescribeCmd(NewTestClient(fn.WithDescribers(describer)))
	cmd.SetArgs([]string{})
	err := cmd.Execute()

	if err == nil {
		t.Fatal("describing a nonexistent function should error")
	}
	if !strings.Contains(err.Error(), "No function found in provided path") {
		t.Fatalf("Unexpected error text returned: %v", err)
	}
	if describer.DescribeInvoked {
		t.Fatal("Describer incorrectly invoked")
	}
}

// TestDescribe_Undeployed ensures that describing a function which exists,
// but has not been deployed, reports it as not deployed without asking the
// describers, which need the deployed namespace.
func TestDescribe_Undeployed(t *testing.T) {
	root := FromTempDirectory(t)

	client := fn.New()
	_, err := client.Init(fn.Function{
		Name:     "testfunc",
		Runtime:  "go",
		Registry: TestRegistry,
		Root:     root,
	})
	if err != nil {
		t.Fatal(err)
	}

	describer := mock.NewDescriber()

	cmd := NewDescribeCmd(NewTestClient(fn.WithDescribers(describer)))
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); !errors.Is(err, fn.ErrNotDeployed) {
		t.Fatalf("expected ErrNotDeployed, got: %v", err)
	}

	if describer.DescribeInvoked {
		t.Fatal("Describer invoked for an undeployed function")
	}
}

// TestDescribe_ByName ensures that describing a function by name invokes
// the describer appropriately.
func TestDescribe_ByName(t *testing.T) {
	var (
		testname  = "testname"
		describer = mock.NewDescriber()
	)

	describer.DescribeFn = func(_ context.Context, name, namespace string) (fn.Instance, error) {
		if name != testname {
			t.Fatalf("expected describe name '%v', got '%v'", testname, name)
		}
		return fn.Instance{}, nil
	}

	cmd := NewDescribeCmd(NewTestClient(fn.WithDescribers(describer)))
	cmd.SetArgs([]string{testname})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	if !describer.DescribeInvoked {
		t.Fatal("Describer not invoked")
	}
}

// TestDescribe_ByProject ensures that describing the currently active project
// (func created in the current working directory) invokes the describer with
// its name correctly.
func TestDescribe_ByProject(t *testing.T) {
	root := FromTempDirectory(t)
	expected := "testname"

	_, err := fn.New().Init(fn.Function{
		Name:     expected,
		Runtime:  "go",
		Registry: TestRegistry,
		Root:     root,
		Deploy:   fn.DeploySpec{Namespace: "default"},
	})
	if err != nil {
		t.Fatal(err)
	}

	describer := mock.NewDescriber()
	describer.DescribeFn = func(_ context.Context, name, namespace string) (i fn.Instance, err error) {
		if name != expected {
			t.Fatalf("expected describer to receive name %q, got %q", expected, name)
		}
		return fn.Instance{}, nil
	}
	cmd := NewDescribeCmd(NewTestClient(fn.WithDescribers(describer)))
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
}

// TestDescribe_NameAndPathExclusivity ensures that providing both a name
// and a path will generate an error.
func TestDescribe_NameAndPathExclusivity(t *testing.T) {
	d := mock.NewDescriber()
	cmd := NewDescribeCmd(NewTestClient(fn.WithDescribers(d)))
	cmd.SetArgs([]string{"-p", "./testpath", "testname"})
	if err := cmd.Execute(); err == nil {
		t.Fatalf("expected error on conflicting flags not received")
	} else if !errors.Is(err, ErrNameAndPathConflict) {
		t.Fatalf("expected ErrNameAndPathExclusivity, got %v", err)
	}
	if d.DescribeInvoked {
		t.Fatal("describer was invoked when conflicting flags were provided")
	}
}

// TestDescribe_WrapsNotInitialized ensures that describe command wraps
// ErrNotInitialized with CLI-specific guidance via wrapDescribeError.
func TestDescribe_WrapsNotInitialized(t *testing.T) {
	_ = FromTempDirectory(t)
	describer := mock.NewDescriber()

	cmd := NewDescribeCmd(NewTestClient(fn.WithDescribers(describer)))
	cmd.SetArgs([]string{})
	err := cmd.Execute()

	if err == nil {
		t.Fatal("expected an error when describing a non-existent function")
	}
	var cliNotInit *ErrNotInitialized
	if !errors.As(err, &cliNotInit) {
		t.Fatalf("expected ErrNotInitialized, got %T: %v", err, err)
	}
	if cliNotInit.Cmd != "describe" {
		t.Fatalf("expected Cmd 'describe', got '%v'", cliNotInit.Cmd)
	}
	if !strings.Contains(err.Error(), "func describe") {
		t.Fatalf("expected error to contain 'func describe' guidance, got: %v", err)
	}

}

// TestDescribe_InvalidOutputFormat ensures that describe fails early when an
// invalid output format is specified without invoking the describer.
func TestDescribe_InvalidOutputFormat(t *testing.T) {
	_ = FromTempDirectory(t)
	describer := mock.NewDescriber()

	cmd := NewDescribeCmd(NewTestClient(fn.WithDescribers(describer)))
	cmd.SetArgs([]string{"--output", "invalid-format"})
	err := cmd.Execute()

	if err == nil {
		t.Fatal("expected an error for invalid output format, got nil")
	}
	if !strings.Contains(err.Error(), "format not recognized: invalid-format") {
		t.Fatalf("expected format not recognized error, got %v", err)
	}
	if describer.DescribeInvoked {
		t.Fatal("describer should not be invoked when invalid output format is specified")
	}
}
