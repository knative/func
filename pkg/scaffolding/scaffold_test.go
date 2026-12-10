package scaffolding

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"
	"knative.dev/func/pkg/filesystem"

	. "knative.dev/func/pkg/testing"
)

// TestWrite_RuntimeErrors ensures that known runtimes which are not
// yet implemented return a "not yet available" message, and unrecognized
// runtimes state as much.
func TestWrite_RuntimeErrors(t *testing.T) {
	tests := []struct {
		Runtime  string
		Expected any
	}{
		{"go", nil},
		{"python", nil},
		{"rust", &ErrDetectorNotImplemented{}},
		{"node", &ErrDetectorNotImplemented{}},
		{"typescript", &ErrDetectorNotImplemented{}},
		{"quarkus", &ErrDetectorNotImplemented{}},
		{"springboot", &ErrDetectorNotImplemented{}},
		{"other", &ErrRuntimeNotRecognized{}},
	}
	for _, test := range tests {
		t.Run(test.Runtime, func(t *testing.T) {
			// Since runtime validation during signature detection is the very first
			// thing that occurs, we can elide most of the setup and pass zero
			// values for source directory, output directory and invocation.
			// This may need to be expanded in the event the Write function is
			// expanded to have more preconditions.
			err := Write("", "", test.Runtime, "", nil)
			if test.Expected != nil && err == nil {
				t.Fatalf("expected runtime %v to yield a detection error", test.Runtime)
			}
			if test.Expected != nil && !errors.As(err, test.Expected) {
				t.Fatalf("did not receive expected error type for %v runtime.", test.Runtime)
			}
			t.Logf("ok: %v", err)
		})
	}
}

// TestWrite ensures that the Write method writes Scaffolding to the given
// destination.  This is a fairly shallow test.  See the Scaffolding and
// Detector tests for more depth.
func TestWrite(t *testing.T) {
	// The filesystem containing scaffolding is expected to conform to the
	// structure:
	// /[language]/scaffolding/["instanced"|"static"]-[invocation]
	// ex:
	// "./go/scaffolding/instanced-http/main.go"
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	fs := filesystem.NewOsFilesystem(filepath.Join(cwd, "testdata", "testwrite"))

	root, done := Mktemp(t)
	defer done()

	// Write out a test implementation that will result in the InstancedHTTP
	// signature being detected.
	impl := `
package f

type F struct{}

func New() *F { return nil }
`
	err = os.WriteFile(filepath.Join(root, "f.go"), []byte(impl), os.ModePerm)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(filepath.Join(root, "go.mod"), []byte("module foo"), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// The output destination for the scaffolding
	out := filepath.Join(root, "out")

	// Write Scaffolding to
	err = Write(
		out,  // output directory
		root, // source code location
		"go", // Runtime
		"",   // optional invocation hint (http is the default)
		fs)   // The filesystem from which the scaffolding should be pulled
	if err != nil {
		t.Fatal(err)
	}

	// Assert there exists a main.go (from the testdata scaffolding filesystem).
	if _, err = os.Stat(filepath.Join(root, "out", "main.go")); err != nil {
		t.Fatal(err)
	}

	// Assert there exists a symbolic link to the source code
	fi, err := os.Lstat(filepath.Join(out, "f"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Skip("symlinks cannot be created on this host; see TestWrite_SymlinkFallback")
	}
	root, err = filepath.EvalSymlinks(root) // dereference any current symlinks
	if err != nil {
		t.Fatal(err)
	}
	target, err := filepath.EvalSymlinks(filepath.Join(out, "f"))
	if err != nil {
		t.Fatal(err)
	}
	if target != root {
		t.Fatalf("scaffolding symlink should be:\n%v\n But got target:\n%v", root, target)
	}

}

// TestWrite_SymlinkFallback ensures that the function source is copied to
// 'f' when the symlink cannot be created, as on Windows without Developer
// Mode, leaving out .func and the output directory.
func TestWrite_SymlinkFallback(t *testing.T) {
	symlink = func(string, string) error { return errors.New("symlink not permitted") }
	defer func() { symlink = os.Symlink }()

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	fs := filesystem.NewOsFilesystem(filepath.Join(cwd, "testdata", "testwrite"))

	root, done := Mktemp(t)
	defer done()

	impl := `
package f

type F struct{}

func New() *F { return nil }
`
	if err = os.WriteFile(filepath.Join(root, "f.go"), []byte(impl), 0644); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "go.mod"), []byte("module foo"), 0644); err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Join(root, ".func"), 0755); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(root, "out")
	if err = Write(out, root, "go", "", fs); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"f.go", "go.mod"} {
		if _, err = os.Stat(filepath.Join(out, "f", name)); err != nil {
			t.Fatalf("expected %v to be copied to f: %v", name, err)
		}
	}
	for _, name := range []string{".func", "out"} {
		if _, err = os.Stat(filepath.Join(out, "f", name)); !os.IsNotExist(err) {
			t.Fatalf("expected %v not to be copied to f, got err %v", name, err)
		}
	}
}

// TestWrite_ScaffoldingNotFound ensures that a typed error is returned
// when scaffolding is not found.
func TestWrite_ScaffoldingNotFound(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	fs := filesystem.NewOsFilesystem(filepath.Join(cwd, "testdata", "testnotfound"))

	root, done := Mktemp(t)
	defer done()

	impl := `
package f

type F struct{}

func New() *F { return nil }
`
	err = os.WriteFile(filepath.Join(root, "f.go"), []byte(impl), os.ModePerm)
	if err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(root, "out")

	err = Write(out, root, "go", "", fs)
	if err == nil {
		t.Fatal("did not receive expected error")
	}
	if !errors.Is(err, ErrScaffoldingNotFound) {
		t.Fatalf("error received was not ErrScaffoldingNotFound. %v", err)
	}
}

