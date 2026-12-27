//go:build exclude_graphdriver_btrfs || !cgo

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	servingv1 "knative.dev/serving/pkg/apis/serving/v1"

	fn "knative.dev/func/pkg/functions"
)

// Exercise deploy itself so forgetting to apply the overrides after reading
// func.yaml cannot be hidden by tests of applyDeployOverrides alone.
func TestDeployAppliesOverrides(t *testing.T) {
	for _, tt := range []struct {
		name, marker, local, committedDeployer, want string
	}{
		{"local values and deployer", "true", "local", "raw", "local"},
		{"clear committed values", "true", "", "knative", ""},
		{"disabled", "false", "local", "knative", "committed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const namespace = "test"
			const stopped = "stopped after capturing the Service"
			created := make(chan servingv1.Service, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				var body any
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/apis/serving.knative.dev/v1":
					body = metav1.APIResourceList{
						TypeMeta:     metav1.TypeMeta{APIVersion: "v1", Kind: "APIResourceList"},
						GroupVersion: "serving.knative.dev/v1",
						APIResources: []metav1.APIResource{{Name: "services", Namespaced: true, Kind: "Service"}},
					}
				case r.Method == http.MethodPost && r.URL.Path == "/apis/serving.knative.dev/v1/namespaces/test/services":
					var service servingv1.Service
					if err := json.NewDecoder(r.Body).Decode(&service); err != nil {
						t.Errorf("decoding Service: %v", err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					created <- service
					// Stop before readiness polling; the real deployer has already
					// generated and submitted the resource we want to inspect.
					w.WriteHeader(http.StatusForbidden)
					body = metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: "Failure", Reason: metav1.StatusReasonForbidden, Code: http.StatusForbidden, Message: stopped}
				case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/test/serviceaccounts/"):
					body = corev1.ServiceAccount{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"}, ObjectMeta: metav1.ObjectMeta{Name: filepath.Base(r.URL.Path)}}
				case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/test/secrets/"):
					body = corev1.Secret{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"}, ObjectMeta: metav1.ObjectMeta{Name: filepath.Base(r.URL.Path)}, Type: corev1.SecretTypeDockerConfigJson, Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)}}
				case r.URL.Path == "/v2/":
					body = map[string]any{}
				case r.Method == http.MethodHead && strings.HasPrefix(r.URL.Path, "/v2/"):
					w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
					w.Header().Set("Docker-Content-Digest", "sha256:"+strings.Repeat("0", 64))
					w.Header().Set("Content-Length", "2")
					return
				default:
					w.WriteHeader(http.StatusNotFound)
					body = metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: "Failure", Reason: metav1.StatusReasonNotFound, Code: http.StatusNotFound}
				}
				if err := json.NewEncoder(w).Encode(body); err != nil {
					t.Errorf("encoding API response: %v", err)
				}
			}))
			defer server.Close()

			root := t.TempDir()
			kubeconfig := filepath.Join(t.TempDir(), "config")
			config := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: test
  cluster:
    server: %s
contexts:
- name: test
  context:
    cluster: test
    user: test
    namespace: test
current-context: test
users:
- name: test
  user: {}
`, server.URL)
			if err := os.WriteFile(kubeconfig, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("KUBECONFIG", kubeconfig)
			t.Setenv("KUBERNETES_SERVICE_HOST", "")
			t.Setenv("FUNC_APPLY_DEPLOY_OVERRIDES", tt.marker)
			t.Setenv("FUNC_DEPLOYER", "knative")
			t.Setenv("FUNC_SERVICE_ACCOUNT_NAME", tt.local)
			t.Setenv("FUNC_IMAGE_PULL_SECRET", tt.local)
			f := fn.Function{Root: root, Name: "test", Runtime: "go", Namespace: namespace, Deployer: tt.committedDeployer, RegistryInsecure: true}
			f.Image = strings.TrimPrefix(server.URL, "http://") + "/function:latest"
			f.Deploy.ServiceAccountName = "committed"
			f.Deploy.ImagePullSecret = "committed"
			if err := f.Write(); err != nil {
				t.Fatal(err)
			}
			args := os.Args
			os.Args = []string{"deploy", root}
			t.Cleanup(func() { os.Args = args })
			t.Chdir(t.TempDir()) // isolate the optional image-digest file
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if err := deploy(ctx); err == nil || !strings.Contains(err.Error(), stopped) {
				t.Fatalf("expected to reach Service creation, got %v", err)
			}
			select {
			case service := <-created:
				spec := service.Spec.Template.Spec
				if spec.ServiceAccountName != tt.want {
					t.Errorf("serviceAccountName = %q, want %q", spec.ServiceAccountName, tt.want)
				}
				if tt.want == "" {
					if len(spec.ImagePullSecrets) != 0 {
						t.Errorf("imagePullSecrets = %v, want none", spec.ImagePullSecrets)
					}
				} else if len(spec.ImagePullSecrets) != 1 || spec.ImagePullSecrets[0].Name != tt.want {
					t.Errorf("imagePullSecrets = %v, want [%s]", spec.ImagePullSecrets, tt.want)
				}
			default:
				t.Fatal("no Knative Service was submitted")
			}
		})
	}
}
