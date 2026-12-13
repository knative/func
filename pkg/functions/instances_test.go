package functions_test

import (
	"errors"
	"strings"
	"testing"

	fn "knative.dev/func/pkg/functions"
	. "knative.dev/func/pkg/testing"
)

// TestInstances_LocalErrors tests the three possible error states for a function
// when attempting to access a local instance.
func TestInstances_LocalErrors(t *testing.T) {
	root, rm := Mktemp(t)
	defer rm()

	// Create a function that will not be running
	f, err := fn.New().Init(fn.Function{Runtime: "go", Root: root})
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name   string
		f      fn.Function
		wantIs error
		wantAs any
	}{
		{
			name:   "Not running", // Function exists but is not running
			f:      f,
			wantIs: fn.ErrNotRunning,
		},
		{
			name:   "Not initialized", // A function directory is provided, but no function exists
			f:      fn.Function{Root: "testdata/not-initialized"},
			wantAs: &fn.ErrNotInitialized{},
		},
		{
			name:   "Root required", // No root directory is provided
			f:      fn.Function{},
			wantIs: fn.ErrRootRequired,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			i := fn.InstanceRefs{}
			_, err := i.Local(t.Context(), tt.f)
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("Local() error = %v, want %#v", err, tt.wantIs)
			}
			if tt.wantAs != nil && !errors.As(err, tt.wantAs) {
				t.Errorf("Local() error = %v, want %#v", err, tt.wantAs)
			}
		})
	}
}

// TestInstance_RemoteErrors tests the possible error states for a function when
// attempting to access a remote instance.
func TestInstance_RemoteErrors(t *testing.T) {
	root, rm := Mktemp(t)
	defer rm()

	// Create a function that will not be running
	_, err := fn.New().Init(fn.Function{Runtime: "go", Namespace: "ns1", Root: root})
	if err != nil {
		t.Fatal(err)
	}

	// Load the function
	if _, err := fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}

	var nameRequired = "requires function name"
	var nsRequired = "requires namespace"

	tests := []struct {
		test      string
		name      string
		namespace string
		want      string
	}{
		{
			test:      "missing namespace",
			name:      "foo",
			namespace: "",
			want:      nsRequired,
		},
		{
			test:      "missing name",
			name:      "",
			namespace: "ns",
			want:      nameRequired,
		},
		{
			test:      "missing both",
			name:      "",
			namespace: "",
			want:      nameRequired,
		},
	}
	for _, test := range tests {
		t.Run(test.test, func(t *testing.T) {
			i := fn.InstanceRefs{}
			_, err := i.Remote(t.Context(), test.name, test.namespace)
			if err == nil {
				t.Fatal("did not receive expected error")
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Errorf("expected error to contain '%v', got '%v'", test.want, err)
			}
		})
	}

}

// TestInstances_InvokeNotDeployed ensures invoking a function that is neither
// running locally nor deployed reports ErrNotRunning, so the CLI can show its
// guidance, rather than an error about the missing namespace.
func TestInstances_InvokeNotDeployed(t *testing.T) {
	root, rm := Mktemp(t)
	defer rm()

	client := fn.New()
	if _, err := client.Init(fn.Function{Runtime: "go", Root: root}); err != nil {
		t.Fatal(err)
	}

	for _, target := range []string{"", fn.EnvironmentRemote} {
		_, _, err := client.Invoke(t.Context(), root, target, fn.NewInvokeMessage())
		if !errors.Is(err, fn.ErrNotRunning) {
			t.Errorf("target %q: expected ErrNotRunning, got %v", target, err)
		}
	}
}
