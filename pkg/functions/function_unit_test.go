package functions_test

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v2"
	fn "knative.dev/func/pkg/functions"
	fnlabels "knative.dev/func/pkg/k8s/labels"
	"knative.dev/pkg/ptr"

	. "knative.dev/func/pkg/testing"
)

// TestFunction_Validate ensures that we are permissive on what we accept and
// strict on what we emit.  This takes the form of not validating a function
// on instantiation, but rather on write.  A function is expected to be in a
// partial, even invalid state on disk; mostly due to the possibility of manual
// editing of the func.yaml.  Writing, however, should always to write a
// function in a known valid state.
func TestFunction_Validate(t *testing.T) {
	root, cleanup := Mktemp(t)
	t.Cleanup(cleanup)

	var f fn.Function
	var err error

	// Loading a nonexistent (new) function should not fail
	// I.e. it will not run .Validate, or it would error that the function at
	// root has no language or name.
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}

	// Attempting to write the function will fail as being invalid
	invalidEnv := "*invalid"
	f.Build.BuildEnvs = []fn.Env{{Name: &invalidEnv}}
	if err = f.Write(); err == nil {
		t.Fatalf("expected error writing an incomplete (invalid) function")
	}

	// Write the invalid Function
	//
	// Write this intentionally invalid function to disk.
	// NOTE: this depends on an implementation detail of the package: the yaml
	// serialization of the Function struct to a known filename. This is why this
	// test belongs here in the same package as the implementation rather than in
	// package functions_test which treats the function package as an opaque-box.
	path := filepath.Join(root, fn.FunctionFile)
	bb, err := yaml.Marshal(&f)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, bb, os.ModePerm); err != nil {
		t.Fatal(err)
	}

	// Loading the invalid function should not fail, but validation should.
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if err = f.Validate(); err == nil { // axiom check; not strictly part of this test
		t.Fatal("did not receive an error validating a known-invlaid (incomplete) function")
	}

	// Remove the invalid structures... write should complete without error.
	f.Build.BuildEnvs = []fn.Env{}
	if err = f.Write(); err != nil {
		t.Fatal(err)
	}
	if f, err = fn.NewFunction(root); err != nil {
		t.Fatal(err)
	}
	if err = f.Validate(); err != nil {
		t.Fatal(err)
	}

}

// TestFunction_ValidateScaleEffectiveDeployer ensures Validate checks scale
// against the effective deployer -- the intent (f.Deployer) when set, otherwise
// the last-deployed deployer (f.Deploy.Deployer). A function last deployed as
// keda but with an empty intent (e.g. a flag-less redeploy reaching Validate
// off the CLI path) must still be checked by keda's scale rules.
func TestFunction_ValidateScaleEffectiveDeployer(t *testing.T) {
	// The keda-only rule: scale.max: 0 is not a valid HPA maxReplicas.
	const kedaMaxRule = "must be >= 1 when deployer is keda"

	tests := []struct {
		name           string
		intent         string // f.Deployer
		observed       string // f.Deploy.Deployer
		wantKedaMaxErr bool
	}{
		{"intent empty, observed keda -> keda rule applies", "", "keda", true},
		{"intent keda, observed empty -> keda rule applies", "keda", "", true},
		{"intent empty, observed knative -> keda rule skipped", "", "knative", false},
		{"intent empty, observed empty -> defaults knative, skipped", "", "", false},
		{"intent raw overrides observed keda -> keda rule skipped", "raw", "keda", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, cleanup := Mktemp(t)
			t.Cleanup(cleanup)

			f, err := fn.NewFunction(root)
			if err != nil {
				t.Fatal(err)
			}
			f.Runtime = "go"
			f.Name = "testfn"
			f.Deployer = tt.intent
			f.Deploy.Deployer = tt.observed
			f.Scale = &fn.ScaleOptions{Max: ptr.Int64(0)}

			// Validate bundles all errors; isolate the keda scale rule by
			// substring rather than asserting the overall error is nil.
			var errStr string
			if err := f.Validate(); err != nil {
				errStr = err.Error()
			}
			got := strings.Contains(errStr, kedaMaxRule)
			if got != tt.wantKedaMaxErr {
				t.Errorf("keda max rule applied = %v, want %v (error: %q)", got, tt.wantKedaMaxErr, errStr)
			}
		})
	}
}

