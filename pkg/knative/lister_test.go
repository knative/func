package knative

import (
	"testing"

	"knative.dev/func/pkg/deployer"
	"knative.dev/func/pkg/k8s/labels"
	servingapi "knative.dev/serving/pkg/apis/serving/v1"
)

func TestIsFunctionService(t *testing.T) {
	tests := []struct {
		name        string
		labels      map[string]string
		annotations map[string]string
		want        bool
	}{
		{
			name:   "function service with default deployer",
			labels: map[string]string{labels.FunctionNameKey: "hello"},
			want:   true,
		},
		{
			name:   "function service explicitly using knative deployer",
			labels: map[string]string{labels.FunctionNameKey: "hello"},
			annotations: map[string]string{
				deployer.DeployerNameAnnotation: KnativeDeployerName,
			},
			want: true,
		},
		{
			name:   "ordinary knative service",
			labels: map[string]string{"app": "hello"},
			want:   false,
		},
		{
			name: "runtime label without function name",
			labels: map[string]string{
				labels.FunctionRuntimeKey: "go",
			},
			want: false,
		},
		{
			name:   "empty function name label",
			labels: map[string]string{labels.FunctionNameKey: ""},
			want:   false,
		},
		{
			name:   "function labels for another deployer",
			labels: map[string]string{labels.FunctionNameKey: "hello"},
			annotations: map[string]string{
				deployer.DeployerNameAnnotation: "keda",
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := servingapi.Service{}
			service.Labels = tt.labels
			service.Annotations = tt.annotations
			if got := isFunctionService(service); got != tt.want {
				t.Errorf("isFunctionService() = %v, want %v", got, tt.want)
			}
		})
	}

	if isFunctionService(servingapi.Service{}) {
		t.Error("isFunctionService(empty service) = true, want false")
	}
}
