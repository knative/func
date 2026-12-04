package tekton

import (
	"maps"
	"strings"
	"testing"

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
// var names, and the git-clone bundle and its gitInitImage param, first with
// the defaults and then with every var set to a value of its own, as a build
// with -ldflags -X would set them.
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
			{&GitCloneBundle, "example.com/mirror/git-clone-bundle:1"},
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

// assertTaskImages renders both tasks and compares each step's image, the
// fetch-src step's bundle and its gitInitImage param with the vars.
func assertTaskImages(t *testing.T) {
	t.Helper()
	tests := []struct {
		name    string
		getTask func() string
		images  map[string]string // step name -> image, every step but fetch-src
	}{
		{
			name:    "pack",
			getTask: getBuildpackTask,
			images: map[string]string{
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
			var fetch *tektonv1.Step
			for i, s := range task.Spec.Steps {
				if s.Name == "fetch-src" {
					fetch = &task.Spec.Steps[i]
					continue
				}
				images[s.Name] = s.Image
			}
			if !maps.Equal(images, tt.images) {
				t.Errorf("step images = %v, want %v", images, tt.images)
			}

			if fetch == nil || fetch.Ref == nil {
				t.Fatal("no fetch-src step with a ref")
			}
			if fetch.Ref.Resolver != "bundles" {
				t.Errorf("fetch-src resolver = %q, want bundles", fetch.Ref.Resolver)
			}
			if got := paramValue(fetch.Ref.Params, "bundle"); got != GitCloneBundle {
				t.Errorf("fetch-src bundle = %q, want %q", got, GitCloneBundle)
			}
			if got := paramValue(fetch.Params, "gitInitImage"); got != GitInitImage {
				t.Errorf("fetch-src gitInitImage = %q, want %q", got, GitInitImage)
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

// paramValue returns the string value of the param named name, or "" if
// there is none.
func paramValue(params tektonv1.Params, name string) string {
	for _, p := range params {
		if p.Name == name {
			return p.Value.StringVal
		}
	}
	return ""
}
