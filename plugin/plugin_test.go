package plugin

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestFuncVersion ensures kn reports the version of the func module it was
// built with, not that of a module whose path merely starts the same, such as
// the Kafka runtime func depends on, which sorts after it.
func TestFuncVersion(t *testing.T) {
	info := &debug.BuildInfo{Deps: []*debug.Module{
		{Path: "knative.dev/client/pkg", Version: "v0.0.0-20261110135620-8f0ac119c59f", Sum: "h1:client"},
		{Path: "knative.dev/func", Version: "v0.48.0", Sum: "h1:func"},
		{Path: "knative.dev/func-adapter-kafka", Version: "v0.2.0", Sum: "h1:adapter"},
	}}
	got := funcVersion(info)
	if got.Vers != "v0.48.0" || got.Hash != "h1:func" {
		t.Errorf("got version %q (%q), want v0.48.0 (h1:func)", got.Vers, got.Hash)
	}

	if got := funcVersion(nil); got.Vers != "" || got.Hash != "" {
		t.Errorf("got version %q (%q) without build information, want none", got.Vers, got.Hash)
	}
}

// TestExecute_KafkaRuntime ensures the hidden kafka-runtime command, which
// func run inlined into kn starts as `kn func kafka-runtime`, is reached
// through the plugin and runs the Kafka runtime.
func TestExecute_KafkaRuntime(t *testing.T) {
	function := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(function.Close)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := l.Addr().String()
	_ = l.Close()
	t.Setenv("FUNCTION_TARGET", function.URL)
	t.Setenv("LISTEN_ADDRESS", listen)
	t.Setenv("KAFKA_BROKERS", "")
	// The runtime registers for SIGINT and SIGTERM in this process and never
	// lets go of them; restore their default, so Ctrl-C still stops the tests.
	t.Cleanup(func() { signal.Reset(os.Interrupt, syscall.SIGTERM) })

	done := make(chan error, 1)
	go func() { done <- (&funcPlugin{}).Execute([]string{"kafka-runtime"}) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "KAFKA_BROKERS") {
			t.Fatalf("expected the runtime to fail for want of KAFKA_BROKERS, got %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the Kafka runtime did not fail without brokers")
	}
}
