package k8s_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"knative.dev/func/pkg/k8s"
)

// TestUploadToVolume_DeletesPodAfterCancel ensures the uploader pod is
// deleted when the upload is canceled after the pod was created.
func TestUploadToVolume_DeletesPodAfterCancel(t *testing.T) {
	const podsPath = "/api/v1/namespaces/test-ns/pods"
	t.Cleanup(k8s.SetOpenShiftForTest(false, nil))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	created := make(chan struct{})
	deleted := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == podsPath && r.URL.Query().Get("watch") == "true":
			// The readiness watch: report nothing until the client stops it.
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case r.Method == http.MethodPost && r.URL.Path == podsPath:
			// Echo the pod back in the encoding the client sent it in.
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", r.Header.Get("Content-Type"))
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(body)
			close(created)
			cancel() // interrupt the upload once the server has the pod
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, podsPath+"/"):
			deleted <- strings.TrimPrefix(r.URL.Path, podsPath+"/")
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Success"}`))
		default:
			http.Error(w, "unexpected request", http.StatusNotFound)
		}
	}))
	defer server.Close()

	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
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
current-context: test
`, server.URL)
	if err := os.WriteFile(kubeconfig, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", kubeconfig)

	err := k8s.UploadToVolume(ctx, strings.NewReader(""), "test-claim", "test-ns")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected a canceled upload, got %v", err)
	}

	select {
	case <-created:
	default:
		t.Fatal("uploader pod was not created")
	}
	select {
	case name := <-deleted:
		if !strings.HasPrefix(name, "volume-uploader-") {
			t.Fatalf("deleted pod %q, want the uploader pod", name)
		}
	default:
		t.Fatal("uploader pod was not deleted")
	}
}
