package tekton

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/manifestival/manifestival"
	"github.com/manifestival/manifestival/fake"
	v1 "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	faketekton "github.com/tektoncd/pipeline/pkg/client/clientset/versioned/fake"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apiErrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"knative.dev/func/pkg/builders"
	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/k8s"
	fnlabels "knative.dev/func/pkg/k8s/labels"
	"knative.dev/func/pkg/oci"
	"knative.dev/pkg/apis"
)

func TestSourcesAsTarStream(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("**/a.out"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("Hello World!\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("hello.txt", filepath.Join(root, "hello.txt.lnk")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "a.txt"), []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}

	rc := sourcesAsTarStream(fn.Function{Root: root})
	t.Cleanup(func() { _ = rc.Close() })

	var helloTxtContent []byte
	var symlinkFound bool
	tr := tar.NewReader(rc)
	for {
		hdr, err := tr.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatal(err)
		}
		if hdr.Name == "source/bin/release/a.out" {
			t.Error("stream contains file that should have been ignored")
		}
		if strings.HasPrefix(hdr.Name, "source/.git") {
			t.Errorf(".git files were included: %q", hdr.Name)
		}
		if hdr.Name == "source/hello.txt" {
			helloTxtContent, err = io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
		}
		if hdr.Name == "source/hello.txt.lnk" {
			symlinkFound = true
			if hdr.Linkname != "hello.txt" {
				t.Errorf("bad symlink target: %q", hdr.Linkname)
			}
		}
	}
	if helloTxtContent == nil {
		t.Error("the hello.txt file is missing in the stream")
	} else {
		if string(helloTxtContent) != "Hello World!\n" {
			t.Error("the hello.txt file has incorrect content")
		}
	}
	if !symlinkFound {
		t.Error("symlink missing in the stream")
	}
}

// TestSourcesAsTarStream_RootedLinkTarget checks that a link to /etc/passwd is
// rejected. On Windows it reads back as \etc\passwd, which is not IsAbs.
func TestSourcesAsTarStream_RootedLinkTarget(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink("/etc/passwd", filepath.Join(root, "passwd.lnk")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	rc := sourcesAsTarStream(fn.Function{Root: root})
	t.Cleanup(func() { _ = rc.Close() })

	tr := tar.NewReader(rc)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			t.Fatal("expected an error for a link outside the source root")
		}
		if err != nil {
			if !strings.Contains(err.Error(), "points outside source root") {
				t.Fatalf("unexpected error: %v", err)
			}
			return
		}
		if hdr.Name == "source/passwd.lnk" {
			t.Fatalf("link written to the stream with target %q", hdr.Linkname)
		}
	}
}

// TestSourcesAsTarStream_DefaultExclusions ensures .env and .func are
// never uploaded to the cluster — most importantly the credential
// file .func/local.yaml — even when the function has NO .gitignore. The
// exclusion must come from the authoritative DefaultIgnored policy, not from a
// .gitignore happening to list it. Scaffolding under .func/build is regenerated
// on-cluster by the func-scaffold step, so it is not needed in the upload.
func TestSourcesAsTarStream_DefaultExclusions(t *testing.T) {
	root := t.TempDir()
	// deliberately NO .gitignore is written
	mustWrite := func(rel, content string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("app.js", "module.exports = () => {}\n") // a normal source file
	mustWrite(".env", "LOCAL_ONLY=true\n")
	mustWrite(".func/local.yaml", "auth:\n- cluster-url: https://secret\n  user:\n    token: SECRET\n")
	mustWrite(".func/build/service/main.py", "# scaffolding\n")
	mustWrite(".func/built-image", "example.com/img@sha256:deadbeef\n")

	rc := sourcesAsTarStream(fn.Function{Root: root})
	t.Cleanup(func() { _ = rc.Close() })

	var appFound bool
	tr := tar.NewReader(rc)
	for {
		hdr, err := tr.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatal(err)
		}
		if hdr.Name == "source/.env" || strings.HasPrefix(hdr.Name, "source/.func") {
			t.Errorf("unexpected entry in the upload stream: %q", hdr.Name)
		}
		if hdr.Name == "source/app.js" {
			appFound = true
		}
	}
	if !appFound {
		t.Error("the app.js source file is missing from the stream")
	}
}

