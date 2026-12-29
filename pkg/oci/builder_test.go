package oci

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/google/go-cmp/cmp"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/types"
	fn "knative.dev/func/pkg/functions"
	. "knative.dev/func/pkg/testing"
)

var TestPlatforms = []fn.Platform{{OS: "linux", Architecture: runtime.GOARCH}}

func copyDir(src, dst string) error {
	return filepath.Walk(src, func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			return err
		}

		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}

		target := filepath.Join(dst, rel)

		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(linkTarget, target)
		}

		if info.IsDir() {
			return os.MkdirAll(target, info.Mode())
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		return os.WriteFile(target, data, info.Mode())
	})
}

// TestBuilder_BuildGo ensures that, when given a Go Function, an OCI-compliant
// directory structure is created on .Build in the expected path.
func TestBuilder_BuildGo(t *testing.T) {
	root, done := Mktemp(t)
	defer done()

	client := fn.New(fn.WithVerbose(true))

	f, err := client.Init(fn.Function{Root: root, Runtime: "go"})
	if err != nil {
		t.Fatal(err)
	}

	scaffolder := NewScaffolder(true)
	builder := NewBuilder("", true)

	ctx := t.Context()
	if err := scaffolder.Scaffold(ctx, f, ""); err != nil {
		t.Fatal(err)
	}

	if err := builder.Build(ctx, f, TestPlatforms); err != nil {
		t.Fatal(err)
	}

	oci := filepath.Join(f.Root, fn.RunDataDir, fn.BuildDir, "oci")

	validateOCIStructure(oci, t) // validate OCI compliant
}

