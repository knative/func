package tekton

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"text/template"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/manifestival/manifestival"
	"github.com/manifestival/manifestival/fake"
	tektonv1 "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"

	"knative.dev/func/pkg/builders"
	fn "knative.dev/func/pkg/functions"
	. "knative.dev/func/pkg/testing"
)

const (
	// TestRegistry for calculating destination image during tests.
	// Will be optional once we support in-cluster container registries
	// by default.  See TestRegistryRequired for details.
	TestRegistry = "example.com/alice"
)

func Test_isInsecureRegistry(t *testing.T) {
	tests := []struct {
		name     string
		registry string
		want     bool
	}{
		{"localhost without port", "localhost", true},
		{"127.0.0.1 without port", "127.0.0.1", true},
		{"cluster local registry without port", "registry.default.svc.cluster.local", true},
		{"localhost with port 5000", "localhost:5000", true},
		{"127.0.0.1 with port 5000", "127.0.0.1:5000", true},
		{"cluster local registry with port 5000", "registry.default.svc.cluster.local:5000", true},
		{"external registry", "docker.io", false},
		{"external registry with port", "quay.io:443", false},
		{"similar but not matching", "localhost.example.com", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isInsecureRegistry(tt.registry); got != tt.want {
				t.Errorf("isInsecureRegistry(%q) = %v, want %v", tt.registry, got, tt.want)
			}
		})
	}
}

