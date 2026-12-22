package cluster

import (
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
)

// TestRegistryDeployment_ImageNotDockerHub ensures that the in-cluster
// registry image is not pulled from docker.io. See issue #2720.
func TestRegistryDeployment_ImageNotDockerHub(t *testing.T) {
	for _, c := range registryDeployment().Spec.Template.Spec.Containers {
		ref, err := name.ParseReference(c.Image)
		if err != nil {
			t.Fatal(err)
		}
		if ref.Context().RegistryStr() == name.DefaultRegistry {
			t.Errorf("container %q image %q is pulled from docker.io", c.Name, c.Image)
		}
	}
}
