package tekton

import (
	"bytes"
	"fmt"
	"os"
	"path"
	"regexp"
	"strings"
	"text/template"

	"github.com/AlecAivazis/survey/v2"
	"github.com/manifestival/manifestival"
	"gopkg.in/yaml.v3"

	"knative.dev/func/pkg/builders"
	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/k8s"
)

const (
	// Local resources properties
	resourcesDirectory     = ".tekton"
	pipelineFileName       = "pipeline.yaml"
	pipelineFileNamePAC    = "pipeline-pac.yaml"
	pipelineRunFilenamePAC = "pipeline-run-pac.yaml"

	// S2I related properties
	defaultS2iImageScriptsUrl = "image:///usr/libexec/s2i"
	quarkusS2iImageScriptsUrl = "image:///usr/local/s2i"
	// Note: function calls (like path.Join()) can't be used in const declaration
	// therefore this URL is built via concatenation.
	scaffoldedS2iImageScriptsUrl = "file://" + fn.RunDataDir + "/" + fn.BuildDir + "/bin"
	// The branch or tag we are targeting with Pipelines (ie: main, refs/tags/*)
	defaultPipelinesTargetBranch = "main"
)

// insecureRegistryRegex matches localhost, 127.0.0.1, or registry.default.svc.cluster.local with optional port
var insecureRegistryRegex = regexp.MustCompile(`^(localhost|127\.0\.0\.1|registry\.default\.svc\.cluster\.local)(:[0-9]+)?$`)

// isInsecureRegistry checks if the given registry should be treated as insecure
// (skip TLS verification). This includes known local/cluster registries.
func isInsecureRegistry(registry string) bool {
	// First check the basic regex pattern
	if insecureRegistryRegex.MatchString(registry) {
		return true
	}

	// Also check if registry includes the insecure registry as part of image path (e.g., "localhost/myimage")
	// This handles cases where the registry might be part of a full image reference
	parts := strings.SplitN(registry, "/", 2)
	if len(parts) > 0 && insecureRegistryRegex.MatchString(parts[0]) {
		return true
	}

	return false
}

type templateData struct {
	FunctionName  string
	Annotations   map[string]string
	Labels        map[string]string
	ContextDir    string
	FunctionImage string
	Registry      string
	BuilderImage  string
	BuildEnvs     []string

	PipelineName    string
	PipelineRunName string
	PvcName         string
	SecretName      string

	// The branch or tag we are targeting with Pipelines (ie: main, refs/tags/*)
	PipelinesTargetBranch string

	// Static entries
	RepoUrl string
	// Revision is rendered with %q in the PipelineRun templates: a git ref
	// may contain a quote, and a commit hash could read as a YAML number.
	Revision string

	// Task references
	FuncBuildpacksTaskRef string
	FuncS2iTaskRef        string

	PipelineYamlURL string

	// S2I related properties
	S2iImageScriptsUrl string

	// TLS verification for registry operations
	TlsVerify string

	// Git commit SHA of the function source
	Commit string

	ApplyDeployOverrides bool
	Deployer             string
	ServiceAccountName   string
	ImagePullSecret      string
}

// createPipelineTemplatePAC creates a Pipeline template used for PAC on-cluster build
// it creates the resource in the project directory
func createPipelineTemplatePAC(f fn.Function, labels map[string]string) error {
	// Determine if TLS verification should be skipped
	tlsVerify := "true"
	if f.RegistryInsecure || isInsecureRegistry(f.Registry) {
		tlsVerify = "false"
	}

	data := templateData{
		FunctionName: f.Name,
		Annotations:  f.Deploy.Annotations,
		Labels:       labels,
		PipelineName: getPipelineName(f),
		TlsVerify:    tlsVerify,
		Registry:     f.Registry,
	}

	for _, val := range []struct {
		ref   string
		field *string
	}{
		{getBuildpackTask(), &data.FuncBuildpacksTaskRef},
		{getS2ITask(), &data.FuncS2iTaskRef},
	} {
		ts, err := getTaskSpec(val.ref)
		if err != nil {
			return fmt.Errorf("failed to get task spec: %v", err)
		}
		*val.field = ts
	}

	var template string
	switch f.Build.Builder {
	case builders.Pack:
		template = packPipelineTemplate
	case builders.S2I:
		template = s2iPipelineTemplate
	default:
		return builders.ErrBuilderNotSupported{Builder: f.Build.Builder}
	}

	return createResource(f.Root, pipelineFileNamePAC, template, data)
}