// TestNewScaffoldingError ensures that a scaffolding error wraps its
// underlying error such that callers can use errors.Is/As.
func TestNewScaffoldingError(t *testing.T) {

	// exampleError that would come from something scaffolding employs to
	// accomplish a task
	var ExampleError = errors.New("example error")

	err := ScaffoldingError{"some ExampleError", ExampleError}

	if !errors.Is(err, ExampleError) {
		t.Fatalf("type ScaffoldingError does not wrap errors.")
	}
	t.Logf("ok: %v", err)

}

func TestGoVersionToSemver(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"1.21", "v1.21"},
		{"1.25.0", "v1.25.0"},
		{"1.26.3", "v1.26.3"},
		{"1.25", "v1.25"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got := goVersionToSemver(tt.in)
			if got != tt.want {
				t.Errorf("goVersionToSemver(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestPatchGoMod_GoVersionSelection(t *testing.T) {
	tests := []struct {
		name        string
		scaffoldVer string
		funcVer     string
		wantVer     string
	}{
		{
			name:        "function lower than scaffolding keeps scaffolding version",
			scaffoldVer: "1.25.0",
			funcVer:     "1.21",
			wantVer:     "1.25.0",
		},
		{
			name:        "function higher than scaffolding updates to function version",
			scaffoldVer: "1.21",
			funcVer:     "1.25.0",
			wantVer:     "1.25.0",
		},
		{
			name:        "equal versions stays unchanged",
			scaffoldVer: "1.25.0",
			funcVer:     "1.25.0",
			wantVer:     "1.25.0",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, done := Mktemp(t)
			defer done()

			scaffoldMod := "module s\n\ngo " + tt.scaffoldVer + "\n\nrequire function v0.0.0\n\nreplace function => ./f\n"
			if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(scaffoldMod), 0644); err != nil {
				t.Fatal(err)
			}

			goDir := &modfile.Go{Version: tt.funcVer}
			if err := patchGoMod(dir, "mymod", goDir, nil); err != nil {
				t.Fatal(err)
			}

			data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
			if err != nil {
				t.Fatal(err)
			}
			f, err := modfile.Parse("go.mod", data, nil)
			if err != nil {
				t.Fatal(err)
			}
			if f.Go == nil || f.Go.Version != tt.wantVer {
				got := ""
				if f.Go != nil {
					got = f.Go.Version
				}
				t.Errorf("go version = %q, want %q", got, tt.wantVer)
			}
		})
	}
}

func TestPatchGoMod_NilGoDirective(t *testing.T) {
	dir, done := Mktemp(t)
	defer done()

	scaffoldMod := "module s\n\ngo 1.25.0\n\nrequire function v0.0.0\n\nreplace function => ./f\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(scaffoldMod), 0644); err != nil {
		t.Fatal(err)
	}

	if err := patchGoMod(dir, "mymod", nil, nil); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := modfile.Parse("go.mod", data, nil)
	if err != nil {
		t.Fatal(err)
	}
	if f.Go == nil || f.Go.Version != "1.25.0" {
		t.Errorf("go version should remain 1.25.0 when function has no go directive")
	}
}

// TestMergeGoSum ensures that the function's go.sum entries are appended
// to the scaffolding's go.sum during patching.
func TestMergeGoSum(t *testing.T) {
	src, done := Mktemp(t)
	defer done()
	out, doneOut := Mktemp(t)
	defer doneOut()

	funcGoSum := "git-private.localtest.me/foo.git v0.0.1 h1:abc123=\n" +
		"git-private.localtest.me/foo.git v0.0.1/go.mod h1:def456=\n"
	scaffoldGoSum := "github.com/rs/zerolog v1.32.0 h1:existing=\n"

	if err := os.WriteFile(filepath.Join(src, "go.sum"), []byte(funcGoSum), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "go.sum"), []byte(scaffoldGoSum), 0644); err != nil {
		t.Fatal(err)
	}

	if err := mergeGoSum(src, out); err != nil {
		t.Fatal(err)
	}

	merged, err := os.ReadFile(filepath.Join(out, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}

	result := string(merged)
	if !strings.Contains(result, "git-private.localtest.me/foo.git v0.0.1 h1:abc123=") {
		t.Fatal("merged go.sum should contain function's dependency checksum")
	}
	if !strings.Contains(result, "github.com/rs/zerolog v1.32.0 h1:existing=") {
		t.Fatal("merged go.sum should still contain scaffolding's original entries")
	}
}

// TestMergeGoSum_NoFunctionGoSum ensures that when the function has no
// go.sum file, mergeGoSum returns nil without error.
func TestMergeGoSum_NoFunctionGoSum(t *testing.T) {
	src, done := Mktemp(t)
	defer done()
	out, doneOut := Mktemp(t)
	defer doneOut()

	scaffoldGoSum := "github.com/rs/zerolog v1.32.0 h1:existing=\n"
	if err := os.WriteFile(filepath.Join(out, "go.sum"), []byte(scaffoldGoSum), 0644); err != nil {
		t.Fatal(err)
	}

	if err := mergeGoSum(src, out); err != nil {
		t.Fatalf("mergeGoSum should not error when function has no go.sum: %v", err)
	}

	// Scaffolding go.sum should remain unchanged
	data, err := os.ReadFile(filepath.Join(out, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != scaffoldGoSum {
		t.Fatalf("scaffolding go.sum should be unchanged, got: %q", string(data))
	}
}