// TestBuilder_BuildPython ensures that, when given a Python Function, an
// OCI-compliant directory structure is created on .Build in the expected path.
func TestBuilder_BuildPython(t *testing.T) {
	testPython, _ := strconv.ParseBool(os.Getenv("FUNC_TEST_PYTHON"))
	if !testPython {
		// NOTE: language-specific tests will be integrated more wholistically
		// in our upcoming E2E test refactor
		t.Skip("Skipping test that requires special environment setup")
	}
	root, done := Mktemp(t)
	defer done()

	client := fn.New(fn.WithVerbose(true))

	f, err := client.Init(fn.Function{Root: root, Runtime: "python"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	scaffolder := NewScaffolder(true)
	builder := NewBuilder("", true)

	if err := scaffolder.Scaffold(ctx, f, ""); err != nil {
		t.Fatal(err)
	}
	if err := builder.Build(ctx, f, TestPlatforms); err != nil {
		t.Fatal(err)
	}

	oci := filepath.Join(f.Root, fn.RunDataDir, fn.BuildDir, "oci")

	validateOCIStructure(oci, t) // validate OCI compliant
}

// TestBuilder_Files ensures that static files are added to the container
// image as expected.  This includes template files, regular files and links.
func TestBuilder_Files(t *testing.T) {
	root, done := Mktemp(t)
	defer done()

	// Create a function with the default template
	f, err := fn.New().Init(fn.Function{Root: root, Runtime: "go"})
	if err != nil {
		t.Fatal(err)
	}

	// Add a regular file
	if err := os.WriteFile("a.txt", []byte("file a"), 0644); err != nil {
		t.Fatal(err)
	}

	// Links
	var link struct {
		Target     string
		Mode       fs.FileMode
		Executable bool
	}
	if runtime.GOOS != "windows" {
		// Default case: use symlinks
		link.Target = "a.txt"
		link.Mode = fs.ModeSymlink
		link.Executable = true

		if err := os.Symlink("a.txt", "a.lnk"); err != nil {
			t.Fatal(err)
		}
	} else {
		// Windows: create a copy
		if err := os.WriteFile("a.lnk", []byte("file a"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	// Scaffold first to copy certs and scaffolding files
	if err := NewScaffolder(true).Scaffold(t.Context(), f, ""); err != nil {
		t.Fatal(err)
	}

	if err := NewBuilder("", true).Build(t.Context(), f, TestPlatforms); err != nil {
		t.Fatal(err)
	}

	expected := []fileInfo{
		{Path: "/etc/pki/tls/certs/ca-certificates.crt"},
		{Path: "/etc/ssl/certs/ca-certificates.crt"},
		{Path: "/func", Type: fs.ModeDir},
		{Path: "/func/README.md"},
		{Path: "/func/a.lnk", Linkname: link.Target, Type: link.Mode, Executable: link.Executable},
		{Path: "/func/a.txt"},
		{Path: "/func/f", Executable: true},
		{Path: "/func/func.yaml"},
		{Path: "/func/function.go"},
		{Path: "/func/function_test.go"},
		{Path: "/func/go.mod"},
	}

	oci := filepath.Join(f.Root, fn.RunDataDir, fn.BuildDir, "oci")

	validateOCIFiles(oci, expected, t)
}

// ImageIndex represents the structure of an OCI Image Index.
type ImageIndex struct {
	SchemaVersion int `json:"schemaVersion"`
	Manifests     []struct {
		MediaType string `json:"mediaType"`
		Size      int64  `json:"size"`
		Digest    string `json:"digest"`
		Platform  struct {
			Architecture string `json:"architecture"`
			OS           string `json:"os"`
		} `json:"platform"`
	} `json:"manifests"`
}

// validateOCIStructue performs a cursory check that the given path exists and
// has the basics of an OCI compliant structure.
func validateOCIStructure(path string, t *testing.T) {
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("unable to stat output path. %v", path)
		return
	}

	ociLayoutFile := filepath.Join(path, "oci-layout")
	indexJSONFile := filepath.Join(path, "index.json")
	blobsDir := filepath.Join(path, "blobs")

	// Check if required files and directories exist
	if _, err := os.Stat(ociLayoutFile); os.IsNotExist(err) {
		t.Fatal("missing oci-layout file")
	}
	if _, err := os.Stat(indexJSONFile); os.IsNotExist(err) {
		t.Fatal("missing index.json file")
	}
	if _, err := os.Stat(blobsDir); os.IsNotExist(err) {
		t.Fatal("missing blobs directory")
	}

	// Load and validate index.json
	indexJSONData, err := os.ReadFile(indexJSONFile)
	if err != nil {
		t.Fatalf("failed to read index.json: %v", err)
	}

	var imageIndex ImageIndex
	err = json.Unmarshal(indexJSONData, &imageIndex)
	if err != nil {
		t.Fatalf("failed to parse index.json: %v", err)
	}

	if imageIndex.SchemaVersion != 2 {
		t.Fatalf("invalid schema version, expected 2, got %d", imageIndex.SchemaVersion)
	}

	if len(imageIndex.Manifests) < 1 {
		t.Fatal("no manifests")
	}
}

// validateOCIFiles ensures that the OCI image at path contains files with
// the given attributes.
func validateOCIFiles(path string, expected []fileInfo, t *testing.T) {
	// Load the Image Index
	bb, err := os.ReadFile(filepath.Join(path, "index.json"))
	if err != nil {
		t.Fatalf("failed to read index.json: %v", err)
	}
	var imageIndex ImageIndex
	if err = json.Unmarshal(bb, &imageIndex); err != nil {
		t.Fatalf("failed to parse index.json: %v", err)
	}

	// Load the first manifest
	digest := strings.TrimPrefix(imageIndex.Manifests[0].Digest, "sha256:")
	manifestFile := filepath.Join(path, "blobs", "sha256", digest)
	manifestFileData, err := os.ReadFile(manifestFile)
	if err != nil {
		t.Fatal(err)
	}
	mf := struct {
		Layers []struct {
			Digest string `json:"digest"`
		} `json:"layers"`
	}{}
	err = json.Unmarshal(manifestFileData, &mf)
	if err != nil {
		t.Fatal(err)
	}
	var files []fileInfo

	for _, layer := range mf.Layers {
		func() {
			digest = strings.TrimPrefix(layer.Digest, "sha256:")
			f, err := os.Open(filepath.Join(path, "blobs", "sha256", digest))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()

			gr, err := gzip.NewReader(f)
			if err != nil {
				t.Fatal(err)
			}
			defer gr.Close()

			tr := tar.NewReader(gr)
			for {
				hdr, err := tr.Next()
				if err != nil {
					if errors.Is(err, io.EOF) {
						break
					}
					t.Fatal(err)
				}
				files = append(files, fileInfo{
					Path:       hdr.Name,
					Type:       hdr.FileInfo().Mode() & fs.ModeType,
					Executable: (hdr.FileInfo().Mode()&0111 == 0111) && !hdr.FileInfo().IsDir(),
					Linkname:   hdr.Linkname,
				})
			}
		}()
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].Path < files[j].Path
	})

	if diff := cmp.Diff(expected, files); diff != "" {
		t.Error("files in oci differ from expectation (-want, +got):", diff)
	}
}

type fileInfo struct {
	Path       string
	Type       fs.FileMode
	Executable bool
	Linkname   string
}

// TestNewDataTarball_NormalizesModes ensures that the shared data layer
// (function source, static files and the /func directory itself) is written
// with portable permissions regardless of the on-disk modes.
//
// Regression test: the on-disk mode of the project directory and its files is
// copied verbatim into the image layer. Under a strict umask that yields a
// non-traversable /func, or files that are not world-readable, the resulting
// image fails under an arbitrary UID (e.g. OpenShift's restricted SCC) because
// a non-owner UID cannot traverse /func to reach /func/f (or read the files).
// Directories and executables must be 0755 and regular files 0644; symlinks are
// left untouched.
func TestNewDataTarball_NormalizesModes(t *testing.T) {
	root := t.TempDir()

	if err := os.WriteFile(filepath.Join(root, "func.yaml"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "run.sh"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "mod.py"), []byte("y\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	// Force a non-traversable project root, i.e. what the failure looks like.
	if err := os.Chmod(root, 0o750); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(root, 0o755) //nolint:errcheck // best effort for cleanup

	target := filepath.Join(t.TempDir(), "data.tar.gz")
	if err := newDataTarball(root, target, nil, false); err != nil {
		t.Fatal(err)
	}

	modes := map[string]int64{}
	f, err := os.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gr.Close()
	tr := tar.NewReader(gr)
	for {
		hdr, err := tr.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatal(err)
		}
		modes[hdr.Name] = hdr.Mode & int64(fs.ModePerm)
	}

	assertMode := func(name string, want int64) {
		t.Helper()
		got, ok := modes[name]
		if !ok {
			t.Fatalf("entry %q not found in tarball; entries: %v", name, modes)
		}
		if got != want {
			t.Errorf("entry %q has mode %#o, want %#o", name, got, want)
		}
	}

	assertMode("/func", 0o755)     // the project root must be traversable
	assertMode("/func/sub", 0o755) // subdirs too
	assertMode("/func/func.yaml", 0o644)
	assertMode("/func/sub/mod.py", 0o644)
	if runtime.GOOS != "windows" {
		// Windows has no executable bit, so os.Stat never reports one and the
		// file is normalized as a regular file.
		assertMode("/func/run.sh", 0o755) // executables keep the execute bit
	} else {
		assertMode("/func/run.sh", 0o644)
	}
}

// TestBuilder_StaticEnvs ensures that certain "static" environment variables
// comprising Function metadata are added to the config.
func TestBuilder_StaticEnvs(t *testing.T) {
	root, done := Mktemp(t)
	defer done()

	staticEnvs := []string{
		"FUNC_CREATED",
		"FUNC_VERSION",
	}

	f, err := fn.New().Init(fn.Function{Root: root, Runtime: "go"})
	if err != nil {
		t.Fatal(err)
	}

	// Scaffold first to copy certs and scaffolding files
	if err := NewScaffolder(true).Scaffold(t.Context(), f, ""); err != nil {
		t.Fatal(err)
	}

	if err := NewBuilder("", true).Build(t.Context(), f, TestPlatforms); err != nil {
		t.Fatal(err)
	}

	// Assert
	// Check if the OCI container defines at least one of the static
	// variables on each of the constituent containers.
	// ---
	// Get the images list (manifest descriptors) from the index
	ociPath := filepath.Join(f.Root, fn.RunDataDir, fn.BuildDir, "oci")
	data, err := os.ReadFile(filepath.Join(ociPath, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var index struct {
		Manifests []struct {
			Digest string `json:"digest"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatal(err)
	}
	for _, manifestDesc := range index.Manifests {

		// Dereference the manifest descriptor into the referenced image manifest
		manifestHash := strings.TrimPrefix(manifestDesc.Digest, "sha256:")
		data, err := os.ReadFile(filepath.Join(ociPath, "blobs", "sha256", manifestHash))
		if err != nil {
			t.Fatal(err)
		}
		var manifest struct {
			Config struct {
				Digest string `json:"digest"`
			} `json:"config"`
		}
		if err := json.Unmarshal(data, &manifest); err != nil {
			t.Fatal(err)
		}

		// From the image manifest get the image's config.json
		configHash := strings.TrimPrefix(manifest.Config.Digest, "sha256:")
		data, err = os.ReadFile(filepath.Join(ociPath, "blobs", "sha256", configHash))
		if err != nil {
			t.Fatal(err)
		}
		var config struct {
			Config struct {
				Env []string `json:"Env"`
			} `json:"config"`
		}
		if err := json.Unmarshal(data, &config); err != nil {
			panic(err)
		}

		containsEnv := func(ss []string, name string) bool {
			for _, s := range ss {
				if strings.HasPrefix(s, name) {
					return true
				}
			}
			return false
		}

		for _, expected := range staticEnvs {
			t.Logf("checking for %q in slice %v", expected, config.Config.Env)
			if containsEnv(config.Config.Env, expected) {
				continue // to check the rest
			}
			t.Fatalf("static env %q not found in resultant container", expected)
		}
	}
}

// -----------  Mock Language Builder Impl ------

// TestLanguageBuilder is the language-specific builder implementation used by the
// OCI builder for each language, and can be overridden for testing
type TestLanguageBuilder struct {
	BaseInvoked bool
	BaseFn      func(customImage string) string

	WriteSharedInvoked bool
	WriteSharedFn      func(buildJob) ([]imageLayer, error)

	WritePlatformInvoked bool
	WritePlatformFn      func(buildJob, v1.Platform) ([]imageLayer, error)

	ConfigureInvoked bool
	ConfigureFn      func(buildJob, v1.Platform, v1.ConfigFile) (v1.ConfigFile, error)
}

func NewTestLanguageBuilder() *TestLanguageBuilder {
	return &TestLanguageBuilder{
		BaseFn:          func(customImage string) string { return "" },
		WriteSharedFn:   func(buildJob) ([]imageLayer, error) { return []imageLayer{}, nil },
		WritePlatformFn: func(buildJob, v1.Platform) ([]imageLayer, error) { return []imageLayer{}, nil },
		ConfigureFn: func(buildJob, v1.Platform, v1.ConfigFile) (v1.ConfigFile, error) {
			return v1.ConfigFile{}, nil
		},
	}
}

func (l *TestLanguageBuilder) Base(customImage string) string {
	l.BaseInvoked = true
	return l.BaseFn(customImage)
}

func (l *TestLanguageBuilder) WriteShared(job buildJob) ([]imageLayer, error) {
	l.WriteSharedInvoked = true
	return l.WriteSharedFn(job)
}

func (l *TestLanguageBuilder) WritePlatform(job buildJob, p v1.Platform) ([]imageLayer, error) {
	l.WritePlatformInvoked = true
	return l.WritePlatformFn(job, p)
}

func (l *TestLanguageBuilder) Configure(job buildJob, p v1.Platform, c v1.ConfigFile) (v1.ConfigFile, error) {
	l.ConfigureInvoked = true
	return l.ConfigureFn(job, p, c)
}

// Test_newDataTarball_funcIgnore ensures that directories listed in
// .funcignore are excluded from the data tarball, even if they contain
// absolute symlinks that would otherwise cause an error.
func Test_newDataTarball_funcIgnore(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink tests not supported on windows")
	}

	root := t.TempDir()

	// Create a normal file
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}

	// Create a directory with an absolute symlink (like .jj would have)
	jjDir := filepath.Join(root, ".jj")
	if err := os.MkdirAll(filepath.Join(jjDir, "repo"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/var/absolute/target", filepath.Join(jjDir, "repo", "config-id")); err != nil {
		t.Fatal(err)
	}

	// Without funcignore, the build should fail due to absolute symlink
	target := filepath.Join(root, "test-fail.tar.gz")
	err := newDataTarball(root, target, nil, false)
	if err == nil {
		t.Fatal("expected error for absolute symlink without funcignore")
	}

	// With /.jj in the ignored list (as read from .funcignore), it should succeed
	ignored := []string{"/.jj"}

	target = filepath.Join(root, "test-pass.tar.gz")
	if err := newDataTarball(root, target, ignored, false); err != nil {
		t.Fatal(err)
	}

	// Verify a.txt is in the tarball but .jj is not
	f, err := os.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	gr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	foundA := false
	for {
		hdr, err := tr.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatal(err)
		}
		if hdr.Name == "/func/a.txt" {
			foundA = true
		}
		if strings.Contains(hdr.Name, ".jj") {
			t.Fatalf(".jj should be excluded but found: %v", hdr.Name)
		}
	}
	if !foundA {
		t.Fatal("a.txt not found in tarball")
	}
}

// tarbállContains returns the set of paths found in the gzipped tarball.
func tarballContents(t *testing.T, path string) map[string]bool {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gr.Close()
	entries := map[string]bool{}
	tr := tar.NewReader(gr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		entries[hdr.Name] = true
	}
	return entries
}

// Test_newDataTarball_funcIgnorePatterns verifies that all supported
// .funcignore pattern forms correctly exclude files from the OCI tarball.
func Test_newDataTarball_funcIgnorePatterns(t *testing.T) {
	root := t.TempDir()

	// Excluded by default, without a user pattern.
	if err := os.WriteFile(filepath.Join(root, ".env"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	// basename pattern
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("notes"), 0644); err != nil {
		t.Fatal(err)
	}
	// glob pattern — at root and in subdir
	if err := os.WriteFile(filepath.Join(root, "cache.tmp"), []byte("tmp"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "subdir"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "subdir", "build.tmp"), []byte("tmp"), 0644); err != nil {
		t.Fatal(err)
	}
	// trailing slash pattern
	if err := os.MkdirAll(filepath.Join(root, "dist"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dist", "output.bin"), []byte("bin"), 0644); err != nil {
		t.Fatal(err)
	}
	// root-relative pattern
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "design.md"), []byte("docs"), 0644); err != nil {
		t.Fatal(err)
	}
	// tracked file that must remain
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main"), 0644); err != nil {
		t.Fatal(err)
	}

	patterns := []string{
		"notes.txt", // basename
		"*.tmp",     // glob
		"dist/",     // trailing slash
		"/docs",     // root-relative
	}

	target := filepath.Join(t.TempDir(), "test.tar.gz")
	if err := newDataTarball(root, target, patterns, false); err != nil {
		t.Fatal(err)
	}

	entries := tarballContents(t, target)

	// Should be present
	if !entries["/func/main.go"] {
		t.Error("main.go should be in tarball")
	}
	if !entries["/func/subdir"] {
		t.Error("subdir/ should be in tarball")
	}

	// Should be excluded
	for _, excluded := range []string{
		"/func/.env",
		"/func/notes.txt",
		"/func/cache.tmp",
		"/func/subdir/build.tmp",
		"/func/dist/output.bin",
		"/func/docs/design.md",
	} {
		if entries[excluded] {
			t.Errorf("%v should be excluded from tarball", excluded)
		}
	}
}

// Test_newDataTarball_funcIgnoreComments verifies comment lines in
// .funcignore are not treated as patterns by the OCI builder.
func Test_newDataTarball_funcIgnoreComments(t *testing.T) {
	root := t.TempDir()

	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("notes"), 0644); err != nil {
		t.Fatal(err)
	}

	// Comment line — notes.txt should remain in tarball
	_ = os.WriteFile(filepath.Join(root, ".funcignore"), []byte("# notes.txt\n"), 0644)
	patterns := fn.ParseFuncIgnore(root)

	target := filepath.Join(t.TempDir(), "test.tar.gz")
	if err := newDataTarball(root, target, patterns, false); err != nil {
		t.Fatal(err)
	}

	entries := tarballContents(t, target)
	if !entries["/func/notes.txt"] {
		t.Error("notes.txt should be in tarball — comment line should not be treated as pattern")
	}
}

// Test_validatedLinkTarget ensures that the function disallows
// links which are absolute or refer to targets outside the given root, in
// addition to the basic job of returning the value of reading the link.
func Test_validatedLinkTarget(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "test-links")
	err := copyDir("testdata/test-links", root)

	if err != nil {
		t.Fatalf("failed to copy test data: %v", err)
	}
	err = os.Symlink("/var/example/absolute/link", filepath.Join(root, "absoluteLink"))
	if err != nil && !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}
	err = os.Symlink("c://some/absolute/path", filepath.Join(root, "absoluteLinkWindows"))
	if err != nil && !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}

	// Windows-specific absolute link and link target values:
	absoluteLink := "absoluteLink"
	linkTarget := "./a.txt"
	if runtime.GOOS == "windows" {
		absoluteLink = "absoluteLinkWindows"
		linkTarget = ".\\a.txt"
	}

	tests := []struct {
		path   string // path of the file within test project root
		valid  bool   // If it should be considered valid
		target string // optional test of the returned value (target)
		name   string // descriptive name of the test
	}{
		{absoluteLink, false, "", "disallow absolute-path links on linux"},
		{"a.lnk", true, linkTarget, "spot-check link target"},
		{"a.lnk", true, "", "links to files within the root are allowed"},
		{"...validName.lnk", true, "", "allow links with target of dot prefixed names"},
		{"linkToRoot", true, "", "allow links to the project root"},
		{"b/linkToRoot", true, "", "allow links to the project root from within subdir"},
		{"b/linkToCurrentDir", true, "", "allow links to a subdirectory within the project"},
		{"b/linkToRootsParent", false, "", "disallow links to the project's immediate parent"},
		{"b/linkOutsideRootsParent", false, "", "disallow links outside project root and its parent"},
		{"b/c/linkToParent", true, "", " allow links up, but within project"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(root, tt.path)
			target, err := validatedLinkTarget(root, path)

			if err == nil != tt.valid {
				t.Fatalf("expected validity '%v', got '%v'", tt.valid, err)
			}
			if tt.target != "" && target != tt.target {
				t.Fatalf("expected target %q, got %q", tt.target, target)
			}
		})
	}

}

// TestNewDataTarball_LinkTargetUsesSlashes ensures a relative link is written
// with a forward-slash target, which is what the Linux image expects, even
// when the host reports it with backslashes (Windows).
func TestNewDataTarball_LinkTargetUsesSlashes(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "shared"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "shared", "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("shared", "a.txt"), filepath.Join(root, "a.lnk")); err != nil {
		t.Skipf("cannot create symlinks: %v", err)
	}

	target := filepath.Join(t.TempDir(), "data.tar.gz")
	if err := newDataTarball(root, target, nil, false); err != nil {
		t.Fatal(err)
	}

	file, err := os.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			t.Fatal("link not found in the data layer")
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Name == "/func/a.lnk" {
			if hdr.Linkname != "shared/a.txt" {
				t.Fatalf("link target = %q, want %q", hdr.Linkname, "shared/a.txt")
			}
			return
		}
	}
}

// TestValidatedLinkTarget_RootedTarget ensures a link to an absolute POSIX
// path is rejected on every platform. On Windows the target reads back as
// \etc\passwd, which filepath.IsAbs does not report as absolute.
func TestValidatedLinkTarget_RootedTarget(t *testing.T) {
	root := t.TempDir()
	link := filepath.Join(root, "passwd.lnk")
	if err := os.Symlink("/etc/passwd", link); err != nil {
		t.Skipf("cannot create symlinks: %v", err)
	}
	if tgt, err := validatedLinkTarget(root, link); err == nil {
		t.Fatalf("expected an error for a rooted link target, got target %q", tgt)
	}
}

// interruptedLayer is a layer whose first download breaks off halfway.
type interruptedLayer struct {
	v1.Layer
	downloads int
}

func (l *interruptedLayer) Compressed() (io.ReadCloser, error) {
	l.downloads++
	r, err := l.Layer.Compressed()
	if err != nil || l.downloads > 1 {
		return r, err
	}
	size, err := l.Size()
	if err != nil {
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{io.MultiReader(io.LimitReader(r, size/2), iotest.ErrReader(io.ErrUnexpectedEOF)), r}, nil
}

// TestWriteBaseLayer_InterruptedDownload ensures that a base layer whose
// download broke off does not end up in an image. The next build downloads it
// again, and the one after that uses the cache. A partial layer that an older
// version left in the cache is replaced as well.
func TestWriteBaseLayer_InterruptedDownload(t *testing.T) {
	complete, err := random.Layer(4096, types.OCILayer)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := complete.Digest()
	if err != nil {
		t.Fatal(err)
	}
	layer := &interruptedLayer{Layer: complete}
	job := buildJob{function: fn.Function{Root: t.TempDir()}}
	cached := filepath.Join(job.cacheDir(), digest.Hex)

	build := func() error {
		if err := setup(job); err != nil {
			t.Fatal(err)
		}
		return writeBaseLayer(job, layer)
	}
	checkBuild := func(name string, downloads int) {
		t.Helper()
		if err := build(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		f, err := os.Open(filepath.Join(job.blobsDir(), digest.Hex))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		got, _, err := v1.SHA256(f)
		if err != nil {
			t.Fatal(err)
		}
		if got != digest {
			t.Errorf("%s: layer in the image has digest %v, want %v", name, got, digest)
		}
		if layer.downloads != downloads {
			t.Errorf("%s: got %d downloads so far, want %d", name, layer.downloads, downloads)
		}
	}

	if err := build(); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("interrupted build: got error %v, want %v", err, io.ErrUnexpectedEOF)
	}
	if _, err := os.Stat(cached); !os.IsNotExist(err) {
		t.Errorf("the interrupted download is in the cache (stat error: %v)", err)
	}
	checkBuild("build after the interruption", 2)
	checkBuild("build with the layer in the cache", 2)

	if err := os.Truncate(cached, 100); err != nil {
		t.Fatal(err)
	}
	checkBuild("build with a partial layer in the cache", 3)
	checkBuild("build after the repair", 3)
}