func TestFunction_ImageWithDigest(t *testing.T) {
	type fields struct {
		Image       string
		ImageDigest string
	}
	tests := []struct {
		name   string
		fields fields
		want   string
	}{
		{
			name:   "Full path with port",
			fields: fields{Image: "image-registry.openshift-image-registry.svc.cluster.local:50000/default/bar", ImageDigest: "42"},
			want:   "image-registry.openshift-image-registry.svc.cluster.local:50000/default/bar@42",
		},
		{
			name:   "Path with namespace",
			fields: fields{Image: "johndoe/bar", ImageDigest: "42"},
			want:   "johndoe/bar@42",
		},
		{
			name:   "Just image name",
			fields: fields{Image: "bar:latest", ImageDigest: "42"},
			want:   "bar@42",
		},
		{
			name:   "Full path with port and SHA256 Digest",
			fields: fields{Image: "image-registry.openshift-image-registry.svc.cluster.local:50000/default/bar@sha256:42", ImageDigest: "sha256:42"},
			want:   "image-registry.openshift-image-registry.svc.cluster.local:50000/default/bar@sha256:42",
		},
		{
			name:   "Full path with port and SHA256 Digest with empty ImageDigest",
			fields: fields{Image: "image-registry.openshift-image-registry.svc.cluster.local:50000/default/bar@sha256:42", ImageDigest: ""},
			want:   "image-registry.openshift-image-registry.svc.cluster.local:50000/default/bar@sha256:42",
		},
		{
			name:   "Empty image with digest",
			fields: fields{Image: "", ImageDigest: "sha256:42"},
			want:   "",
		},
	}
	//TODO: gauron99 - this is gonna need to be changed (probably) because:
	// 1: imageDigest now doesn't have a dedicated structure member (resolved?)
	// 2: is still fetched after pushing the Function (which is a temporary fix -- it really should be during build)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := fn.Function{
				Build: fn.BuildSpec{
					Image: tt.fields.Image,
				},
			}
			if got := f.ImageNameWithDigest(tt.fields.ImageDigest); got != tt.want {
				t.Errorf("ImageNameWithDigest(tt.fields.ImageDigest) = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestFunction_ImageName ensures that the full image name is
// returned for a Function, based on the Function's Registry and Name,
// including utilizing the DefaultRegistry if the Function's defined
// registry is a single token (just the namespace).
func TestFunction_ImageName(t *testing.T) {
	var (
		f   fn.Function
		got string
		err error
	)
	tests := []struct {
		name          string
		registry      string
		funcName      string
		expectedImage string
		expectError   bool
	}{
		{"short-name", "alice", "myfunc", fn.DefaultRegistry + "/alice/myfunc:latest", false},
		{"short-name-trailing-slash", "alice/", "myfunc", fn.DefaultRegistry + "/alice/myfunc:latest", false},
		{"full-name-quay-io", "quay.io/alice", "myfunc", "quay.io/alice/myfunc:latest", false},
		{"full-name-docker-io", "docker.io/alice", "myfunc", fn.DefaultRegistry + "/alice/myfunc:latest", false},
		{"full-name-with-sub-path", "docker.io/alice/sub", "myfunc", fn.DefaultRegistry + "/alice/sub/myfunc:latest", false},
		{"localhost-direct", "localhost:5000", "myfunc", "localhost:5000/myfunc:latest", false},
		{"full-name-with-sub-sub-path", "us-central1-docker.pkg.dev/my-gcpproject/team/user", "myfunc", "us-central1-docker.pkg.dev/my-gcpproject/team/user/myfunc:latest", false},
		{"missing-func-name", "alice", "", "", true},
		{"missing-registry", "", "myfunc", "", true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f = fn.Function{Registry: test.registry, Name: test.funcName}
			got, err = f.ImageName()
			if test.expectError && err == nil {
				t.Errorf("registry '%v' and name '%v' did not yield the expected error",
					test.registry, test.funcName)
			}
			if !test.expectError && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
			if got != test.expectedImage {
				t.Errorf("expected registry '%v' name '%v' to yield image '%v', got '%v'",
					test.registry, test.funcName, test.expectedImage, got)
			}
		})
	}
}

func Test_LabelsMap(t *testing.T) {
	key1 := "key1"
	key2 := "key2"
	value1 := "value1"
	value2 := "value2"

	t.Setenv("BAD_EXAMPLE", ":invalid")
	valueLocalEnvIncorrect4 := "{{env:BAD_EXAMPLE}}"

	t.Setenv("GOOD_EXAMPLE", "valid")
	valueLocalEnv4 := "{{env:GOOD_EXAMPLE}}"

	tests := []struct {
		name        string
		labels      []fn.Label
		expectErr   bool
		expectedMap map[string]string
	}{
		{
			name: "invalid Labels should return err",
			labels: []fn.Label{
				{
					Value: &value1,
				},
			},
			expectErr: true,
		},
		{
			name: "with valid env var",
			labels: []fn.Label{
				{
					Key:   &key1,
					Value: &valueLocalEnv4,
				},
			},
			expectErr: false,
			expectedMap: map[string]string{
				key1: "valid",
			},
		},
		{
			name: "with invalid env var",
			labels: []fn.Label{
				{
					Key:   &key1,
					Value: &valueLocalEnvIncorrect4,
				},
			},
			expectErr: true,
		},
		{
			name: "empty labels allowed. returns default labels",
			labels: []fn.Label{
				{
					Key: &key1,
				},
			},
			expectErr: false,
			expectedMap: map[string]string{
				key1: "",
			},
		},
		{
			name: "full set of labels",
			labels: []fn.Label{
				{
					Key:   &key1,
					Value: &value1,
				},
				{
					Key:   &key2,
					Value: &value2,
				},
			},
			expectErr: false,
			expectedMap: map[string]string{
				key1: value1,
				key2: value2,
			},
		},
		{
			name: "duplicate label keys in user labels should return error",
			labels: []fn.Label{
				{
					Key:   &key1,
					Value: &value1,
				},
				{
					Key:   &key1,
					Value: &value2,
				},
			},
			expectErr: true,
		},
		{
			name: "user label with reserved key function.knative.dev/name should return error",
			labels: []fn.Label{
				{
					Key:   ptr.String(fnlabels.FunctionNameKey),
					Value: &value1,
				},
			},
			expectErr: true,
		},
		{
			name: "user label with reserved key function.knative.dev/runtime should return error",
			labels: []fn.Label{
				{
					Key:   ptr.String(fnlabels.FunctionRuntimeKey),
					Value: &value1,
				},
			},
			expectErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := fn.Function{
				Name:    "some-function",
				Runtime: "golang",
				Deploy:  fn.DeploySpec{Labels: tt.labels},
			}
			got, err := f.LabelsMap()

			if tt.expectErr {
				if err == nil {
					t.Error("expected error but didn't get an error from LabelsMap")
				}
			} else {
				if err != nil {
					t.Errorf("got unexpected err: %s", err)
				}
			}
			if err == nil {
				defaultLabels := expectedDefaultLabels(f)
				for k, v := range defaultLabels {
					tt.expectedMap[k] = v
				}
				if res := reflect.DeepEqual(got, tt.expectedMap); !res {
					t.Errorf("mismatch in actual and expected labels return. actual: %#v, expected: %#v", got, tt.expectedMap)
				}
			}
		})
	}
}

