//go:build !windows

package app

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"
)

// mainArgsEnv, when set, makes this test binary run Main with these
// arguments instead of the tests, as the func binary.
const mainArgsEnv = "FUNC_TEST_APP_MAIN_ARGS"

// TestMain_KafkaRuntimeSecondInterrupt ensures the Kafka runtime run by the
// hidden kafka-runtime command keeps shutting down on a second interrupt, as
// the standalone runtime does, rather than Main exiting at once: Ctrl-C
// delivers two, one from the terminal and one from func run stopping it.
func TestMain_KafkaRuntimeSecondInterrupt(t *testing.T) {
	if args := os.Getenv(mainArgsEnv); args != "" {
		os.Args = []string{"func", args}
		Main()
		return
	}

	// A broker that accepts connections and never answers, so the runtime is
	// still connecting, and still shutting down, when interrupted.
	broker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	connected := make(chan struct{}, 1)
	accepting := make(chan struct{})
	go func() {
		defer close(accepting)
		var conns []net.Conn
		defer func() {
			for _, c := range conns {
				_ = c.Close()
			}
		}()
		for {
			c, err := broker.Accept()
			if err != nil {
				return
			}
			conns = append(conns, c)
			select {
			case connected <- struct{}{}:
			default:
			}
		}
	}()
	t.Cleanup(func() {
		_ = broker.Close()
		<-accepting
	})
	function := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(function.Close)

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestMain_KafkaRuntimeSecondInterrupt$")
	cmd.Env = append(os.Environ(),
		mainArgsEnv+"=kafka-runtime",
		"KAFKA_BROKERS="+broker.Addr().String(),
		"KAFKA_TOPIC=my-topic",
		"KAFKA_CONSUMER_GROUP=my-group",
		"FUNCTION_TARGET="+function.URL,
		"LISTEN_ADDRESS=127.0.0.1:0")
	if testing.Verbose() {
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var waitErr error
	exited := make(chan struct{})
	go func() {
		waitErr = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
	})

	// Connecting to the broker, the runtime has set up its signal handling.
	select {
	case <-connected:
	case <-exited:
		t.Fatalf("the Kafka runtime exited before connecting to the broker: %v", waitErr)
	case <-time.After(30 * time.Second):
		t.Fatal("the Kafka runtime did not connect to the broker")
	}

	for range 2 {
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	// The broker never answers, so a graceful shutdown outlasts the wait: any
	// exit within it, by status or by signal, cut the shutdown short.
	select {
	case <-exited:
		t.Fatalf("the Kafka runtime exited on the second interrupt instead of shutting down: %v", waitErr)
	case <-time.After(time.Second):
	}
}
