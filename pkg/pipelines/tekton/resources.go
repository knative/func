package tekton

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"

	"knative.dev/func/pkg/builders"
	"knative.dev/func/pkg/buildpacks"
	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/s2i"
)

func deletePipelines(ctx context.Context, namespace string, listOptions metav1.ListOptions) (err error) {
	if namespace == "" {
		return errors.New("delete pipeline: namespace required")
	}
	client, err := NewTektonClient(namespace)
	if err != nil {
		return
	}

	return client.Pipelines(namespace).DeleteCollection(ctx, metav1.DeleteOptions{}, listOptions)
}

func deletePipelineRuns(ctx context.Context, namespace string, listOptions metav1.ListOptions) (err error) {
	if namespace == "" {
		return errors.New("delete pipeline run: namespace required")
	}
	client, err := NewTektonClient(namespace)
	if err != nil {
		return
	}

	return client.PipelineRuns(namespace).DeleteCollection(ctx, metav1.DeleteOptions{}, listOptions)
}

// guilderImage returns the builder image to use when building the Function
// with the Pack strategy if it can be calculated (the Function has a defined
// language runtime.  Errors are checked elsewhere, so at this level they
// manifest as an inability to get a builder image = empty string.
func getBuilderImage(f fn.Function) (name string) {
	if f.Build.Builder == builders.S2I {
		name, _ = s2i.BuilderImage(f, builders.S2I)
	} else {
		name, _ = buildpacks.BuilderImage(f, builders.Pack)
	}
	return
}

func getPipelineName(f fn.Function) string {
	var source string
	if f.Build.Source.URL == "" {
		source = "upload"
	} else {
		source = "git"
	}

	// Kubernetes resource names must be <= 63 characters (RFC 1123)
	fullIdentifier := fmt.Sprintf("%s-%s-%s", f.Name, f.Build.Builder, source)
	hash := sha256.Sum256([]byte(fullIdentifier))
	shortHash := hex.EncodeToString(hash[:4]) // Use first 8 characters
	return fmt.Sprintf("func-%s-%s-%s", shortHash, f.Build.Builder, source)
}

// getPipelineRunName returns a name for a new PipelineRun of f's build, with a
// random suffix. The cluster could generate it from a generateName, but
// manifestival, which creates the run, does not return the name generated.
func getPipelineRunName(f fn.Function) string {
	return fmt.Sprintf("%s-run-%s", getPipelineName(f), rand.String(5))
}

func getPipelinePvcName(f fn.Function) string {
	return fmt.Sprintf("%s-pvc", getPipelineName(f))
}
