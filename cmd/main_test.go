package cmd

import (
	"context"
	"io"
	"os"
	"testing"

	fn "knative.dev/func/pkg/functions"
)

func TestMain(m *testing.M) {
	// Unit tests have no cluster: the test KUBECONFIG names one that does not
	// exist. Keep deploys from asking it what it has installed. Tests of the
	// precheck's wiring replace this stub; pkg/k8s tests the precheck itself.
	clusterPrecheck = func(context.Context, io.Writer, fn.Function, string) error { return nil }
	os.Exit(m.Run())
}