// createPipelineRunTemplatePAC creates a PipelineRun template used for PAC on-cluster build
// it creates the resource in the project directory
func createPipelineRunTemplatePAC(f fn.Function, labels map[string]string) error {
	contextDir := f.Build.Source.Dir
	if contextDir == "" && f.Build.Builder == builders.S2I {
		// TODO(lkingland): could instead update S2I to interpret empty string
		// as cwd, such that builder-specific code can be kept out of here.
		contextDir = "."
	}

	pipelinesTargetBranch := f.Build.Source.Revision
	if pipelinesTargetBranch == "" {
		pipelinesTargetBranch = defaultPipelinesTargetBranch
	}

	buildEnvs := []string{}
	if len(f.Build.BuildEnvs) == 0 {
		buildEnvs = []string{"="}
	} else {
		for i := range f.Build.BuildEnvs {
			buildEnvs = append(buildEnvs, f.Build.BuildEnvs[i].KeyValuePair())
		}
	}

	s2iImageScriptsUrl := defaultS2iImageScriptsUrl
	if f.Runtime == "quarkus" {
		s2iImageScriptsUrl = quarkusS2iImageScriptsUrl
	} else if f.HasScaffolding() {
		s2iImageScriptsUrl = scaffoldedS2iImageScriptsUrl
	}

	image := f.Deploy.Image
	if image == "" {
		image = f.Image
	}

	// Determine if TLS verification should be skipped
	tlsVerify := "true"
	if f.RegistryInsecure || isInsecureRegistry(f.Registry) {
		tlsVerify = "false"
	}

	data := templateData{
		FunctionName:  f.Name,
		Annotations:   f.Deploy.Annotations,
		Labels:        labels,
		ContextDir:    contextDir,
		FunctionImage: image,
		Registry:      f.Registry,
		BuilderImage:  getBuilderImage(f),
		BuildEnvs:     buildEnvs,

		PipelineName:    getPipelineName(f),
		PipelineRunName: fmt.Sprintf("%s-run", getPipelineName(f)),
		PvcName:         getPipelinePvcName(f),
		SecretName:      getPipelineSecretName(f),

		PipelinesTargetBranch: pipelinesTargetBranch,

		PipelineYamlURL: fmt.Sprintf("%s/%s", resourcesDirectory, pipelineFileNamePAC),

		S2iImageScriptsUrl: s2iImageScriptsUrl,
		TlsVerify:          tlsVerify,

		RepoUrl:  "\"{{ repo_url }}\"",
		Revision: "\"{{ revision }}\"",
	}

	var template string
	switch f.Build.Builder {
	case builders.Pack:
		template = packRunTemplatePAC
	case builders.S2I:
		template = s2iRunTemplatePAC
	default:
		return builders.ErrBuilderNotSupported{Builder: f.Build.Builder}
	}

	return createResource(f.Root, pipelineRunFilenamePAC, template, data)
}

// createResource creates a file in the input directory from the file template and a data
func createResource(projectRoot, fileName, fileTemplate string, data interface{}) error {
	tmpl, err := template.New(fileName).Parse(fileTemplate)
	if err != nil {
		return fmt.Errorf("error parsing pipeline template: %v", err)
	}

	if err = os.MkdirAll(path.Join(projectRoot, resourcesDirectory), os.ModePerm); err != nil {
		return fmt.Errorf("error creating pipeline resources path: %v", err)
	}

	filePath := path.Join(projectRoot, resourcesDirectory, fileName)

	overwrite := false
	if _, err := os.Stat(filePath); !os.IsNotExist(err) {
		msg := fmt.Sprintf("There is already a file %q in the %q directory, do you want to overwrite it?", fileName, resourcesDirectory)
		if err := survey.AskOne(&survey.Confirm{Message: msg, Default: true}, &overwrite); err != nil {
			return err
		}
		if !overwrite {
			fmt.Fprintf(os.Stderr, " ⚠️  Pipeline template is not updated in \"%s/%s\"\n", resourcesDirectory, fileName)
			return nil
		}
	}

	file, err := os.Create(filePath)
	if err != nil {
		return fmt.Errorf("error creating pipeline resources: %v", err)
	}
	defer file.Close()

	err = tmpl.Execute(file, data)
	if err == nil {
		if overwrite {
			fmt.Fprintf(os.Stderr, " ✅ Pipeline template is updated in \"%s/%s\"\n", resourcesDirectory, fileName)
		} else {
			fmt.Fprintf(os.Stderr, " ✅ Pipeline template is created in \"%s/%s\"\n", resourcesDirectory, fileName)
		}
	}
	return err
}

// deleteAllPipelineTemplates deletes all templates and pipeline resources that exists for a function
// and are stored in the .tekton directory
func deleteAllPipelineTemplates(f fn.Function) string {
	err := os.RemoveAll(path.Join(f.Root, resourcesDirectory))
	if err != nil {
		return fmt.Sprintf("\n %v", err)
	}

	return ""
}

