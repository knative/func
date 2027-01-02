package tar_test

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	tarutil "knative.dev/func/pkg/tar"
)

type entry struct {
	name, link, body string
	typ              byte
}

func archive(t *testing.T, entries ...entry) io.Reader {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, e := range entries {
		if err := w.WriteHeader(&tar.Header{Name: e.name, Linkname: e.link, Typeflag: e.typ, Mode: 0755, Size: int64(len(e.body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}

// TestExtract_SymlinkChainEscape ensures a file can not be written outside
// destDir through symlinks extracted before it. Each link passes the
// lexical checks on its own: "a/b" -> ".." stays in destDir, and so does
// "a/b/c" -> ".." when read as text, but created through "a/b" it lands in
// destDir and points at its parent.
func TestExtract_SymlinkChainEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	base := t.TempDir()
	dest := filepath.Join(base, "dest")
	if err := os.Mkdir(dest, 0755); err != nil {
		t.Fatal(err)
	}

	err := tarutil.Extract(archive(t,
		entry{name: "a/", typ: tar.TypeDir},
		entry{name: "a/b", link: "..", typ: tar.TypeSymlink},
		entry{name: "a/b/c", link: "..", typ: tar.TypeSymlink},
		entry{name: "a/b/c/escaped.txt", body: "outside", typ: tar.TypeReg},
	), dest)
	if err == nil {
		t.Error("expected an error for a file written through an escaping symlink")
	}
	if _, err := os.Lstat(filepath.Join(base, "escaped.txt")); !os.IsNotExist(err) {
		t.Fatalf("a file was written outside the dest dir: %v", err)
	}
}

// TestExtract_SymlinkInside ensures entries may still be created through a
// symlink which stays inside destDir.
func TestExtract_SymlinkInside(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	dest := t.TempDir()

	err := tarutil.Extract(archive(t,
		entry{name: "real/", typ: tar.TypeDir},
		entry{name: "link", link: "real", typ: tar.TypeSymlink},
		entry{name: "link/f.txt", body: "inside", typ: tar.TypeReg},
	), dest)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dest, "real", "f.txt"))
	if err != nil || string(b) != "inside" {
		t.Fatalf("expected real/f.txt with %q, got %q, %v", "inside", b, err)
	}
}

// onFirstRead calls f before the first read from r.
type onFirstRead struct {
	r io.Reader
	f func()
}

func (o *onFirstRead) Read(p []byte) (int, error) {
	if o.f != nil {
		o.f()
		o.f = nil
	}
	return o.r.Read(p)
}

// TestExtract_CreatesThroughRoot ensures each way Extract creates something
// (parent directory, file, directory, symlink) goes through the os.Root on
// destDir.
//
// An archive alone can not tell them apart: the parent is ensured first, so
// an escaping symlink is refused there and the other three are not reached.
// Here destDir is moved away once Extract has opened it, and an empty
// directory takes its place. The os.Root follows the directory it opened,
// while a create by path ends up in the new one.
func TestExtract_CreatesThroughRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("an open directory can not be moved on Windows")
	}
	tests := []struct {
		name  string
		entry entry
		want  string
		typ   os.FileMode
	}{
		{"parent directory", entry{name: "parent/f.txt", typ: tar.TypeReg}, "parent", os.ModeDir},
		{"file", entry{name: "f.txt", typ: tar.TypeReg}, "f.txt", 0},
		{"directory", entry{name: "dir/", typ: tar.TypeDir}, "dir", os.ModeDir},
		{"symlink", entry{name: "link", link: "f.txt", typ: tar.TypeSymlink}, "link", os.ModeSymlink},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := t.TempDir()
			dest := filepath.Join(base, "dest")
			moved := filepath.Join(base, "moved")
			if err := os.Mkdir(dest, 0755); err != nil {
				t.Fatal(err)
			}
			input := &onFirstRead{r: archive(t, tt.entry), f: func() {
				if err := os.Rename(dest, moved); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(dest, 0755); err != nil {
					t.Fatal(err)
				}
			}}

			if err := tarutil.Extract(input, dest); err != nil {
				t.Errorf("unexpected error: %v", err)
			}

			des, err := os.ReadDir(dest)
			if err != nil {
				t.Fatal(err)
			}
			if len(des) != 0 {
				t.Errorf("%q was created by path, not through the os.Root", des[0].Name())
			}
			fi, err := os.Lstat(filepath.Join(moved, tt.want))
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Type() != tt.typ {
				t.Errorf("expected type %v, got %v", tt.typ, fi.Mode().Type())
			}
		})
	}
}
