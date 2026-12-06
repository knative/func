package cmd

import (
	"bytes"
	"encoding/json"
	"testing"

	"knative.dev/func/pkg/pipelines/tekton"
	. "knative.dev/func/pkg/testing"
)

// TestEnvironment_TaskImages ensures that func environment prints the images
// and the bundle the Tekton tasks run, as a build with -ldflags -X sets them.
func TestEnvironment_TaskImages(t *testing.T) {
	_ = FromTempDirectory(t)

	vars := []struct {
		name string
		v    *string
		to   string
	}{
		{"FuncUtilsImage", &tekton.FuncUtilImage, "example.com/mirror/func-utils:1"},
		{"DeployerImage", &tekton.DeployerImage, "example.com/mirror/deployer:1"},
		{"ScaffoldImage", &tekton.ScaffoldImage, "example.com/mirror/scaffold:1"},
		{"S2IImage", &tekton.S2IImage, "example.com/mirror/s2i:1"},
		{"GitCloneBundle", &tekton.GitCloneBundle, "example.com/mirror/git-clone-bundle:1"},
		{"GitInitImage", &tekton.GitInitImage, "example.com/mirror/git-init:1"},
		{"BashImage", &tekton.BashImage, "example.com/mirror/bash:1"},
		{"BuildahImage", &tekton.BuildahImage, "example.com/mirror/buildah:1"},
	}
	for _, x := range vars {
		old := *x.v
		*x.v = x.to
		t.Cleanup(func() { *x.v = old })
	}

	var out bytes.Buffer
	cmd := NewEnvironmentCmd(NewTestClient(), &Version{Vers: "v0.42.0"})
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--format", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	var env Environment
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("output is not an Environment: %v\n%s", err, out.String())
	}

	got := map[string]string{
		"FuncUtilsImage": env.FuncUtilsImage,
		"DeployerImage":  env.DeployerImage,
		"ScaffoldImage":  env.ScaffoldImage,
		"S2IImage":       env.S2IImage,
		"GitCloneBundle": env.GitCloneBundle,
		"GitInitImage":   env.GitInitImage,
		"BashImage":      env.BashImage,
		"BuildahImage":   env.BuildahImage,
	}
	for _, x := range vars {
		if got[x.name] != x.to {
			t.Errorf("%s = %q, want %q", x.name, got[x.name], x.to)
		}
	}
}
