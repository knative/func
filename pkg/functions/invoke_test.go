package functions

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestInvoke_CloudEventResult ensures that invoking with the cloudevent format
// returns an error when the function rejects the event, whether or not the
// response is itself an event, and succeeds on any 2xx response.
func TestInvoke_CloudEventResult(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		eventBody bool
		wantErr   bool
	}{
		{"200 with event", http.StatusOK, true, false},
		{"200 without event", http.StatusOK, false, false},
		{"204", http.StatusNoContent, false, false},
		{"400 without event", http.StatusBadRequest, false, true},
		{"500 with event", http.StatusInternalServerError, true, true},
		{"500 without event", http.StatusInternalServerError, false, true},
	}
	for _, method := range []string{http.MethodPost, http.MethodGet} {
		for _, tt := range tests {
			t.Run(method+" "+tt.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != method {
						t.Errorf("expected request method %v, got %v", method, r.Method)
					}
					if tt.eventBody {
						w.Header().Set("Ce-Specversion", "1.0")
						w.Header().Set("Ce-Id", "response-id")
						w.Header().Set("Ce-Source", "/test")
						w.Header().Set("Ce-Type", "test.response")
					}
					w.WriteHeader(tt.status)
				}))
				defer server.Close()

				body, err := invokeCloudEvent(t, server.URL, method)
				if !tt.wantErr {
					if err != nil {
						t.Fatalf("unexpected error: %v", err)
					}
					if tt.eventBody && !strings.Contains(body, "response-id") {
						t.Fatalf("expected the response event, got %q", body)
					}
					return
				}
				if err == nil {
					t.Fatalf("expected an error for HTTP %d, got nil", tt.status)
				}
				if want := fmt.Sprintf("(HTTP %d)", tt.status); !strings.Contains(err.Error(), want) {
					t.Fatalf("expected error to contain %q, got: %v", want, err)
				}
			})
		}
	}
}

// TestInvoke_CloudEventConnectionFailure ensures that failing to reach the
// function is an error. The CloudEvents SDK reports this as a NACK.
func TestInvoke_CloudEventConnectionFailure(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close() // nothing is listening on the URL any more

	for _, method := range []string{http.MethodPost, http.MethodGet} {
		t.Run(method, func(t *testing.T) {
			if _, err := invokeCloudEvent(t, server.URL, method); err == nil {
				t.Fatal("expected an error when the function is unreachable, got nil")
			}
		})
	}
}

func invokeCloudEvent(t *testing.T, url, method string) (string, error) {
	t.Helper()
	m := NewInvokeMessage()
	m.Format = "cloudevent"
	m.RequestType = method
	_, body, err := invoke(t.Context(), &Client{transport: http.DefaultTransport}, Function{}, url, m, false)
	return body, err
}
