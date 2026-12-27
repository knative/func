package main

import (
	"os"

	fn "knative.dev/func/pkg/functions"
)

// applyDeployOverrides applies local deployment settings after loading Git's
// func.yaml. The marker distinguishes an empty override from no override.
func applyDeployOverrides(f fn.Function) fn.Function {
	if os.Getenv("FUNC_APPLY_DEPLOY_OVERRIDES") == "true" {
		f.Deployer = os.Getenv("FUNC_DEPLOYER")
		f.Deploy.ServiceAccountName = os.Getenv("FUNC_SERVICE_ACCOUNT_NAME")
		f.Deploy.ImagePullSecret = os.Getenv("FUNC_IMAGE_PULL_SECRET")
	}
	return f
}
