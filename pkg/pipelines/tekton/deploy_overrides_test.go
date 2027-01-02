package tekton

import (
	"testing"

	"github.com/manifestival/manifestival"
	"github.com/manifestival/manifestival/fake"
	tektonv1 "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"knative.dev/func/pkg/builders"
	fn "knative.dev/func/pkg/functions"
)

func TestGitDeploymentOverrides(t *testing.T) {
	for _, builder := range []string{builders.Pack, builders.S2I} {
		for _, mode := range []string{"local-git", "reference", "upload"} {
			t.Run(builder+"/"+mode, func(t *testing.T) {
				old := manifestivalClient
				t.Cleanup(func() { manifestivalClient = old })
				client := fake.New()
				var run tektonv1.PipelineRun
				var pipeline tektonv1.Pipeline
				create := client.Stubs.Create
				client.Stubs.Create = func(obj *unstructured.Unstructured) error {
					switch obj.GetKind() {
					case "PipelineRun":
						return runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &run)
					case "Pipeline":
						return runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &pipeline)
					}
					return create(obj)
				}
				manifestivalClient = func() (manifestival.Client, error) { return client, nil }
				f := fn.Function{Name: "test-fn", Runtime: "go", Registry: TestRegistry, Root: t.TempDir()}
				f.Build.Builder = builder
				f.Build.Source.URL = "https://example.com/function.git"
				f.Deploy.Image = "example.com/test/function"
				f.Deploy.Deployer = "raw"
				f.Deploy.ServiceAccountName = "local-sa"
				f.Deploy.ImagePullSecret = "local-pull"
				if mode == "reference" {
					f.Root = ""
				}
				if mode == "upload" {
					f.Build.Source.URL = ""
				}
				if err := createAndApplyPipelineTemplate(f, "default", nil); err != nil {
					t.Fatal(err)
				}
				if _, err := createAndApplyPipelineRunTemplate(f, "default", nil, ""); err != nil {
					t.Fatal(err)
				}
				want := map[string]string{"applyDeployOverrides": "false", "deployer": "", "serviceAccountName": "", "imagePullSecret": ""}
				if mode == "local-git" {
					want = map[string]string{"applyDeployOverrides": "true", "deployer": "raw", "serviceAccountName": "local-sa", "imagePullSecret": "local-pull"}
				}
				for name, value := range want {
					found := false
					for _, p := range run.Spec.Params {
						if p.Name == name {
							found = true
							if p.Value.StringVal != value {
								t.Errorf("%s=%q, want %q", name, p.Value.StringVal, value)
							}
						}
					}
					if !found {
						t.Errorf("missing %s", name)
					}
				}
				task := pipeline.Spec.Tasks[0]
				for _, pair := range [][2]string{{"APPLY_DEPLOY_OVERRIDES", "applyDeployOverrides"}, {"DEPLOYER", "deployer"}, {"SERVICE_ACCOUNT_NAME", "serviceAccountName"}, {"IMAGE_PULL_SECRET", "imagePullSecret"}} {
					forwarded := false
					for _, p := range task.Params {
						if p.Name == pair[0] && p.Value.StringVal == "$(params."+pair[1]+")" {
							forwarded = true
						}
					}
					if !forwarded {
						t.Errorf("missing task param %s", pair[0])
					}
					found := false
					for _, step := range task.TaskSpec.Steps {
						for _, env := range step.Env {
							if env.Name == "FUNC_"+pair[0] {
								found = true
								if step.Name != "func-deploy" || env.Value != "$(params."+pair[0]+")" {
									t.Errorf("override on wrong step or value: %+v", env)
								}
							}
						}
					}
					if !found {
						t.Errorf("missing deploy env %s", pair[0])
					}
				}
			})
		}
	}
}
