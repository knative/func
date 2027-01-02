package functions_test

import (
	"os"
	"path/filepath"
	"testing"

	fn "knative.dev/func/pkg/functions"
)

// TestNewFunction_InvalidSpecVersion ensures a specVersion which is not a
// semantic version is reported as an error rather than a panic.
func TestNewFunction_InvalidSpecVersion(t *testing.T) {
	for _, v := range []string{"0", "0.36", "v0.36.0", "latest"} {
		root := t.TempDir()
		content := "specVersion: " + v + "\nname: f\nruntime: go\n"
		if err := os.WriteFile(filepath.Join(root, fn.FunctionFile), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := fn.NewFunction(root); err == nil {
			t.Errorf("specVersion %q: expected an error", v)
		}
	}
}
