package cmd

import (
	"testing"

	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/mock"
	. "knative.dev/func/pkg/testing"
)

// TestBuild_InvalidImage ensures a malformed --image is rejected before the
// builder runs, rather than being built and saved to func.yaml.
func TestBuild_InvalidImage(t *testing.T) {
	root := FromTempDirectory(t)
	if _, err := fn.New().Init(fn.Function{Runtime: "go", Root: root}); err != nil {
		t.Fatal(err)
	}
	builder := mock.NewBuilder()
	cmd := NewBuildCmd(NewTestClient(fn.WithBuilder(builder), fn.WithRegistry(TestRegistry)))
	cmd.SetArgs([]string{"--image=UPPER/Case:!!"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected an error for a malformed image")
	}
	if builder.BuildInvoked {
		t.Fatal("the builder should not run")
	}
}
