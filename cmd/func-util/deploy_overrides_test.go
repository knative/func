package main

import (
	"testing"

	fn "knative.dev/func/pkg/functions"
)

func TestApplyDeployOverrides(t *testing.T) {
	for _, enabled := range []string{"", "false", "true"} {
		for _, value := range []string{"local", ""} {
			t.Run(enabled+"/"+value, func(t *testing.T) {
				t.Setenv("FUNC_APPLY_DEPLOY_OVERRIDES", enabled)
				t.Setenv("FUNC_DEPLOYER", value)
				t.Setenv("FUNC_SERVICE_ACCOUNT_NAME", value)
				t.Setenv("FUNC_IMAGE_PULL_SECRET", value)
				f := fn.Function{Deployer: "knative"}
				f.Deploy.ServiceAccountName = "committed"
				f.Deploy.ImagePullSecret = "committed"
				got := applyDeployOverrides(f)
				want := f
				if enabled == "true" {
					want.Deployer = value
					want.Deploy.ServiceAccountName = value
					want.Deploy.ImagePullSecret = value
				}
				if got.Deployer != want.Deployer || got.Deploy.ServiceAccountName != want.Deploy.ServiceAccountName || got.Deploy.ImagePullSecret != want.Deploy.ImagePullSecret {
					t.Fatalf("overrides lost or applied without marker: %+v", got.Deploy)
				}
			})
		}
	}
}
