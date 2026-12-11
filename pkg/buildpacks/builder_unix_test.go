//go:build unix

package buildpacks

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	pack "github.com/buildpacks/pack/pkg/client"

	fn "knative.dev/func/pkg/functions"
)

// TestBuild_CAFileUmask ensures the CA binding can be read by the build
// user, who is not the user running func, even under a strict umask.
func TestBuild_CAFileUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })

	root := t.TempDir()
	writeCAFile(t, filepath.Join(root, "bundle.pem"), 2)

	var (
		i = &mockImpl{}
		b = NewBuilder(WithImpl(i))
		f = fn.Function{Runtime: "node", Root: root, Local: fn.Local{BuildCAFile: "bundle.pem"}}
	)
	i.BuildFn = func(ctx context.Context, opts pack.BuildOptions) error {
		dir := caBindingDir(t, opts, "/platform/bindings/func-build-ca")
		bundleDir := caBindingDir(t, opts, "/platform/bindings/func-build-ca-bundle")
		for name, want := range map[string]os.FileMode{
			dir:                              0755,
			filepath.Dir(dir):                0755,
			filepath.Join(dir, "type"):       0644,
			filepath.Join(dir, "ca-0.pem"):   0644,
			filepath.Join(dir, "ca-1.pem"):   0644,
			bundleDir:                        0755,
			filepath.Join(bundleDir, "type"): 0644,
			filepath.Join(bundleDir, "ca-certificates.crt"): 0644,
		} {
			fi, err := os.Stat(name)
			if err != nil {
				t.Fatal(err)
			}
			if got := fi.Mode().Perm(); got != want {
				t.Errorf("%s: expected mode %v, got %v", name, want, got)
			}
		}
		return nil
	}
	if err := b.Build(t.Context(), f, nil); err != nil {
		t.Fatal(err)
	}
}
