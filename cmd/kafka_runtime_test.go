package cmd

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestKafkaRuntimeCommand ensures `func run` starts the Kafka runtime by
// running this executable's hidden command, through the words of the root
// command's invocation when inlined into kn, unless FUNC_KAFKA_RUNTIME_BINARY
// names an executable to run instead.
func TestKafkaRuntimeCommand(t *testing.T) {
	t.Setenv(kafkaRuntimeBinaryEnv, "")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]string{
		"func":    {exe, "kafka-runtime"},
		"kn func": {exe, "func", "kafka-runtime"},
	} {
		root := NewRootCmd(RootCommandConfig{Name: name})
		got, err := kafkaRuntimeCommand(root)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("root %q: got %q, want %q", name, got, want)
		}
		// The words after the executable lead to the hidden command.
		sub, rest, err := root.Find(got[len(strings.Fields(name)):])
		if err != nil || sub.Name() != kafkaRuntimeCmdName || len(rest) != 0 || !sub.Hidden {
			t.Errorf("root %q: %q does not run the hidden %v command (found %v, rest %q, err %v)", name, got[1:], kafkaRuntimeCmdName, sub.Name(), rest, err)
		}
	}

	// A root without a name does not make it panic.
	if got, err := kafkaRuntimeCommand(NewRootCmd(RootCommandConfig{})); err != nil || !reflect.DeepEqual(got, []string{exe, kafkaRuntimeCmdName}) {
		t.Errorf("root without a name: got %q (%v), want %q", got, err, []string{exe, kafkaRuntimeCmdName})
	}

	t.Setenv(kafkaRuntimeBinaryEnv, "/opt/fkafka-runtime")
	got, err := kafkaRuntimeCommand(NewRootCmd(RootCommandConfig{Name: "func"}))
	if err != nil || !reflect.DeepEqual(got, []string{"/opt/fkafka-runtime"}) {
		t.Fatalf("got %q (%v), want the executable named by %v", got, err, kafkaRuntimeBinaryEnv)
	}
}

// TestKafkaRuntimeCmd ensures the hidden command runs the Kafka runtime: with
// no brokers configured, the runtime, once the function target answers, fails
// as it does in the sidecar.
func TestKafkaRuntimeCmd(t *testing.T) {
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

	root := NewRootCmd(RootCommandConfig{Name: "func"})
	root.SetArgs([]string{kafkaRuntimeCmdName})
	done := make(chan error, 1)
	go func() { done <- root.Execute() }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "KAFKA_BROKERS") {
			t.Fatalf("expected the runtime to fail for want of KAFKA_BROKERS, got %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the Kafka runtime did not fail without brokers")
	}
}

// TestCanceledOnEOF ensures the runtime's context ends once its stdin closes,
// which happens however func run exits, and not on input before that.
func TestCanceledOnEOF(t *testing.T) {
	r, w := io.Pipe()
	ctx := canceledOnEOF(r)
	if _, err := w.Write([]byte("input")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
		t.Fatal("canceled before stdin closed")
	case <-time.After(100 * time.Millisecond):
	}
	_ = w.Close()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("not canceled once stdin closed")
	}
}