// TestSourcesAsTarStream_Modes ensures the upload does not depend on the
// on-disk modes or owner of the source, such as files created under
// umask 077: directories and executables are 0755, other files 0644, all
// owned by nobody.
func TestSourcesAsTarStream_Modes(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "dir"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dir", "file.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "run.sh"), []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	// Windows has no execute bit, and gives modes as 0777 and 0666.
	if runtime.GOOS != "windows" {
		for _, p := range []string{"dir", "dir/file.txt", "run.sh"} {
			fi, err := os.Stat(filepath.Join(root, p))
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm()&0o077 != 0 {
				t.Fatalf("%v: expected owner-only mode on disk, got %v", p, fi.Mode().Perm())
			}
		}
	}

	want := map[string]int64{
		"source/dir":          0o755,
		"source/dir/file.txt": 0o644,
		"source/run.sh":       0o755,
	}
	if runtime.GOOS == "windows" {
		want["source/run.sh"] = 0o644
	}

	rc := sourcesAsTarStream(fn.Function{Root: root})
	t.Cleanup(func() { _ = rc.Close() })

	tr := tar.NewReader(rc)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Uid != 65534 || hdr.Gid != 65534 {
			t.Errorf("%v: expected owner nobody (65534), got %v:%v", hdr.Name, hdr.Uid, hdr.Gid)
		}
		mode, ok := want[strings.TrimSuffix(hdr.Name, "/")]
		if !ok {
			continue
		}
		if got := hdr.Mode & int64(fs.ModePerm); got != mode {
			t.Errorf("%v: expected mode %o, got %o", hdr.Name, mode, got)
		}
		delete(want, strings.TrimSuffix(hdr.Name, "/"))
	}
	for name := range want {
		t.Errorf("%v missing from the stream", name)
	}
}

