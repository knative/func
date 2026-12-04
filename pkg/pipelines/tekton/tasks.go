package tekton

import (
	"bytes"
	_ "embed"
	"strings"
	"text/template"

	"knative.dev/func/pkg/version"
)

// The images and the bundle the tasks run. Each is a var so that a build can
// set it with -ldflags "-X knative.dev/func/pkg/pipelines/tekton.<Var>=<ref>"
// (see the Makefile and docs/func-utils-image.md). An empty -X value clears
// the default; DeployerImage, ScaffoldImage and S2IImage then fall back to
// FuncUtilImage.
var (
	FuncUtilImage = version.FuncUtilsImage
	DeployerImage string
	ScaffoldImage string
	S2IImage      string

	// GitCloneBundle is the Tekton bundle that holds the git-clone StepAction
	// the fetch-src step of both tasks runs.
	GitCloneBundle = "ghcr.io/tektoncd/catalog/upstream/stepactions/git-clone:09f70e6a6485a7d99b01d75610870b13222732e8"
	// GitInitImage is the image the git-clone StepAction runs, passed as its
	// gitInitImage param. The StepAction in GitCloneBundle must declare that
	// param: Tekton fails a step that passes a param its StepAction lacks. The
	// default is the one that StepAction declares: change the two together.
	GitInitImage = "ghcr.io/tektoncd/github.com/tektoncd/pipeline/cmd/git-init:v0.40.2"
	// BashImage runs the prepare and results steps of the buildpack task.
	BashImage = "docker.io/library/bash:5.1"
	// BuildahImage runs the build step of the s2i task. hack/images.sh reads
	// it through make buildah-image.
	BuildahImage = "quay.io/buildah/stable:v1.46.1-immutable"

	//go:embed task-buildpack.yaml.tmpl
	buildpackTaskTemplate string
	//go:embed task-s2i.yaml.tmpl
	s2iTaskTemplate string
)

func init() {
	if DeployerImage == "" {
		DeployerImage = FuncUtilImage
	}
	if ScaffoldImage == "" {
		ScaffoldImage = FuncUtilImage
	}
	if S2IImage == "" {
		S2IImage = FuncUtilImage
	}
}

func getBuildpackTask() string {
	return getTask(buildpackTaskTemplate)
}

func getS2ITask() string {
	return getTask(s2iTaskTemplate)
}

// GetClusterTasks returns multi-document yaml containing tekton tasks used by func.
func GetClusterTasks() string {
	tasks := getBuildpackTask() + "\n---\n" + getS2ITask()
	tasks = strings.ReplaceAll(tasks, "kind: Task", "kind: ClusterTask")
	tasks = strings.ReplaceAll(tasks, "apiVersion: tekton.dev/v1", "apiVersion: tekton.dev/v1beta1")
	return tasks
}

func getTask(t string) string {
	tmpl, err := template.New("").Parse(t)
	if err != nil {
		panic(err)
	}
	var buff bytes.Buffer
	err = tmpl.Execute(&buff, &struct {
		DeployerImage, ScaffoldImage, S2IImage string
		GitCloneBundle, GitInitImage           string
		BashImage, BuildahImage                string
	}{DeployerImage, ScaffoldImage, S2IImage, GitCloneBundle, GitInitImage, BashImage, BuildahImage})
	if err != nil {
		panic(err)
	}
	return buff.String()
}
