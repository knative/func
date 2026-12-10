package buildpacks

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	pack "github.com/buildpacks/pack/pkg/client"
	"knative.dev/func/pkg/builders"
	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/scaffolding"
	. "knative.dev/func/pkg/testing"
)

// TestBuild_BuilderImageUntrusted ensures that only known builder images
// are to be considered trusted.
func TestBuild_BuilderImageUntrusted(t *testing.T) {
	var untrusted = []string{
		// Check prefixes that end in a slash
		"quay.io/bosonhack/",
		"gcr.io/paketo-buildpackshack/",
		// And those that don't
		"docker.io/paketobuildpackshack",
	}

	for _, builder := range untrusted {
		if TrustBuilder(builder) {
			t.Fatalf("expected pack builder image %v to be untrusted", builder)
		}
	}
}

// TestBuild_BuilderImageTrusted ensures that only known builder images
// are to be considered trusted.
func TestBuild_BuilderImageTrusted(t *testing.T) {
	for _, builder := range trustedBuilderImagePrefixes {
		if !TrustBuilder(builder) {
			t.Fatalf("expected pack builder image %v to be trusted", builder)
		}
	}
}

func TestBuild_BuilderImageTrustedLocalhost(t *testing.T) {
	for _, reg := range []string{
		"localhost",
		"localhost:5000",
		"127.0.0.1",
		"127.0.0.1:5000",
		"[::1]",
		"[::1]:5000"} {
		t.Run(reg, func(t *testing.T) {
			if !TrustBuilder(reg + "/project/builder:latest") {
				t.Errorf("expected to be trusted: %q", reg)
			}
		})
	}
}

// TestBuild_BuilderImageDefault ensures that a Function bing built which does not
// define a Builder Image will get the internally-defined default.
func TestBuild_BuilderImageDefault(t *testing.T) {
	var (
		i = &mockImpl{}
		b = NewBuilder(WithImpl(i))
		f = fn.Function{Runtime: "node"}
	)

	i.BuildFn = func(ctx context.Context, opts pack.BuildOptions) error {
		expected := DefaultBuilderImages["node"]
		if opts.Builder != expected {
			t.Fatalf("expected pack builder image '%v', got '%v'", expected, opts.Builder)
		}
		return nil
	}

	if err := b.Build(t.Context(), f, nil); err != nil {
		t.Fatal(err)
	}

}

// TestBuild_BuildpacksDefault ensures that, if there are default buildpacks
// defined in-code, but none defined on the function, the defaults will be
// used.
func TestBuild_BuildpacksDefault(t *testing.T) {
	root, done := Mktemp(t)
	defer done()

	var (
		i   = &mockImpl{}
		b   = NewBuilder(WithImpl(i))
		f   = fn.Function{Runtime: "go", Root: root, Registry: "example.com/alice"}
		err error
	)

	// Initialize the function to create proper source files
	if f, err = fn.New().Init(f); err != nil {
		t.Fatal(err)
	}

	i.BuildFn = func(ctx context.Context, opts pack.BuildOptions) error {
		expected := defaultBuildpacks["go"]
		if !reflect.DeepEqual(expected, opts.Buildpacks) {
			t.Fatalf("expected buildpacks '%v', got '%v'", expected, opts.Buildpacks)
		}
		// BP_GO_WORKDIR is read by the Linux go buildpack, so it must use
		// POSIX separators even when built from a Windows host.
		if got, want := opts.Env["BP_GO_WORKDIR"], ".func/build"; got != want {
			t.Fatalf("expected BP_GO_WORKDIR '%v', got '%v'", want, got)
		}
		return nil
	}

	if err := b.Build(t.Context(), f, nil); err != nil {
		t.Fatal(err)
	}

}

// TestBuild_BuilderImageConfigurable ensures that the builder will use the builder
// image defined on the given Function if provided.
func TestBuild_BuilderImageConfigurable(t *testing.T) {
	var (
		i = &mockImpl{} // mock underlying implementation
		b = NewBuilder( // Func Builder logic
			WithName(builders.Pack), WithImpl(i))
		f = fn.Function{ // Function with a builder image set
			Runtime: "node",
			Build: fn.BuildSpec{
				BuilderImages: map[string]string{
					builders.Pack: "example.com/user/builder-image",
				},
			},
		}
	)

	i.BuildFn = func(ctx context.Context, opts pack.BuildOptions) error {
		expected := "example.com/user/builder-image"
		if opts.Builder != expected {
			t.Fatalf("expected builder image for node to be '%v', got '%v'", expected, opts.Builder)
		}
		return nil
	}

	if err := b.Build(t.Context(), f, nil); err != nil {
		t.Fatal(err)
	}
}

