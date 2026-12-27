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
