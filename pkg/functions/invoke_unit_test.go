package functions

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func Test_newCloudEvent(t *testing.T) {
	t.Run("defaults empty ID and populates attributes and extensions", func(t *testing.T) {
		msg := InvokeMessage{
			Source:     "/test/source",
			Type:       "test.type",
			Extensions: map[string]string{"myext": "myval", "ext2": "v2"},
		}
		evt, err := newCloudEvent(msg)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if evt.ID() == "" {
			t.Fatal("expected generated event ID when InvokeMessage.ID is empty")
		}
		if evt.Source() != msg.Source {
			t.Errorf("expected source %q, got %q", msg.Source, evt.Source())
		}
		if evt.Type() != msg.Type {
			t.Errorf("expected type %q, got %q", msg.Type, evt.Type())
		}
		if got := evt.Extensions()["myext"]; got != "myval" {
			t.Errorf("expected extension myext=%q, got %v", "myval", got)
		}
		if got := evt.Extensions()["ext2"]; got != "v2" {
			t.Errorf("expected extension ext2=%q, got %v", "v2", got)
		}
	})

	invalidCases := []struct {
		name string
		key  string
		want string
	}{
		{"empty key", "", "lower-case letters"},
		{"hyphen in key", "bad-key", "lower-case letters"},
		{"uppercase in key", "BadKey", "lower-case letters"},
		{"underscore in key", "bad_key", "lower-case letters"},
		{"reserved id", "id", "reserved CloudEvents context attribute"},
		{"reserved source", "source", "reserved CloudEvents context attribute"},
		{"reserved type", "type", "reserved CloudEvents context attribute"},
		{"reserved datacontenttype", "datacontenttype", "reserved CloudEvents context attribute"},
		{"reserved specversion", "specversion", "reserved CloudEvents context attribute"},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			msg := NewInvokeMessage()
			msg.Extensions = map[string]string{tc.key: "value"}
			_, err := newCloudEvent(msg)
			if err == nil {
				t.Fatalf("expected error for extension key %q, got nil", tc.key)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected error containing %q, got %q", tc.want, err.Error())
			}
		})
	}
}

func Test_sendCloudEventMethodsAndExtensions(t *testing.T) {
	for _, method := range []string{"POST", "GET"} {
		t.Run(method, func(t *testing.T) {
			var (
				gotMethod string
				gotID     string
				gotExt    string
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotID = r.Header.Get("Ce-Id")
				gotExt = r.Header.Get("Ce-Myext")
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()

			msg := InvokeMessage{
				Source:      DefaultInvokeSource,
				Type:        DefaultInvokeType,
				ContentType: DefaultInvokeContentType,
				Data:        []byte(DefaultInvokeData),
				RequestType: method,
				Format:      "cloudevent",
				Extensions:  map[string]string{"myext": "myvalue"},
			}

			client := &Client{transport: http.DefaultTransport}
			_, _, err := invoke(t.Context(), client, Function{}, srv.URL, msg, false)
			if err != nil {
				t.Fatalf("unexpected invoke error for %s: %v", method, err)
			}
			if gotMethod != method {
				t.Errorf("expected HTTP method %q, got %q", method, gotMethod)
			}
			if gotID == "" {
				t.Error("expected non-empty Ce-Id header")
			}
			if gotExt != "myvalue" {
				t.Errorf("expected Ce-Myext=%q, got %q", "myvalue", gotExt)
			}
		})
	}
}