func Test_createPipelineTemplatePAC(t *testing.T) {
	tests := []struct {
		name    string
		root    string
		builder string
		wantErr bool
	}{
		{
			name:    "correct - pack builder",
			root:    "testdata/testCreatePipelineTemplatePack",
			builder: builders.Pack,
			wantErr: false,
		},
		{
			name:    "correct - s2i builder",
			root:    "testdata/testCreatePipelineTemplateS2I",
			builder: builders.S2I,
			wantErr: false,
		},
		{
			name:    "incorrect - foo builder",
			root:    "testdata/testCreatePipelineTemplateFoo",
			builder: "foo",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := tt.root
			defer Using(t, root)()

			f, err := fn.NewFunction(root)
			if err != nil {
				t.Fatal(err)
			}

			f.Build.Builder = tt.builder
			f.Image = "docker.io/alice/" + f.Name
			f.Registry = TestRegistry

			err = createPipelineTemplatePAC(f, make(map[string]string))

			if (err != nil) != tt.wantErr {
				t.Errorf("createPipelineTemplate() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			fp := filepath.Join(root, resourcesDirectory, pipelineFileNamePAC)
			exists, err := FileExists(t, fp)
			if err != nil {
				t.Fatal(err)
			}

			if !exists != tt.wantErr {
				t.Errorf("a pipeline should be generated in %s", fp)
				return
			}
		})
	}
}

func Test_createPipelineRunTemplatePAC(t *testing.T) {
	tests := []struct {
		name    string
		root    string
		builder string
		wantErr bool
	}{
		{
			name:    "correct - pack builder",
			root:    "testdata/testCreatePipelineRunTemplatePack",
			builder: builders.Pack,
			wantErr: false,
		},
		{
			name:    "correct - s2i builder",
			root:    "testdata/testCreatePipelineRunTemplateS2I",
			builder: builders.S2I,
			wantErr: false,
		},
		{
			name:    "incorrect - foo builder",
			root:    "testdata/testCreatePipelineRunTemplateFoo",
			builder: "foo",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := tt.root
			defer Using(t, root)()

			f, err := fn.NewFunction(root)
			if err != nil {
				t.Fatal(err)
			}

			f.Build.Builder = tt.builder
			f.Image = "docker.io/alice/" + f.Name
			f.Registry = TestRegistry

			err = createPipelineRunTemplatePAC(f, make(map[string]string))

			if (err != nil) != tt.wantErr {
				t.Errorf("createPipelineRunTemplate() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			fp := filepath.Join(root, resourcesDirectory, pipelineRunFilenamePAC)
			exists, err := FileExists(t, fp)
			if err != nil {
				t.Fatal(err)
			}

			if !exists != tt.wantErr {
				t.Errorf("a pipeline run should be generated in %s", fp)
				return
			}
			if tt.wantErr {
				return
			}

			// Pipelines-as-Code applies no Pipeline itself: the PipelineRun
			// must tell it to fetch the one generated next to it, or its
			// pipelineRef resolves only if a Pipeline of that name already
			// exists on the cluster.
			b, err := os.ReadFile(fp)
			if err != nil {
				t.Fatal(err)
			}
			want := "pipelinesascode.tekton.dev/pipeline: " + resourcesDirectory + "/" + pipelineFileNamePAC
			if !strings.Contains(string(b), want) {
				t.Errorf("expected the pipeline run to reference the generated pipeline with %q", want)
			}
			// PAC setup writes its own Secret, which the PipelineRun mounts.
			want = "secretName: " + getPipelineSecretName(f)
			if !strings.Contains(string(b), want) {
				t.Errorf("expected the pipeline run to mount the PAC Secret with %q", want)
			}
		})
	}
}

// testData are used by Test_createAndApplyPipelineTemplate() and Test_createAndApplyPipelineRunTemplate()
var testData = []struct {
	name      string
	root      string
	builder   string
	runtime   string
	namespace string
	labels    map[string]string
	wantErr   bool
}{
	{
		name:      "correct - pack & node",
		root:      "testdata/testCreatePipelinePackNode",
		runtime:   "node",
		builder:   builders.Pack,
		namespace: "test-ns",
		wantErr:   false,
	},
	{
		name:      "correct - pack & quarkus",
		root:      "testdata/testCreatePipelinePackQuarkus",
		runtime:   "quarkus",
		builder:   builders.Pack,
		namespace: "test-ns",
		wantErr:   false,
	},
	{
		name:      "correct - pack & go",
		root:      "testdata/testCreatePipelinePackGo",
		runtime:   "go",
		builder:   builders.Pack,
		namespace: "test-ns",
		wantErr:   false,
	},
	{
		name:      "correct - pack & python",
		root:      "testdata/testCreatePipelinePackPython",
		runtime:   "python",
		builder:   builders.Pack,
		namespace: "test-ns",
		wantErr:   false,
	},
	{
		name:      "correct - pack & typescript",
		root:      "testdata/testCreatePipelinePackTypescript",
		runtime:   "typescript",
		builder:   builders.Pack,
		namespace: "test-ns",
		wantErr:   false,
	},
	{
		name:      "correct - pack & springboot",
		root:      "testdata/testCreatePipelinePackSpringboot",
		runtime:   "springboot",
		builder:   builders.Pack,
		namespace: "test-ns",
		wantErr:   false,
	},
	{
		name:      "correct - pack & rust",
		root:      "testdata/testCreatePipelinePackRust",
		runtime:   "rust",
		builder:   builders.Pack,
		namespace: "test-ns",
		wantErr:   false,
	},
	{
		name:      "correct - s2i & node",
		root:      "testdata/testCreatePipelineS2INode",
		runtime:   "node",
		builder:   builders.S2I,
		namespace: "test-ns",
		wantErr:   false,
	},
	{
		name:      "correct - s2i & quarkus",
		root:      "testdata/testCreatePipelineS2IQuarkus",
		runtime:   "quarkus",
		builder:   builders.S2I,
		namespace: "test-ns",
		wantErr:   false,
	},
	{
		name:      "correct - s2i & go",
		root:      "testdata/testCreatePipelineS2IGo",
		runtime:   "go",
		builder:   builders.S2I,
		namespace: "test-ns",
		wantErr:   false,
	},
	{
		name:      "correct - s2i & python",
		root:      "testdata/testCreatePipelineS2IPython",
		runtime:   "python",
		builder:   builders.S2I,
		namespace: "test-ns",
		wantErr:   false,
	},
	{
		name:      "correct - s2i & typescript",
		root:      "testdata/testCreatePipelineS2ITypescript",
		runtime:   "typescript",
		builder:   builders.S2I,
		namespace: "test-ns",
		wantErr:   false,
	},
	{
		name:      "correct - s2i & springboot",
		root:      "testdata/testCreatePipelineS2ISpringboot",
		runtime:   "springboot",
		builder:   builders.S2I,
		namespace: "test-ns",
		wantErr:   false,
	},
	{
		name:      "correct - s2i & rust",
		root:      "testdata/testCreatePipelineS2IRust",
		runtime:   "rust",
		builder:   builders.S2I,
		namespace: "test-ns",
		wantErr:   false,
	},
}

// Test_createAndApplyPipelineRunTemplate_NoRoot ensures a function loaded
// from a git repository, which has no Root, yields a Pipeline and a
// PipelineRun: nothing is read from a project directory in that case.
func Test_createAndApplyPipelineRunTemplate_NoRoot(t *testing.T) {
	old := manifestivalClient
	defer func() { manifestivalClient = old }()
	var run tektonv1.PipelineRun
	client := fake.New()
	create := client.Stubs.Create
	client.Stubs.Create = func(obj *unstructured.Unstructured) error {
		if obj.GetKind() == "PipelineRun" {
			return runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &run)
		}
		return create(obj)
	}
	manifestivalClient = func() (manifestival.Client, error) {
		return client, nil
	}

	f := fn.Function{
		Name:     "remote-fn",
		Runtime:  "go",
		Registry: TestRegistry,
		Build: fn.BuildSpec{
			Builder: builders.Pack,
			Source:  fn.Source{URL: "https://example.com/alice/remote-fn.git", Revision: "main"},
		},
	}
	f.Deploy.Image = "docker.io/alice/remote-fn"

	if err := createAndApplyPipelineTemplate(f, "test-ns", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := createAndApplyPipelineRunTemplate(f, "test-ns", nil, ""); err != nil {
		t.Fatal(err)
	}
	for _, param := range run.Spec.Params {
		if param.Name != "buildEnvs" {
			continue
		}
		if want := "BP_GO_WORKDIR=.func/build"; !slices.Contains(param.Value.ArrayVal, want) {
			t.Fatalf("expected buildEnvs to contain %q, got %q", want, param.Value.ArrayVal)
		}
		return
	}
	t.Fatal("buildEnvs param not found in generated PipelineRun")
}

// Test_createAndApplyPipelineTemplate_Exists ensures a redeploy updates the
// function's Pipeline, whose name stays the same.
func Test_createAndApplyPipelineTemplate_Exists(t *testing.T) {
	client := fake.New()
	client.Stubs.Get = func(obj *unstructured.Unstructured) (*unstructured.Unstructured, error) {
		existing := &unstructured.Unstructured{}
		existing.SetGroupVersionKind(obj.GroupVersionKind())
		existing.SetNamespace(obj.GetNamespace())
		existing.SetName(obj.GetName())
		return existing, nil
	}
	client.Stubs.Create = func(obj *unstructured.Unstructured) error {
		t.Errorf("created pipeline %q, which exists", obj.GetName())
		return nil
	}
	var updated string
	client.Stubs.Update = func(obj *unstructured.Unstructured) error {
		updated = obj.GetName()
		return nil
	}
	old := manifestivalClient
	t.Cleanup(func() { manifestivalClient = old })
	manifestivalClient = func() (manifestival.Client, error) { return client, nil }

	f := fn.Function{Name: "my-func", Runtime: "go", Registry: TestRegistry}
	f.Build.Builder = builders.Pack
	f.Deploy.Image = "example.com/alice/my-func"
	if err := createAndApplyPipelineTemplate(f, "test-ns", nil); err != nil {
		t.Fatal(err)
	}
	if want := getPipelineName(f); updated != want {
		t.Errorf("updated pipeline: got %q, want %q", updated, want)
	}
}

func Test_createAndApplyPipelineRunTemplate(t *testing.T) {
	for _, tt := range testData {
		t.Run(tt.name, func(t *testing.T) {
			// save current function and restore it at the end
			old := manifestivalClient
			defer func() { manifestivalClient = old }()

			manifestivalClient = func() (manifestival.Client, error) {
				return fake.New(), nil
			}

			root := tt.root + "Run"
			defer Using(t, root)()

			f, err := fn.NewFunction(root)
			if err != nil {
				t.Fatal(err)
			}

			f.Build.Builder = tt.builder
			f.Runtime = tt.runtime
			f.Image = "docker.io/alice/" + f.Name
			f.Registry = TestRegistry

			if _, err := createAndApplyPipelineRunTemplate(f, tt.namespace, tt.labels, f.Name+"-registry-auth"); (err != nil) != tt.wantErr {
				t.Errorf("createAndApplyPipelineRunTemplate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

// Test_sourceRevision ensures a function read from its repository makes the
// cluster fetch, and label the image with, the commit it was read at, while
// any other function keeps the configured revision, empty for the remote's
// default branch, and the local HEAD.
func Test_sourceRevision(t *testing.T) {
	const hash = "0123456789abcdef0123456789abcdef01234567"

	f := fn.Function{Build: fn.BuildSpec{Source: fn.Source{URL: "https://example.com/repo.git", Revision: "main", Commit: hash}}}
	if fetch, label := sourceRevision(f); fetch != hash || label != hash[:7] {
		t.Errorf("read from git: expected %q, %q; got %q, %q", hash, hash[:7], fetch, label)
	}

	f = fn.Function{Build: fn.BuildSpec{Source: fn.Source{URL: "https://example.com/repo.git", Revision: "v1"}}}
	if fetch, _ := sourceRevision(f); fetch != "v1" {
		t.Errorf("git without a resolved commit: expected the revision as configured, got %q", fetch)
	}

	// No revision fetches the remote's default branch, whatever its name.
	f = fn.Function{Build: fn.BuildSpec{Source: fn.Source{URL: "https://example.com/repo.git"}}}
	if fetch, _ := sourceRevision(f); fetch != "" {
		t.Errorf("git without a revision: expected \"\", got %q", fetch)
	}

	f = fn.Function{Root: t.TempDir()} // no git history, no repository
	if fetch, label := sourceRevision(f); fetch != "" || label != "" {
		t.Errorf("upload without history: expected \"\", \"\"; got %q, %q", fetch, label)
	}

	// A commit shorter than the label must not panic.
	f = fn.Function{Build: fn.BuildSpec{Source: fn.Source{URL: "https://example.com/repo.git", Commit: "abc"}}}
	if fetch, label := sourceRevision(f); fetch != "abc" || label != "abc" {
		t.Errorf("short commit: expected \"abc\", \"abc\"; got %q, %q", fetch, label)
	}

	// With no Root there is no working tree to label from, even when func
	// runs inside some unrelated repository.
	t.Chdir(gitRepoWithCommit(t))
	f = fn.Function{Build: fn.BuildSpec{Source: fn.Source{URL: "https://example.com/repo.git", Revision: "v1"}}}
	if fetch, label := sourceRevision(f); fetch != "v1" || label != "" {
		t.Errorf("rootless without a commit: expected \"v1\", \"\"; got %q, %q", fetch, label)
	}
}

// gitRepoWithCommit returns a new directory holding a git repository with
// one commit.
func gitRepoWithCommit(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	repo, err := gogit.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "README.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err = wt.Add("README.md"); err != nil {
		t.Fatal(err)
	}
	if _, err = wt.Commit("initial", &gogit.CommitOptions{
		Author: &object.Signature{Name: "test", Email: "test@example.com", When: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}
	return dir
}

// strictTektonDecoder returns a strict deserializer that rejects unknown fields
// in Tekton v1 resources (Pipeline, PipelineRun, etc.).
func strictTektonDecoder(t *testing.T) runtime.Decoder {
	t.Helper()
	myScheme := runtime.NewScheme()
	if err := tektonv1.AddToScheme(myScheme); err != nil {
		t.Fatal(err)
	}
	codecs := serializer.NewCodecFactory(myScheme, serializer.EnableStrict)
	return codecs.UniversalDeserializer()
}

// renderTemplate renders a Go text/template with the given data and returns the result.
func renderTemplate(t *testing.T, name, tmplStr string, data any) []byte {
	t.Helper()
	tmpl, err := template.New(name).Parse(tmplStr)
	if err != nil {
		t.Fatalf("failed to parse template: %v", err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		t.Fatalf("failed to execute template: %v", err)
	}
	return buf.Bytes()
}

// TestPipelineTemplatesValidate renders each Pipeline template with real
// inline task specs and decodes it into a typed tektonv1.Pipeline using a
// strict deserializer that rejects unknown fields.
func TestPipelineTemplatesValidate(t *testing.T) {
	buildpacksTaskRef, err := getTaskSpec(getBuildpackTask())
	if err != nil {
		t.Fatal(err)
	}
	s2iTaskRef, err := getTaskSpec(getS2ITask())
	if err != nil {
		t.Fatal(err)
	}

	data := templateData{
		FunctionName:          "myfunc",
		Annotations:           map[string]string{"test": "val"},
		Labels:                map[string]string{"test": "val"},
		PipelineName:          "myfunc-pipeline",
		TlsVerify:             "true",
		Registry:              "docker.io/alice",
		FuncBuildpacksTaskRef: buildpacksTaskRef,
		FuncS2iTaskRef:        s2iTaskRef,
	}

	tests := []struct {
		name    string
		tmplStr string
	}{
		{"packPipelineTemplate", packPipelineTemplate},
		{"s2iPipelineTemplate", s2iPipelineTemplate},
	}

	decode := strictTektonDecoder(t)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rendered := renderTemplate(t, tt.name, tt.tmplStr, data)
			obj, _, err := decode.Decode(rendered, nil, nil)
			if err != nil {
				t.Fatalf("failed to decode Pipeline: %v", err)
			}
			if _, ok := obj.(*tektonv1.Pipeline); !ok {
				t.Fatalf("expected *Pipeline, got %T", obj)
			}
		})
	}
}

// TestPipelineRunTemplatesValidate renders each PipelineRun template with sample
// data and decodes it into a typed tektonv1.PipelineRun using a strict
// deserializer. This catches unknown/misplaced fields (e.g. spec.podTemplate
// instead of spec.taskRunTemplate.podTemplate) that string-based tests miss.
func TestPipelineRunTemplatesValidate(t *testing.T) {
	data := templateData{
		FunctionName:  "myfunc",
		Annotations:   map[string]string{"test": "val"},
		Labels:        map[string]string{"test": "val"},
		ContextDir:    ".",
		FunctionImage: "docker.io/alice/myfunc",
		Registry:      "docker.io/alice",
		BuilderImage:  "gcr.io/paketo-buildpacks/builder:base",
		BuildEnvs:     []string{"="},

		PipelineName:    "myfunc-pipeline",
		PipelineRunName: "myfunc-pipeline-run-",
		PvcName:         "myfunc-pvc",
		SecretName:      "myfunc-secret",

		PipelinesTargetBranch: "main",
		PipelineYamlURL:       ".tekton/pipeline-pac.yaml",
		S2iImageScriptsUrl:    "image:///usr/libexec/s2i",
		TlsVerify:             "true",
		RepoUrl:               "https://example.com/repo",
		Revision:              "main",
		Commit:                "abc123",
	}

	tests := []struct {
		name    string
		tmplStr string
	}{
		{"packRunTemplate", packRunTemplate},
		{"packRunTemplatePAC", packRunTemplatePAC},
		{"s2iRunTemplate", s2iRunTemplate},
		{"s2iRunTemplatePAC", s2iRunTemplatePAC},
	}

	decode := strictTektonDecoder(t)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rendered := renderTemplate(t, tt.name, tt.tmplStr, data)
			obj, _, err := decode.Decode(rendered, nil, nil)
			if err != nil {
				t.Fatalf("failed to decode PipelineRun: %v", err)
			}
			if _, ok := obj.(*tektonv1.PipelineRun); !ok {
				t.Fatalf("expected *PipelineRun, got %T", obj)
			}
		})
	}
}

// TestPipelineRunTemplatesRevision ensures the revision reaches the
// PipelineRun as the string it is, including a git ref with a quote in it
// and a commit hash or ref which YAML would otherwise read as a number or a
// boolean.
func TestPipelineRunTemplatesRevision(t *testing.T) {
	revisions := []string{
		`feature"quoted`,
		"0123456789012345678901234567890123456789",
		"1e10",
		"yes",
	}
	templates := []struct {
		name    string
		tmplStr string
	}{
		{"packRunTemplate", packRunTemplate},
		{"s2iRunTemplate", s2iRunTemplate},
	}
	decode := strictTektonDecoder(t)
	for _, tt := range templates {
		for _, revision := range revisions {
			t.Run(tt.name+"/"+revision, func(t *testing.T) {
				data := templateData{
					PipelineName:    "myfunc-pipeline",
					PipelineRunName: "myfunc-pipeline-run-",
					RepoUrl:         "https://example.com/repo",
					Revision:        revision,
				}
				obj, _, err := decode.Decode(renderTemplate(t, tt.name, tt.tmplStr, data), nil, nil)
				if err != nil {
					t.Fatalf("failed to decode PipelineRun: %v", err)
				}
				for _, p := range obj.(*tektonv1.PipelineRun).Spec.Params {
					if p.Name == "gitRevision" {
						if p.Value.StringVal != revision {
							t.Errorf("expected gitRevision %q, got %q", revision, p.Value.StringVal)
						}
						return
					}
				}
				t.Error("no gitRevision param")
			})
		}
	}
}

// TestPipelineRunTemplatesRegistrySecret ensures the standard runs mount the
// function's registry Secret, mapping its .dockerconfigjson key to the
// config.json the build reads, and bind no dockerconfig-workspace without a
// login. The PAC runs mount PAC's Secret whole, as it already holds
// config.json.
func TestPipelineRunTemplatesRegistrySecret(t *testing.T) {
	mapped := []corev1.KeyToPath{{Key: corev1.DockerConfigJsonKey, Path: "config.json"}}
	templates := []struct {
		name       string
		tmplStr    string
		secretName string
		items      []corev1.KeyToPath
	}{
		{"packRunTemplate", packRunTemplate, "myfunc-registry-auth", mapped},
		{"s2iRunTemplate", s2iRunTemplate, "myfunc-registry-auth", mapped},
		{"packRunTemplate without login", packRunTemplate, "", nil},
		{"s2iRunTemplate without login", s2iRunTemplate, "", nil},
		{"packRunTemplatePAC", packRunTemplatePAC, "myfunc-pipeline-secret", nil},
		{"s2iRunTemplatePAC", s2iRunTemplatePAC, "myfunc-pipeline-secret", nil},
	}
	decode := strictTektonDecoder(t)
	for _, tt := range templates {
		t.Run(tt.name, func(t *testing.T) {
			data := templateData{
				PipelineName:    "myfunc-pipeline",
				PipelineRunName: "myfunc-pipeline-run-",
				SecretName:      tt.secretName,
			}
			obj, _, err := decode.Decode(renderTemplate(t, tt.name, tt.tmplStr, data), nil, nil)
			if err != nil {
				t.Fatalf("failed to decode PipelineRun: %v", err)
			}
			var bound *tektonv1.WorkspaceBinding
			workspaces := obj.(*tektonv1.PipelineRun).Spec.Workspaces
			for i := range workspaces {
				if workspaces[i].Name == "dockerconfig-workspace" {
					bound = &workspaces[i]
				}
			}
			if tt.secretName == "" {
				if bound != nil {
					t.Errorf("expected no dockerconfig-workspace, got %+v", bound)
				}
				return
			}
			if bound == nil {
				t.Fatal("no dockerconfig-workspace")
			}
			if bound.Secret == nil || bound.Secret.SecretName != tt.secretName {
				t.Fatalf("expected Secret %q, got %+v", tt.secretName, bound.Secret)
			}
			if !slices.Equal(bound.Secret.Items, tt.items) {
				t.Errorf("expected items %+v, got %+v", tt.items, bound.Secret.Items)
			}
		})
	}
}
