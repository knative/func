package cmd

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"knative.dev/func/pkg/pipelines/tekton"
	. "knative.dev/func/pkg/testing"
)

// TestEnvironment_TaskImages ensures that func environment prints the images
// the Tekton tasks run, as a build with -ldflags -X sets them.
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

// TestEnvironment_NoKubeconfig ensures that a missing kubeconfig is reported
// on stderr, so that stdout can still be parsed.
func TestEnvironment_NoKubeconfig(t *testing.T) {
	root := FromTempDirectory(t)
	t.Setenv("KUBECONFIG", filepath.Join(root, "missing"))

	var stdout, stderr bytes.Buffer
	cmd := NewEnvironmentCmd(NewTestClient(), &Version{Vers: "v0.42.0"})
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"--format", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	if !json.Valid(stdout.Bytes()) {
		t.Errorf("stdout is not JSON:\n%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "error getting client config") {
		t.Errorf("stderr = %q, want the client config error", stderr.String())
	}
}