func getTaskSpec(taskYaml string) (string, error) {
	var err error
	var data map[string]any
	dec := yaml.NewDecoder(strings.NewReader(taskYaml))
	err = dec.Decode(&data)
	if err != nil {
		return "", fmt.Errorf("failed to decode task yaml: %v", err)
	}
	data = map[string]any{
		"taskSpec": data["spec"],
	}
	var buff bytes.Buffer
	enc := yaml.NewEncoder(&buff)
	enc.SetIndent(2)
	err = enc.Encode(data)
	if err != nil {
		return "", fmt.Errorf("failed to encode task yaml: %v", err)
	}
	err = enc.Close()
	if err != nil {
		return "", fmt.Errorf("failed to close task yaml encoder: %v", err)
	}
	return strings.ReplaceAll(buff.String(), "\n", "\n      "), nil
}

// createAndApplyPipelineTemplate creates and applies Pipeline template for a standard on-cluster build
// all resources are created on the fly, if there's a Pipeline defined in the project directory, it is used instead
func createAndApplyPipelineTemplate(f fn.Function, namespace string, labels map[string]string) error {
	// If Git is set up create fetch task and reference it from build task,
	// otherwise sources have been already uploaded to workspace PVC.

	// Determine if TLS verification should be skipped
	tlsVerify := "true"
	if f.RegistryInsecure || isInsecureRegistry(f.Registry) {
		tlsVerify = "false"
	}

	data := templateData{
		FunctionName: f.Name,
		Annotations:  f.Deploy.Annotations,
		Labels:       labels,
		PipelineName: getPipelineName(f),
		Registry:     f.Registry,
		TlsVerify:    tlsVerify,
	}

	for _, val := range []struct {
		ref   string
		field *string
	}{
		{getBuildpackTask(), &data.FuncBuildpacksTaskRef},
		{getS2ITask(), &data.FuncS2iTaskRef},
	} {
		ts, err := getTaskSpec(val.ref)
		if err != nil {
			return fmt.Errorf("failed to get task spec: %v", err)
		}
		*val.field = ts
	}

	var template string
	switch f.Build.Builder {
	case builders.Pack:
		template = packPipelineTemplate
	case builders.S2I:
		template = s2iPipelineTemplate
	default:
		return builders.ErrBuilderNotSupported{Builder: f.Build.Builder}
	}

	return createAndApplyResource(f.Root, pipelineFileName, template, "pipeline", getPipelineName(f), namespace, data)
}

// sourceRevision returns what the cluster fetches and what it labels the
// image with. A function read from its repository has the commit it was
// read at, so the cluster fetches exactly that. Anything else is fetched by
// the revision as configured, which git reads as the remote's default branch
// when empty, and labelled from the git working tree on disk if it has one,
// HEAD marked dirty when there are uncommitted changes, as every builder
// labels a local source.
func sourceRevision(f fn.Function) (fetch, label string) {
	if c := f.Build.Source.Commit; c != "" {
		// NewFunctionFromGit sets a full hash; the guard spares a caller
		// which set a shorter one a panic.
		label = c
		if len(label) > 7 {
			label = label[:7]
		}
		return c, label
	}
	// Only a function on disk has a working tree to label from: with no
	// Root, GitCommit would search whichever repository func runs in.
	if f.Root != "" {
		label, _ = fn.GitCommit(f.Root)
	}
	return f.Build.Source.Revision, label
}