func Test_createPipelinePersistentVolumeClaim(t *testing.T) {
	type mockType func(ctx context.Context, name, namespaceOverride string, labels map[string]string, annotations map[string]string, accessMode corev1.PersistentVolumeAccessMode, resourceRequest resource.Quantity, storageClass string) (err error)

	type args struct {
		ctx       context.Context
		f         fn.Function
		namespace string
		labels    map[string]string
		size      string
	}
	tests := []struct {
		name    string
		args    args
		mock    mockType
		wantErr bool
	}{
		{
			name: "returns error if pvc creation failed",
			args: args{
				ctx:       t.Context(),
				f:         fn.Function{},
				namespace: "test-ns",
				labels:    nil,
				size:      DefaultPersistentVolumeClaimSize.String(),
			},
			mock: func(ctx context.Context, name, namespaceOverride string, labels map[string]string, annotations map[string]string, accessMode corev1.PersistentVolumeAccessMode, resourceRequest resource.Quantity, storageClass string) (err error) {
				return errors.New("creation of pvc failed")
			},
			wantErr: true,
		},
		{
			name: "returns nil if pvc already exists",
			args: args{
				ctx:       t.Context(),
				f:         fn.Function{},
				namespace: "test-ns",
				labels:    nil,
				size:      DefaultPersistentVolumeClaimSize.String(),
			},
			mock: func(ctx context.Context, name, namespaceOverride string, labels map[string]string, annotations map[string]string, accessMode corev1.PersistentVolumeAccessMode, resourceRequest resource.Quantity, storageClass string) (err error) {
				return &apiErrors.StatusError{ErrStatus: metav1.Status{Reason: metav1.StatusReasonAlreadyExists}}
			},
			wantErr: false,
		},
		{
			name: "returns err if namespace not defined and default returns an err",
			args: args{
				ctx:       t.Context(),
				f:         fn.Function{},
				namespace: "",
				labels:    nil,
				size:      DefaultPersistentVolumeClaimSize.String(),
			},
			mock: func(ctx context.Context, name, namespaceOverride string, labels map[string]string, annotations map[string]string, accessMode corev1.PersistentVolumeAccessMode, resourceRequest resource.Quantity, storageClass string) (err error) {
				return errors.New("no namespace defined")
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { // save current function and restore it at the end
			old := createPersistentVolumeClaim
			defer func() { createPersistentVolumeClaim = old }()

			createPersistentVolumeClaim = tt.mock
			tt.args.f.Build.PVCSize = tt.args.size
			if err := createPipelinePersistentVolumeClaim(tt.args.ctx, tt.args.f, tt.args.namespace, tt.args.labels); (err != nil) != tt.wantErr {
				t.Errorf("createPipelinePersistentVolumeClaim() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

// TestEnsureRegistrySecret ensures ensureRegistrySecret writes the function's
// registry Secret, as k8s.NewRegistrySecret builds it, to the namespace and
// returns its name. Without a username it writes none and returns no name, and
// it returns the error of a failed write.
func TestEnsureRegistrySecret(t *testing.T) {
	f := fn.Function{Name: "my-func", Runtime: "go"}
	const registry, namespace = "ghcr.io", "test-ns"
	login := oci.Credentials{Username: "alice", Password: "secret"}
	secret, err := k8s.NewRegistrySecret(f, login.Username, login.Password, registry)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name     string
		creds    oci.Credentials
		writeErr error
		writes   int
		wantName string
		wantErr  bool
	}{
		{name: "no username", creds: oci.Credentials{}},
		{name: "login", creds: login, writes: 1, wantName: secret.Name},
		{name: "write fails", creds: login, writeErr: errors.New("forbidden"), writes: 1, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var written []corev1.Secret
			old := ensureSecret
			t.Cleanup(func() { ensureSecret = old })
			ensureSecret = func(_ context.Context, s corev1.Secret, ns string) error {
				if ns != namespace {
					t.Errorf("namespace: got %q, want %q", ns, namespace)
				}
				written = append(written, s)
				return tt.writeErr
			}

			got, err := ensureRegistrySecret(t.Context(), f, tt.creds, registry, namespace)
			if (err != nil) != tt.wantErr {
				t.Errorf("error: got %v, want error %v", err, tt.wantErr)
			}
			if got != tt.wantName {
				t.Errorf("name: got %q, want %q", got, tt.wantName)
			}
			if len(written) != tt.writes {
				t.Fatalf("writes: got %d, want %d", len(written), tt.writes)
			}
			for _, s := range written {
				if !equality.Semantic.DeepEqual(s, secret) {
					t.Errorf("secret: got %+v, want %+v", s, secret)
				}
			}
		})
	}
}

// TestSourcesAsTarStream_InjectsEffectiveConfig: the uploaded func.yaml is the
// serialized in-memory (effective) config, not the on-disk copy, and the
// on-disk file is left untouched.
func TestSourcesAsTarStream_InjectsEffectiveConfig(t *testing.T) {
	root := t.TempDir()
	diskYaml := "specVersion: 0.36.0\nname: my-fn\nruntime: go\ncreated: 2026-01-01T00:00:00Z\n"
	if err := os.WriteFile(filepath.Join(root, "func.yaml"), []byte(diskYaml), 0644); err != nil {
		t.Fatal(err)
	}

	f, err := fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	// Effective, not-yet-disk-persisted configuration, as set by deploy flags.
	f.Namespace = "effective-ns"
	f.Deploy.ServiceAccountName = "effective-sa"

	rc := sourcesAsTarStream(f)
	t.Cleanup(func() { _ = rc.Close() })

	var uploaded []byte
	entries := 0
	tr := tar.NewReader(rc)
	for {
		hdr, err := tr.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatal(err)
		}
		if hdr.Name == "source/func.yaml" {
			entries++
			if uploaded, err = io.ReadAll(tr); err != nil {
				t.Fatal(err)
			}
		}
	}
	if entries != 1 {
		t.Fatalf("expected exactly one func.yaml entry in the stream, got %d", entries)
	}

	want, err := f.MarshalFuncYaml()
	if err != nil {
		t.Fatal(err)
	}
	if string(uploaded) != string(want) {
		t.Errorf("uploaded func.yaml != f.MarshalFuncYaml()\n--- uploaded ---\n%s\n--- want ---\n%s", uploaded, want)
	}

	extract := t.TempDir()
	if err := os.WriteFile(filepath.Join(extract, "func.yaml"), uploaded, 0644); err != nil {
		t.Fatal(err)
	}
	got, err := fn.NewFunction(extract)
	if err != nil {
		t.Fatalf("uploaded func.yaml does not parse: %v", err)
	}
	if got.Namespace != "effective-ns" || got.Deploy.ServiceAccountName != "effective-sa" {
		t.Errorf("parsed uploaded func.yaml lost effective values: ns=%q sa=%q",
			got.Namespace, got.Deploy.ServiceAccountName)
	}

	// The on-disk func.yaml must remain untouched.
	disk, err := os.ReadFile(filepath.Join(root, "func.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(disk) != diskYaml {
		t.Errorf("on-disk func.yaml was mutated by the upload:\n%s", disk)
	}
}

// TestRunPipelineRun ensures a remote build watches, returns and, when
// cancelled, deletes the PipelineRun it created, though Tekton has not started
// it yet, and whatever other runs of the function the namespace holds.
func TestRunPipelineRun(t *testing.T) {
	const namespace = "test-ns"
	f := fn.Function{Name: "my-func", Runtime: "go", Registry: TestRegistry}
	f.Build.Builder = builders.Pack
	f.Build.Source.URL = "https://example.com/alice/my-func.git"
	f.Deploy.Image = "example.com/alice/my-func"
	labels := map[string]string{fnlabels.FunctionNameKey: f.Name}

	now := time.Now()
	run := func(name string, created time.Duration, started bool) *v1.PipelineRun {
		at := metav1.NewTime(now.Add(created))
		pr := &v1.PipelineRun{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: labels, CreationTimestamp: at}}
		if started {
			pr.Status.StartTime = &at
		}
		return pr
	}
	// Named to come before the run created in a list, which is in name order.
	oldest := run("a-oldest", -2*time.Hour, true)
	stuck := run("b-stuck", -time.Hour, false)
	concurrent := run("concurrent", time.Second, true)

	tests := []struct {
		name   string
		others []*v1.PipelineRun
		cancel bool
	}{
		{name: "no other run"},
		{name: "older runs, one not started", others: []*v1.PipelineRun{oldest, stuck}},
		{name: "run of a concurrent build", others: []*v1.PipelineRun{concurrent}},
		{name: "cancelled", others: []*v1.PipelineRun{oldest, stuck, concurrent}, cancel: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			client := faketekton.NewSimpleClientset().TektonV1()
			runs := client.PipelineRuns(namespace)
			for _, pr := range tt.others {
				if _, err := runs.Create(ctx, pr, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			}

			// What manifestival creates goes to the cluster the Tekton client reads.
			var created string
			mc := fake.New()
			mc.Stubs.Create = func(obj *unstructured.Unstructured) error {
				var pr v1.PipelineRun
				if err := k8sruntime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &pr); err != nil {
					return err
				}
				created = pr.Name
				pr.CreationTimestamp = metav1.NewTime(now)
				_, err := runs.Create(ctx, &pr, metav1.CreateOptions{})
				return err
			}
			old := manifestivalClient
			t.Cleanup(func() { manifestivalClient = old })
			manifestivalClient = func() (manifestival.Client, error) { return mc, nil }

			var watched string
			got, err := runPipelineRun(ctx, client, f, namespace, labels, "", func(ctx context.Context, name string) error {
				watched = name
				if tt.cancel {
					return context.Canceled
				}
				// The run ends while watched.
				pr, err := runs.Get(ctx, name, metav1.GetOptions{})
				if err != nil {
					return err
				}
				pr.Status.SetCondition(&apis.Condition{Type: apis.ConditionSucceeded, Status: corev1.ConditionTrue})
				_, err = runs.UpdateStatus(ctx, pr, metav1.UpdateOptions{})
				return err
			})

			if created == "" || watched != created {
				t.Errorf("watched pipeline run: got %q, want the one created, %q", watched, created)
			}
			for _, pr := range tt.others {
				if _, err := runs.Get(ctx, pr.Name, metav1.GetOptions{}); err != nil {
					t.Errorf("pipeline run %q of another build: %v", pr.Name, err)
				}
			}
			if tt.cancel {
				if !errors.Is(err, context.Canceled) {
					t.Errorf("error: got %v, want %v", err, context.Canceled)
				}
				if _, err := runs.Get(ctx, created, metav1.GetOptions{}); !apiErrors.IsNotFound(err) {
					t.Errorf("pipeline run %q after a cancel: got error %v, want not found", created, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Name != created {
				t.Errorf("returned pipeline run: got %q, want %q", got.Name, created)
			}
			if c := got.Status.GetCondition(apis.ConditionSucceeded); c == nil || c.Status != corev1.ConditionTrue {
				t.Errorf("returned pipeline run: got condition %v, want Succeeded as it ended", c)
			}
		})
	}
}

// TestRunPipelineRun_NameTaken ensures a build whose PipelineRun name is taken
// fails, and neither updates, watches nor deletes the run which has the name.
func TestRunPipelineRun_NameTaken(t *testing.T) {
	f := fn.Function{Name: "my-func", Runtime: "go", Registry: TestRegistry}
	f.Build.Builder = builders.Pack
	f.Deploy.Image = "example.com/alice/my-func"

	// The name is random, so this cluster has a run by any name asked for.
	mc := fake.New()
	mc.Stubs.Get = func(obj *unstructured.Unstructured) (*unstructured.Unstructured, error) {
		taken := &unstructured.Unstructured{}
		taken.SetGroupVersionKind(obj.GroupVersionKind())
		taken.SetNamespace(obj.GetNamespace())
		taken.SetName(obj.GetName())
		return taken, nil
	}
	mc.Stubs.Create = func(obj *unstructured.Unstructured) error {
		return apiErrors.NewAlreadyExists(v1.Resource("pipelineruns"), obj.GetName())
	}
	mc.Stubs.Update = func(obj *unstructured.Unstructured) error {
		t.Errorf("updated pipeline run %q, which another build created", obj.GetName())
		return nil
	}
	old := manifestivalClient
	t.Cleanup(func() { manifestivalClient = old })
	manifestivalClient = func() (manifestival.Client, error) { return mc, nil }

	client := faketekton.NewSimpleClientset()
	_, err := runPipelineRun(t.Context(), client.TektonV1(), f, "test-ns", nil, "", func(_ context.Context, name string) error {
		t.Errorf("watched pipeline run %q, which another build created", name)
		return context.Canceled
	})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("error: got %v, want one that says the run already exists", err)
	}
	if actions := client.Actions(); len(actions) != 0 {
		t.Errorf("calls on pipeline runs: got %v, want none", actions)
	}
}

// TestGetPipelineRunName_New ensures each build picks a new name for its run:
// the cluster refuses a name which is taken.
func TestGetPipelineRunName_New(t *testing.T) {
	f := fn.Function{Name: "my-func"}
	if a, b := getPipelineRunName(f), getPipelineRunName(f); a == b {
		t.Errorf("pipeline run names of two builds: got %q twice", a)
	}
}
