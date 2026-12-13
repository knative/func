package k8s_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"

	"knative.dev/func/pkg/k8s"
)

// TestListNamesIfConnectedRefused ensures the IfConnected listers treat a
// cluster that refuses connections as not connected on every platform.
func TestListNamesIfConnectedRefused(t *testing.T) {
	// A local port with nothing listening refuses connections.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()

	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	config := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: test
  cluster:
    server: http://%s
contexts:
- name: test
  context:
    cluster: test
    user: test
current-context: test
users:
- name: test
  user: {}
`, addr)
	if err := os.WriteFile(kubeconfig, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", kubeconfig)

	for name, list := range map[string]func(context.Context, string) ([]string, error){
		"configmaps": k8s.ListConfigMapsNamesIfConnected,
		"secrets":    k8s.ListSecretsNamesIfConnected,
		"pvcs":       k8s.ListPersistentVolumeClaimsNamesIfConnected,
	} {
		t.Run(name, func(t *testing.T) {
			names, err := list(t.Context(), "default")
			if err != nil {
				t.Fatalf("expected no error for a refused connection, got %v", err)
			}
			if len(names) != 0 {
				t.Fatalf("expected no names, got %v", names)
			}
		})
	}
}