// TestBuild_BuilderImageExcludePatterns verifies that all supported
// .funcignore pattern forms are correctly passed to pack's Exclude option.
func TestBuild_BuilderImageExcludePatterns(t *testing.T) {
	root, done := Mktemp(t)
	defer done()

	var (
		i   = &mockImpl{}
		b   = NewBuilder(WithName(builders.Pack), WithImpl(i))
		f   = fn.Function{Runtime: "go", Root: root, Registry: "example.com/alice"}
		err error
	)

	if f, err = fn.New().Init(f); err != nil {
		t.Fatal(err)
	}

	content := []byte("# comment stripped\nnotes.txt\n*.tmp\n/docs\ndist/\n")
	if err = os.WriteFile(filepath.Join(f.Root, ".funcignore"), content, 0644); err != nil {
		t.Fatal(err)
	}

	i.BuildFn = func(ctx context.Context, opts pack.BuildOptions) error {
		excludes := opts.ProjectDescriptor.Build.Exclude
		// 4 user patterns: notes.txt, *.tmp, /docs, dist/ (comment stripped)
		if len(excludes) != 4 {
			t.Fatalf("expected 4 exclusions, got %v: %v", len(excludes), excludes)
		}
		want := map[string]bool{"notes.txt": true, "*.tmp": true, "/docs": true, "dist/": true}
		for _, e := range excludes {
			if !want[e] {
				t.Errorf("unexpected exclusion: %q", e)
			}
		}
		// Verify comment was stripped
		for _, e := range excludes {
			if len(e) > 0 && e[0] == '#' {
				t.Errorf("comment line in excludes: %q", e)
			}
		}
		return nil
	}

	if err := b.Build(t.Context(), f, nil); err != nil {
		t.Fatal(err)
	}
}