// createAndApplyPipelineRunTemplate creates the PipelineRun of a standard on-cluster build
// it returns the name of the PipelineRun, which is new on each call, so the project directory cannot supply one:
// createAndApplyResource refuses a file whose resource has another name
// secretName is the registry Secret the build mounts its login from; empty leaves the build without one
func createAndApplyPipelineRunTemplate(f fn.Function, namespace string, labels map[string]string, secretName string) (string, error) {
	contextDir := f.Build.Source.Dir
	if contextDir == "" && f.Build.Builder == builders.S2I {
		// TODO(lkingland): could instead update S2I to interpret empty string
		// as cwd, such that builder-specific code can be kept out of here.
		contextDir = "."
	}

	buildEnvs := []string{}
	if len(f.Build.BuildEnvs) == 0 {
		buildEnvs = []string{"="}
	} else {
		for i := range f.Build.BuildEnvs {
			buildEnvs = append(buildEnvs, f.Build.BuildEnvs[i].KeyValuePair())
		}
	}

	// add BP_GO_WORKDIR for go-build buildpack
	if f.Runtime == "go" {
		buildEnvs = append(buildEnvs, "BP_GO_WORKDIR="+path.Join(fn.RunDataDir, fn.BuildDir))
	}

	s2iImageScriptsUrl := defaultS2iImageScriptsUrl
	if f.Runtime == "quarkus" {
		s2iImageScriptsUrl = quarkusS2iImageScriptsUrl
	} else if f.HasScaffolding() {
		s2iImageScriptsUrl = scaffoldedS2iImageScriptsUrl
	}

	// Determine if TLS verification should be skipped
	tlsVerify := "true"
	if f.RegistryInsecure || isInsecureRegistry(f.Registry) {
		tlsVerify = "false"
	}

	fetch, label := sourceRevision(f)

	data := templateData{
		FunctionName:  f.Name,
		Annotations:   f.Deploy.Annotations,
		Labels:        labels,
		ContextDir:    contextDir,
		FunctionImage: f.Deploy.Image,
		Registry:      f.Registry,
		BuilderImage:  getBuilderImage(f),
		BuildEnvs:     buildEnvs,

		PipelineName:    getPipelineName(f),
		PipelineRunName: getPipelineRunName(f),
		PvcName:         getPipelinePvcName(f),
		SecretName:      secretName,

		S2iImageScriptsUrl: s2iImageScriptsUrl,
		TlsVerify:          tlsVerify,
		Commit:             label,

		RepoUrl:  f.Build.Source.URL,
		Revision: fetch,
	}

	// A local function built from Git keeps its effective deployment settings.
	// Deploy-by-reference and direct uploads already carry their own config.
	if f.Root != "" && f.Build.Source.URL != "" {
		data.ApplyDeployOverrides = true
		data.Deployer = f.Deploy.Deployer
		data.ServiceAccountName = f.Deploy.ServiceAccountName
		data.ImagePullSecret = f.Deploy.ImagePullSecret
	}

	var template string
	switch f.Build.Builder {
	case builders.Pack:
		template = packRunTemplate
	case builders.S2I:
		template = s2iRunTemplate
	default:
		return "", builders.ErrBuilderNotSupported{Builder: f.Build.Builder}
	}

	return data.PipelineRunName, createAndApplyResource(f.Root, pipelineFileName, template, "pipelinerun", data.PipelineRunName, namespace, data)
}

// allows simple mocking in unit tests
var manifestivalClient = k8s.GetManifestivalClient

// createAndApplyResource tries to create and apply a resource to the k8s cluster from the input template and data,
// or from fileName in the project directory if it exists. It refuses a file whose resource is of
// another kind, name or namespace.
// An empty projectRoot (a function loaded from git) has no such directory.
// It updates a resource that exists already, but not a PipelineRun, which has to be new: for one it returns
// the cluster's error.
func createAndApplyResource(projectRoot, fileName, fileTemplate, kind, resourceName, namespace string, data interface{}) error {
	var source manifestival.Source

	filePath := path.Join(projectRoot, resourcesDirectory, fileName)
	if _, err := os.Stat(filePath); projectRoot != "" && !os.IsNotExist(err) {
		source = manifestival.Path(filePath)
	} else {
		tmpl, err := template.New("template").Parse(fileTemplate)
		if err != nil {
			return fmt.Errorf("error parsing template: %v", err)
		}

		var buf bytes.Buffer
		err = tmpl.Execute(&buf, data)
		if err != nil {
			return fmt.Errorf("error executing template: %v", err)
		}
		source = manifestival.Reader(&buf)
	}

	client, err := manifestivalClient()
	if err != nil {
		return fmt.Errorf("error generating template: %v", err)
	}

	m, err := manifestival.ManifestFrom(source, manifestival.UseClient(client))
	if err != nil {
		return fmt.Errorf("error generating template: %v", err)
	}

	resources := m.Resources()
	if len(resources) != 1 {
		return fmt.Errorf("error creating pipeline resources: there could be only a single resource in the template file %q", filePath)
	}

	if strings.ToLower(resources[0].GetKind()) != kind {
		return fmt.Errorf("error creating pipeline resources: expected resource kind in file %q is %q, but got %q", filePath, kind, resources[0].GetKind())
	}

	existingResourceName := resources[0].GetName()
	if existingResourceName != resourceName {
		return fmt.Errorf("error creating pipeline resources: expected resource name in file %q is %q, but got %q", filePath, resourceName, existingResourceName)
	}

	if resources[0].GetNamespace() != "" && resources[0].GetNamespace() != namespace {
		return fmt.Errorf("error creating pipeline resources: expected resource namespace in file %q is %q, but got %q", filePath, namespace, resources[0].GetNamespace())
	}

	m, err = m.Transform(manifestival.InjectNamespace(namespace))
	if err != nil {
		fmt.Fprintf(os.Stderr, "error processing template: %v", err)
		return err
	}

	if kind == "pipelinerun" {
		return m.Client.Create(&m.Resources()[0])
	}
	return m.Apply()
}
