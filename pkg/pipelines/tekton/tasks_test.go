package tekton

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/tektoncd/pipeline/pkg/apis/config"
	tektonv1 "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
)

// Smoke tests.
// We check that we can get a task (without a panic) and that the task is a valid tekton task.
func TestGetTasks(t *testing.T) {

	tests := []struct {
		name    string
		getTask func() string
	}{
		{
			name:    "s2i",
			getTask: getS2ITask,
		},
		{
			name:    "pack",
			getTask: getBuildpackTask,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			myScheme := runtime.NewScheme()
			if err := tektonv1.AddToScheme(myScheme); err != nil {
				t.Fatal(err)
			}
			codecs := serializer.NewCodecFactory(myScheme)
			decode := codecs.UniversalDeserializer().Decode
			obj, _, err := decode([]byte(tt.getTask()), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			task, ok := obj.(*tektonv1.Task)
			if !ok {
				t.Fatalf("unexpected type: %T", obj)
			}
			t.Logf("successfully decoded task: %s\n", task.Name)

			// Run deeper validations on the task
			flags, err := config.NewFeatureFlagsFromMap(map[string]string{
				"enable-api-fields": "alpha",
			})
			if err != nil {
				t.Fatal(err)
			}
			cfg := &config.Config{
				FeatureFlags: flags,
			}
			ctx := config.ToContext(t.Context(), cfg)
			task.SetDefaults(ctx)
			apiErr := task.Validate(ctx)
			if apiErr != nil {
				t.Fatalf("%+v\n", apiErr)
			}
		})
	}
}

// TestGetTasksImages checks that each step of both tasks runs the image its
// var names, first with the defaults and then with every var set to a value
// of its own, as a build with -ldflags -X would set them.
func TestGetTasksImages(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		assertTaskImages(t)
	})

	t.Run("overrides", func(t *testing.T) {
		vars := []struct {
			v  *string
			to string
		}{
			{&DeployerImage, "example.com/mirror/deployer:1"},
			{&ScaffoldImage, "example.com/mirror/scaffold:1"},
			{&S2IImage, "example.com/mirror/s2i:1"},
			{&GitInitImage, "example.com/mirror/git-init:1"},
			{&BashImage, "example.com/mirror/bash:1"},
			{&BuildahImage, "example.com/mirror/buildah:1@sha256:0000000000000000000000000000000000000000000000000000000000000000"},
		}
		var defaults []string
		for _, x := range vars {
			old := *x.v
			defaults = append(defaults, old)
			*x.v = x.to
			t.Cleanup(func() { *x.v = old })
		}

		assertTaskImages(t)

		tasks := GetClusterTasks()
		for _, d := range defaults {
			if strings.Contains(tasks, d) {
				t.Errorf("rendered tasks still hold the default %q", d)
			}
		}
	})
}

// assertTaskImages renders both tasks and compares each step's image with
// the vars.
func assertTaskImages(t *testing.T) {
	t.Helper()
	tests := []struct {
		name    string
		getTask func() string
		images  map[string]string // step name -> image
	}{
		{
			name:    "pack",
			getTask: getBuildpackTask,
			images: map[string]string{
				"fetch-src":     GitInitImage,
				"func-scaffold": ScaffoldImage,
				"prepare":       BashImage,
				"create":        "$(params.BUILDER_IMAGE)",
				"results":       BashImage,
				"func-deploy":   DeployerImage,
			},
		},
		{
			name:    "s2i",
			getTask: getS2ITask,
			images: map[string]string{
				"fetch-src":     GitInitImage,
				"func-scaffold": ScaffoldImage,
				"generate":      S2IImage,
				"build":         BuildahImage,
				"func-deploy":   DeployerImage,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			task := decodeTask(t, tt.getTask())

			images := map[string]string{}
			for _, s := range task.Spec.Steps {
				images[s.Name] = s.Image
			}
			if !maps.Equal(images, tt.images) {
				t.Errorf("step images = %v, want %v", images, tt.images)
			}
		})
	}
}