func expectedDefaultLabels(f fn.Function) map[string]string {
	return map[string]string{
		fnlabels.FunctionNameKey:    f.Name,
		fnlabels.FunctionRuntimeKey: f.Runtime,
	}
}

// TestWarnIfLegacyS2IScaffolding ensures the warning is emitted only when a
// func-generated legacy .s2i/bin/assemble file is present at the function root
// for a scaffolded runtime (go/python).
func Test_WarnIfLegacyS2IScaffolding(t *testing.T) {
	tests := []struct {
		name        string
		runtime     string
		createFile  bool
		wantWarning bool
	}{
		{
			name:        "scaffolded runtime with legacy assemble warns",
			runtime:     "go",
			createFile:  true,
			wantWarning: true,
		},
		{
			name:        "non-scaffolded runtime with .s2i/bin/assemble does not warn",
			runtime:     "node",
			createFile:  true,
			wantWarning: false,
		},
		{
			name:        "scaffolded runtime without legacy assemble does not warn",
			runtime:     "go",
			createFile:  false,
			wantWarning: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, cleanup := Mktemp(t)
			t.Cleanup(cleanup)

			if tt.createFile {
				binDir := filepath.Join(root, ".s2i", "bin")
				if err := os.MkdirAll(binDir, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(binDir, "assemble"), []byte("#!/bin/bash"), 0700); err != nil {
					t.Fatal(err)
				}
			}

			f := fn.Function{Root: root, Runtime: tt.runtime}
			var buf bytes.Buffer
			fn.WarnIfLegacyS2IScaffolding(f, &buf)

			warned := strings.Contains(buf.String(), ".s2i/bin/assemble")
			if tt.wantWarning && !warned {
				t.Fatalf("expected a warning about .s2i/bin/assemble, got: %q", buf.String())
			}
			if !tt.wantWarning && warned {
				t.Fatalf("unexpected warning about .s2i/bin/assemble: %q", buf.String())
			}
		})
	}
}

func TestNewFunction_TypeErrors(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{
			name:    "current spec version",
			yaml:    "specVersion: 0.40.0\nrun:\n  envs:\n    REGION: west\n",
			wantErr: "into functions.Envs",
		},
		{
			name:    "previous spec version",
			yaml:    "specVersion: 0.36.0\nrun:\n  envs:\n    REGION: west\n",
			wantErr: "into functions.Envs",
		},
		{
			name:    "string build in a current spec version",
			yaml:    "specVersion: 0.40.0\nbuild: local\n",
			wantErr: "into functions.BuildSpec",
		},
		{
			name:    "legacy string build along with a type error",
			yaml:    "version: 0.0.0\nbuild: local\ndeploy:\n  labels:\n    team: blue\n",
			wantErr: "into []functions.Label",
		},
		{
			name: "legacy string build without spec version",
			yaml: "version: 0.0.0\nbuild: local\n",
		},
		{
			name: "legacy string build with spec version",
			yaml: "specVersion: 0.25.0\nbuild: git\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			content := "name: testfn\nruntime: go\ncreated: 2026-01-01T00:00:00Z\n" + tt.yaml
			if err := os.WriteFile(filepath.Join(root, fn.FunctionFile), []byte(content), 0600); err != nil {
				t.Fatal(err)
			}

			_, err := fn.NewFunction(root)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
			}
		})
	}
}