// TestBuild_Envs ensures that build environment variables are interpolated and
// provided in Build Options
// TestBuild_SourceModes ensures every build first makes the source readable
// by the run user, so the image does not depend on the umask the source was
// created under. For Python it runs before the scaffolding is moved in place.
func TestBuild_SourceModes(t *testing.T) {
	tests := []struct {
		runtime string
		want    []string
	}{
		{"go", []string{"knative.dev/func/source-modes"}},
		{"node", []string{"knative.dev/func/source-modes"}},
		{"python", []string{"knative.dev/func/source-modes", "knative.dev/func/python-scaffolding"}},
	}
	for _, tt := range tests {
		t.Run(tt.runtime, func(t *testing.T) {
			root, done := Mktemp(t)
			defer done()

			var (
				i   = &mockImpl{}
				b   = NewBuilder(WithName(builders.Pack), WithImpl(i))
				f   = fn.Function{Runtime: tt.runtime, Root: root, Registry: "example.com/alice"}
				err error
			)
			if f, err = fn.New().Init(f); err != nil {
				t.Fatal(err)
			}

			i.BuildFn = func(ctx context.Context, opts pack.BuildOptions) error {
				var got []string
				for _, bp := range opts.ProjectDescriptor.Build.Pre.Buildpacks {
					got = append(got, bp.ID)
				}
				if !slices.Equal(got, tt.want) {
					t.Fatalf("expected pre-buildpacks %v, got %v", tt.want, got)
				}
				script := opts.ProjectDescriptor.Build.Pre.Buildpacks[0].Script.Inline
				if !strings.Contains(script, "chmod -R a+rX .") {
					t.Fatalf("source-modes script does not add read permissions:\n%v", script)
				}
				return nil
			}

			if err := b.Build(t.Context(), f, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBuild_Envs(t *testing.T) {
	t.Setenv("INTERPOLATE_ME", "interpolated")
	var (
		envName  = "NAME"
		envValue = "{{ env:INTERPOLATE_ME }}"
		f        = fn.Function{
			Runtime: "node",
			Build: fn.BuildSpec{
				BuildEnvs: []fn.Env{{Name: &envName, Value: &envValue}},
			},
		}
		i = &mockImpl{}
		b = NewBuilder(WithImpl(i))
	)
	i.BuildFn = func(ctx context.Context, opts pack.BuildOptions) error {
		for k, v := range opts.Env {
			if k == envName && v == "interpolated" {
				return nil // success!
			} else if k == envName && v == envValue {
				t.Fatal("build env was not interpolated")
			}
		}
		t.Fatal("build envs not added to builder options")
		return nil
	}
	if err := b.Build(t.Context(), f, nil); err != nil {
		t.Fatal(err)
	}
}

// TestBuild_MiddlewareLabel ensures that the middleware-version label is set
// on the build options for runtimes that support scaffolding.
func TestBuild_MiddlewareLabel(t *testing.T) {
	root, done := Mktemp(t)
	defer done()

	var (
		i = &mockImpl{}
		b = NewBuilder(WithImpl(i))
		f = fn.Function{
			Name:     "test-middleware-label",
			Root:     root,
			Runtime:  "go",
			Registry: "example.com/alice",
		}
		err error
	)

	// Initialize the function to create proper source files
	if f, err = fn.New().Init(f); err != nil {
		t.Fatal(err)
	}

	// Get expected middleware version
	expectedVersion, err := scaffolding.MiddlewareVersion(f.Root, f.Runtime, f.Invoke, fn.EmbeddedTemplatesFS)
	if err != nil {
		t.Fatalf("failed to get expected middleware version: %v", err)
	}
	if expectedVersion == "" {
		t.Fatal("expected middleware version to be non-empty for go runtime")
	}

	expectedLabel := fmt.Sprintf("%s=%s", fn.MiddlewareVersionLabelKey, expectedVersion)

	i.BuildFn = func(ctx context.Context, opts pack.BuildOptions) error {
		bpLabels, ok := opts.Env["BP_IMAGE_LABELS"]
		if !ok {
			t.Fatal("expected BP_IMAGE_LABELS to be set")
		}
		if bpLabels != expectedLabel {
			t.Fatalf("expected BP_IMAGE_LABELS to be %q, got: %q", expectedLabel, bpLabels)
		}
		t.Logf("BP_IMAGE_LABELS: %s", bpLabels)
		return nil
	}

	if err := b.Build(t.Context(), f, nil); err != nil {
		t.Fatal(err)
	}
}

// TestBuild_Errors confirms error scenarios.
func TestBuild_Errors(t *testing.T) {
	testCases := []struct {
		name, runtime, expectedErr string
	}{
		{name: "test runtime required error", expectedErr: "Pack requires the Function define a language runtime"},
		{
			name:        "test runtime not supported error",
			runtime:     "test-runtime-language",
			expectedErr: "Pack builder has no default builder image for the 'test-runtime-language' language runtime.  Please provide one.",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotErr := ErrRuntimeRequired{}.Error()
			if tc.runtime != "" {
				gotErr = ErrRuntimeNotSupported{Runtime: tc.runtime}.Error()
			}

			if tc.expectedErr != gotErr {
				t.Fatalf("Unexpected error want:\n%v\ngot:\n%v", tc.expectedErr, gotErr)
			}
		})
	}
}

// TestBuild_PlatformSingle ensures that when a single platform is specified,
// opts.Platform is set correctly on the pack BuildOptions.
func TestBuild_PlatformSingle(t *testing.T) {
	var (
		i = &mockImpl{}
		b = NewBuilder(WithImpl(i))
		f = fn.Function{Runtime: "node"}
	)

	i.BuildFn = func(ctx context.Context, opts pack.BuildOptions) error {
		expected := "linux/amd64"
		if opts.Platform != expected {
			t.Fatalf("expected platform '%v', got '%v'", expected, opts.Platform)
		}
		return nil
	}

	platforms := []fn.Platform{{OS: "linux", Architecture: "amd64"}}
	if err := b.Build(t.Context(), f, platforms); err != nil {
		t.Fatal(err)
	}
}

// TestBuild_PlatformMultiple ensures that specifying more than one platform
// returns an error.
func TestBuild_PlatformMultiple(t *testing.T) {
	var (
		i = &mockImpl{}
		b = NewBuilder(WithImpl(i))
		f = fn.Function{Runtime: "node"}
	)

	i.BuildFn = func(ctx context.Context, opts pack.BuildOptions) error {
		t.Fatal("build should not have been invoked")
		return nil
	}

	platforms := []fn.Platform{
		{OS: "linux", Architecture: "amd64"},
		{OS: "linux", Architecture: "arm64"},
	}
	err := b.Build(t.Context(), f, platforms)
	if err == nil {
		t.Fatal("expected an error but got nil")
	}
	expected := "the pack builder currently only supports specifying a single target platform"
	if err.Error() != expected {
		t.Fatalf("expected error %q, got %q", expected, err.Error())
	}
}

// TestBuild_PlatformNone ensures that passing no platforms still works
// and opts.Platform is empty.
func TestBuild_PlatformNone(t *testing.T) {
	var (
		i = &mockImpl{}
		b = NewBuilder(WithImpl(i))
		f = fn.Function{Runtime: "node"}
	)

	i.BuildFn = func(ctx context.Context, opts pack.BuildOptions) error {
		if opts.Platform != "" {
			t.Fatalf("expected empty platform, got '%v'", opts.Platform)
		}
		return nil
	}

	if err := b.Build(t.Context(), f, nil); err != nil {
		t.Fatal(err)
	}
}

type mockImpl struct {
	BuildFn func(context.Context, pack.BuildOptions) error
}

func (i mockImpl) Build(ctx context.Context, opts pack.BuildOptions) error {
	return i.BuildFn(ctx, opts)
}