// TestDefaultImagesNotDockerHub ensures that no default image of the tasks
// is pulled from docker.io. See issue #2720.
func TestDefaultImagesNotDockerHub(t *testing.T) {
	images := map[string]string{
		"DeployerImage": DeployerImage,
		"ScaffoldImage": ScaffoldImage,
		"S2IImage":      S2IImage,
		"GitInitImage":  GitInitImage,
		"BashImage":     BashImage,
		"BuildahImage":  BuildahImage,
	}
	for v, image := range images {
		ref, err := name.ParseReference(image)
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		if ref.Context().RegistryStr() == name.DefaultRegistry {
			t.Errorf("%s %q is pulled from docker.io", v, image)
		}
	}
}

// TestGetTasksFetchSrc checks that both tasks clone the source in their first
// step, fetch-src, which empties the source workspace and runs git-init, as
// user 65532, with the task's repository, revision and source workspace, only
// when a repository is given, and that no step of either task is resolved: a
// cluster needs no resolver to run them.
func TestGetTasksFetchSrc(t *testing.T) {
	for _, tt := range []struct {
		name    string
		getTask func() string
	}{
		{"pack", getBuildpackTask},
		{"s2i", getS2ITask},
	} {
		t.Run(tt.name, func(t *testing.T) {
			task := decodeTask(t, tt.getTask())

			for _, s := range task.Spec.Steps {
				if s.Ref != nil {
					t.Errorf("step %q is resolved by %q, want an inline step", s.Name, s.Ref.Resolver)
				}
			}

			fetch := task.Spec.Steps[0]
			if fetch.Name != "fetch-src" {
				t.Fatalf("first step = %q, want fetch-src", fetch.Name)
			}

			env := map[string]string{}
			for _, e := range fetch.Env {
				env[e.Name] = e.Value
			}
			want := map[string]string{
				"HOME":              "/tekton/home",
				"PARAM_URL":         "$(params.GIT_REPOSITORY)",
				"PARAM_REVISION":    "$(params.GIT_REVISION)",
				"PARAM_OUTPUT_PATH": "$(workspaces.source.path)",
			}
			if !maps.Equal(env, want) {
				t.Errorf("fetch-src env = %v, want %v", env, want)
			}

			// The source workspace is a PVC each build of the function
			// reuses: the step must empty it before it clones.
			for _, s := range []string{
				`rm -rf "${PARAM_OUTPUT_PATH:?}"/* "${PARAM_OUTPUT_PATH}"/.[!.]* "${PARAM_OUTPUT_PATH}"/..?*`,
				`/ko-app/git-init`,
				`-url="${PARAM_URL}"`,
				`-revision="${PARAM_REVISION}"`,
				`-path="${PARAM_OUTPUT_PATH}"`,
			} {
				if !strings.Contains(fetch.Script, s) {
					t.Errorf("fetch-src script does not hold %q:\n%s", s, fetch.Script)
				}
			}

			sc := fetch.SecurityContext
			if sc == nil || sc.RunAsNonRoot == nil || !*sc.RunAsNonRoot ||
				sc.RunAsUser == nil || *sc.RunAsUser != 65532 {
				t.Errorf("fetch-src securityContext = %+v, want runAsNonRoot and runAsUser 65532", sc)
			}

			if len(fetch.When) != 1 ||
				fetch.When[0].Input != "$(params.GIT_REPOSITORY)" ||
				fetch.When[0].Operator != "notin" ||
				!slices.Equal(fetch.When[0].Values, []string{""}) {
				t.Errorf("fetch-src when = %+v, want it to run only with a GIT_REPOSITORY", fetch.When)
			}
		})
	}
}

func decodeTask(t *testing.T, s string) *tektonv1.Task {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := tektonv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	obj, _, err := serializer.NewCodecFactory(scheme).UniversalDeserializer().Decode([]byte(s), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	task, ok := obj.(*tektonv1.Task)
	if !ok {
		t.Fatalf("unexpected type: %T", obj)
	}
	return task
}
