package functions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const (
	// fakeKafkaRuntimeEnv, when set, makes this test binary act as a fake Kafka
	// runtime instead of running tests (see TestMain); its value selects the
	// fake's behavior (see fakeKafkaRuntime).
	fakeKafkaRuntimeEnv = "FUNC_TEST_FAKE_KAFKA_RUNTIME"

	// fakeKafkaRuntimeEnvFile names the file the fake records its environment in.
	fakeKafkaRuntimeEnvFile = "FUNC_TEST_FAKE_KAFKA_RUNTIME_ENV_FILE"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeKafkaRuntimeEnv); mode != "" {
		os.Exit(fakeKafkaRuntime(mode))
	}
	os.Exit(m.Run())
}

// fakeKafkaRuntime stands in for the Kafka runtime. It records its environment
// and then, per mode:
//
//	ready    serves readiness 200 until interrupted
//	unready  serves readiness 503 until interrupted
//	deaf     serves readiness 200, ignoring interrupts
//	exit     exits 3 at once, as the runtime does when it cannot reach Kafka
//	crash    serves readiness 200, then exits 2 shortly after first probed
//
// Like func's own runtime, it also stops once its stdin closes when asked to
// (KafkaRuntimeStopOnStdinEOFEnv).
func fakeKafkaRuntime(mode string) int {
	if f := os.Getenv(fakeKafkaRuntimeEnvFile); f != "" {
		if err := os.WriteFile(f, []byte(strings.Join(os.Environ(), "\n")), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	fmt.Println("fake runtime starting")
	if mode == "exit" {
		fmt.Fprintln(os.Stderr, "fake runtime: cannot reach brokers")
		return 3
	}

	l, err := net.Listen("tcp", os.Getenv("LISTEN_ADDRESS"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var crash sync.Once
	http.HandleFunc("/health/readiness", func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "unready":
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case "crash":
			crash.Do(func() { time.AfterFunc(200*time.Millisecond, func() { os.Exit(2) }) })
		}
		w.WriteHeader(http.StatusOK)
	})
	go func() { _ = http.Serve(l, nil) }()

	sigs := make(chan os.Signal, 1)
	if mode == "deaf" {
		signal.Ignore(os.Interrupt, syscall.SIGTERM)
	} else {
		signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	}
	stdinClosed := make(chan struct{})
	if os.Getenv(KafkaRuntimeStopOnStdinEOFEnv) != "" {
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			close(stdinClosed)
		}()
	}
	select {
	case <-sigs:
	case <-stdinClosed:
	}
	return 0
}

// useFakeKafkaRuntime returns a command running this test binary as a fake
// Kafka runtime in the given mode, and the path of the file in which the fake
// records its environment.
func useFakeKafkaRuntime(t *testing.T, mode string) (command []string, envFile string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	envFile = filepath.Join(t.TempDir(), "env")
	t.Setenv(fakeKafkaRuntimeEnv, mode)
	t.Setenv(fakeKafkaRuntimeEnvFile, envFile)
	return []string{exe}, envFile
}

// newKafkaJob returns a job for a function consuming per k, as a runner would
// return it, and a flag set once the job's (function's) stop is invoked. The
// function is an HTTP server answering every request.
func newKafkaJob(t *testing.T, k *KafkaConfig) (*Job, *atomic.Bool) {
	t.Helper()
	function := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(function.Close)
	_, port, err := net.SplitHostPort(function.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	stopped := &atomic.Bool{}
	job := &Job{
		Function: Function{Root: t.TempDir(), Runtime: "go", Run: RunSpec{Kafka: k}},
		Host:     "127.0.0.1",
		Port:     port,
		Errors:   make(chan error, 1),
		onStop:   func() error { stopped.Store(true); return nil },
	}
	return job, stopped
}

func kafkaConfig() *KafkaConfig {
	return &KafkaConfig{Brokers: "broker:9092", Topic: "my-topic", ConsumerGroup: "my-group"}
}

// readEnvFile returns the environment recorded by the fake runtime.
func readEnvFile(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, e := range strings.Split(string(data), "\n") {
		k, v, _ := strings.Cut(e, "=")
		env[k] = v
	}
	return env
}

// TestStartKafkaRuntime_Ready ensures the runtime is started configured to
// deliver to the function, that the job then stops it ahead of the function,
// and that a requested stop is not reported as a failure.
func TestStartKafkaRuntime_Ready(t *testing.T) {
	rt, envFile := useFakeKafkaRuntime(t, "ready")
	// Configuration in the user's shell must not reach the runtime: like the
	// sidecar, it is configured by run.kafka alone.
	t.Setenv("KAFKA_SASL_PASSWORD", "from-the-shell")
	t.Setenv("FUNCTION_DELIVERY_RETRY", "7")

	kafka := kafkaConfig()
	kafka.SecurityProtocol = "SSL"
	kafka.TLS = &KafkaTLS{CACert: filepath.Join("certs", "ca.pem")} // relative to the function
	job, functionStopped := newKafkaJob(t, kafka)
	// Stopping the function notes whether the runtime still serves by then.
	var listen string // the runtime's health address, once it has started
	var runtimeUpAtFunctionStop atomic.Bool
	stopFunction := job.onStop
	job.onStop = func() error {
		if res, err := http.Get("http://" + listen + readinessEndpoint); err == nil {
			res.Body.Close()
			runtimeUpAtFunctionStop.Store(true)
		}
		return stopFunction()
	}
	if err := startKafkaRuntime(t.Context(), job, 30*time.Second, rt); err != nil {
		t.Fatal(err)
	}

	env := readEnvFile(t, envFile)
	listen = env["LISTEN_ADDRESS"]
	for k, v := range map[string]string{
		"FUNCTION_TARGET":      "http://127.0.0.1:" + job.Port + "/",
		"KAFKA_BROKERS":        "broker:9092",
		"KAFKA_TOPIC":          "my-topic",
		"KAFKA_CONSUMER_GROUP": "my-group",
		"KAFKA_TLS_CA_CERT":    filepath.Join(job.Function.Root, "certs", "ca.pem"),
	} {
		if env[k] != v {
			t.Errorf("runtime env %v=%q, want %q", k, env[k], v)
		}
	}
	for _, k := range []string{"KAFKA_SASL_PASSWORD", "FUNCTION_DELIVERY_RETRY"} {
		if v, ok := env[k]; ok {
			t.Errorf("runtime env has %v=%q inherited from the shell", k, v)
		}
	}
	host, port, err := net.SplitHostPort(env["LISTEN_ADDRESS"])
	if err != nil || host != "127.0.0.1" || port == job.Port {
		t.Fatalf("runtime LISTEN_ADDRESS=%q, want a loopback address on a port other than the function's", env["LISTEN_ADDRESS"])
	}

	if err := job.Stop(); err != nil {
		t.Fatal(err)
	}
	if !functionStopped.Load() {
		t.Error("stopping the job did not stop the function")
	}
	if runtimeUpAtFunctionStop.Load() {
		t.Error("the function was stopped while the Kafka runtime was still serving, not after it")
	}
	select {
	case err := <-job.Errors:
		t.Fatalf("a requested stop was reported as a runtime error: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestStartKafkaRuntime_StopsOnStdinEOF ensures the runtime is asked to stop
// once its stdin closes, and that stopping the job closes it: func's own
// runtime then stops on every platform, Windows included, which cannot
// interrupt it. (The OS closes the pipe when func dies, too.)
func TestStartKafkaRuntime_StopsOnStdinEOF(t *testing.T) {
	rt, envFile := useFakeKafkaRuntime(t, "deaf")
	job, _ := newKafkaJob(t, kafkaConfig())
	if err := startKafkaRuntime(t.Context(), job, 30*time.Second, rt); err != nil {
		t.Fatal(err)
	}
	if env := readEnvFile(t, envFile); env[KafkaRuntimeStopOnStdinEOFEnv] == "" {
		t.Errorf("the runtime was not asked to stop when its stdin closes (%v)", KafkaRuntimeStopOnStdinEOFEnv)
	}

	start := time.Now()
	if err := job.Stop(); err != nil {
		t.Fatal(err)
	}
	// Deaf to interrupts, it is otherwise killed only after the stop timeout.
	if elapsed := time.Since(start); elapsed > kafkaRuntimeStopTimeout/2 {
		t.Fatalf("stopping the job took %v: the runtime did not stop when its stdin closed", elapsed)
	}
}

// TestStartKafkaRuntime_GroupNotice ensures a run says which consumer group it
// joins, which it shares with a function deployed with the same group, before
// joining it: the notice shows even for a runtime that never becomes ready.
func TestStartKafkaRuntime_GroupNotice(t *testing.T) {
	rt, _ := useFakeKafkaRuntime(t, "unready")
	job, _ := newKafkaJob(t, kafkaConfig())
	stderr := captureStderr(t, func() {
		if err := startKafkaRuntime(t.Context(), job, time.Second, rt); err == nil {
			t.Fatal("expected a readiness timeout error")
		}
	})
	for _, want := range []string{`topic "my-topic"`, `consumer group "my-group"`, "shares its partitions and offsets"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("expected the notice to contain %q, got %q", want, stderr)
		}
	}
}

// TestStartKafkaRuntime_ExitBeforeReady ensures a runtime that exits during
// startup (an unreachable broker, bad credentials) fails the run at once,
// without waiting out the start timeout.
func TestStartKafkaRuntime_ExitBeforeReady(t *testing.T) {
	rt, _ := useFakeKafkaRuntime(t, "exit")
	job, functionStopped := newKafkaJob(t, kafkaConfig())

	start := time.Now()
	err := startKafkaRuntime(t.Context(), job, 30*time.Second, rt)
	if err == nil || !strings.Contains(err.Error(), "exited before becoming ready") || !strings.Contains(err.Error(), "exit status 3") {
		t.Fatalf("expected an early-exit error carrying the exit status, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("the early exit was detected only after %v", elapsed)
	}
	if functionStopped.Load() {
		t.Error("startKafkaRuntime stopped the function; that is its caller's decision")
	}
}

func TestStartKafkaRuntime_NotReady(t *testing.T) {
	rt, _ := useFakeKafkaRuntime(t, "unready")
	job, _ := newKafkaJob(t, kafkaConfig())

	err := startKafkaRuntime(t.Context(), job, 1500*time.Millisecond, rt)
	if err == nil || !strings.Contains(err.Error(), "did not become ready within the 1.5s start timeout:") {
		t.Fatalf("expected a readiness timeout error naming the timeout, got %v", err)
	}
	// The function answered at once, so the runtime had the whole timeout.
	if strings.Contains(err.Error(), "the function took") {
		t.Fatalf("expected no function share for a function answering at once, got %v", err)
	}
}

// TestStartKafkaRuntime_ExitAfterReady ensures a runtime exiting mid-run is
// reported on the job's error channel, ending the run as a function crash does.
func TestStartKafkaRuntime_ExitAfterReady(t *testing.T) {
	rt, _ := useFakeKafkaRuntime(t, "crash")
	job, _ := newKafkaJob(t, kafkaConfig())
	if err := startKafkaRuntime(t.Context(), job, 30*time.Second, rt); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = job.Stop() }()

	select {
	case err := <-job.Errors:
		if !strings.Contains(err.Error(), "exited unexpectedly") || !strings.Contains(err.Error(), "exit status 2") {
			t.Fatalf("unexpected error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the runtime's exit was not reported")
	}
}

// TestStartKafkaRuntime_RunCanceled ensures the runtime stops with the run
// (Ctrl-C) and that this is not reported as a runtime failure.
func TestStartKafkaRuntime_RunCanceled(t *testing.T) {
	rt, _ := useFakeKafkaRuntime(t, "ready")
	job, _ := newKafkaJob(t, kafkaConfig())
	ctx, cancel := context.WithCancel(t.Context())
	if err := startKafkaRuntime(ctx, job, 30*time.Second, rt); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := job.Stop(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-job.Errors:
		t.Fatalf("canceling the run was reported as a runtime error: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestKafkaRuntimeWaitReady_Canceled ensures a runtime exiting because the run
// was interrupted (Ctrl-C reaches it too) is reported as the cancellation, not
// as the runtime failing to start.
func TestKafkaRuntimeWaitReady_Canceled(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	rt, err := startKafkaRuntimeProcess(ctx, []string{exe}, append(os.Environ(), fakeKafkaRuntimeEnv+"=exit"))
	if err != nil {
		t.Fatal(err)
	}
	<-rt.done
	cancel()
	// Both the exit and the cancellation are observable: whichever is seen,
	// the result must be the cancellation.
	for range 20 {
		if err := rt.waitReady(ctx, "http://127.0.0.1:1"+readinessEndpoint, 5*time.Second, nil, false); !errors.Is(err, ErrContextCanceled) {
			t.Fatalf("expected the cancellation, got %v", err)
		}
	}
}

// TestStartKafkaRuntime_FunctionNotAnswering ensures the runtime is not started
// before the function itself answers HTTP: a container's published port
// accepts connections before the function in it listens.
func TestStartKafkaRuntime_FunctionNotAnswering(t *testing.T) {
	rt, envFile := useFakeKafkaRuntime(t, "ready")
	job, _ := newKafkaJob(t, kafkaConfig())
	job.Port = acceptAndCloseListener(t)

	err := startKafkaRuntime(t.Context(), job, 1500*time.Millisecond, rt)
	if err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("expected the function not answering to fail the run, got %v", err)
	}
	if _, err := os.Stat(envFile); err == nil {
		t.Fatal("the Kafka runtime was started before the function answered")
	}
}

// TestStartKafkaRuntime_FunctionExits ensures a function exiting while the
// Kafka runtime is started, before it answers or before the runtime is ready,
// fails the run at once with the function's error, rather than at the start
// timeout with an error about the function or the runtime not being ready.
func TestStartKafkaRuntime_FunctionExits(t *testing.T) {
	functionErr := errors.New("exited code 1")

	t.Run("before answering", func(t *testing.T) {
		rt, envFile := useFakeKafkaRuntime(t, "ready")
		job, _ := newKafkaJob(t, kafkaConfig())
		job.Port = acceptAndCloseListener(t) // never answers
		time.AfterFunc(500*time.Millisecond, func() { job.Errors <- functionErr })

		start := time.Now()
		err := startKafkaRuntime(t.Context(), job, 30*time.Second, rt)
		if err == nil || !errors.Is(err, functionErr) || !strings.Contains(err.Error(), "the function exited before the Kafka runtime was ready") {
			t.Fatalf("expected the function's exit to fail the run, got %v", err)
		}
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Fatalf("the function's exit was detected only after %v", elapsed)
		}
		if _, err := os.Stat(envFile); err == nil {
			t.Fatal("the Kafka runtime was started although the function exited")
		}
	})

	t.Run("before the runtime is ready", func(t *testing.T) {
		rt, envFile := useFakeKafkaRuntime(t, "unready")
		job, _ := newKafkaJob(t, kafkaConfig())
		// The function exits once the runtime serves (not ready).
		ctx := t.Context()
		go func() {
			for ctx.Err() == nil {
				time.Sleep(50 * time.Millisecond)
				data, err := os.ReadFile(envFile)
				if err != nil {
					continue
				}
				m := regexp.MustCompile(`(?m)^LISTEN_ADDRESS=(.+)$`).FindSubmatch(data)
				if m == nil {
					continue
				}
				res, err := http.Get("http://" + string(m[1]) + readinessEndpoint)
				if err != nil {
					continue
				}
				res.Body.Close()
				job.Errors <- functionErr
				return
			}
		}()

		start := time.Now()
		err := startKafkaRuntime(t.Context(), job, 30*time.Second, rt)
		if err == nil || !errors.Is(err, functionErr) || !strings.Contains(err.Error(), "the function exited before the Kafka runtime was ready") {
			t.Fatalf("expected the function's exit to fail the run, got %v", err)
		}
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Fatalf("the function's exit was detected only after %v", elapsed)
		}
		// The runtime was stopped: it no longer serves its health endpoints.
		listen := readEnvFile(t, envFile)["LISTEN_ADDRESS"]
		if res, err := http.Get("http://" + listen + readinessEndpoint); err == nil {
			res.Body.Close()
			t.Fatal("the Kafka runtime was left running after the function exited")
		}
	})
}

// TestFunctionExitedError ensures a function exiting while the run is
// interrupted (Ctrl-C reaches it too) is reported as the cancellation, and
// otherwise with its own error.
func TestFunctionExitedError(t *testing.T) {
	functionErr := errors.New("signal: interrupt")
	if err := functionExitedError(t.Context(), functionErr); !errors.Is(err, functionErr) {
		t.Errorf("expected the function's error, got %v", err)
	}
	if err := functionExitedError(t.Context(), nil); err == nil || !strings.Contains(err.Error(), "exit status 0") {
		t.Errorf("expected an exit with status 0 to be an error saying so, got %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := functionExitedError(ctx, functionErr); !errors.Is(err, ErrContextCanceled) {
		t.Errorf("expected the cancellation, got %v", err)
	}
}

// TestWaitForFunctionHTTP ensures waiting for the function takes any HTTP
// response but 503, on the function's readiness endpoint, as the function
// answering.
func TestWaitForFunctionHTTP(t *testing.T) {
	var path atomic.Value
	function := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path.Store(r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(function.Close)
	_, port, err := net.SplitHostPort(function.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	job := &Job{Host: "0.0.0.0", Port: port}
	if err := waitForFunctionHTTP(t.Context(), job, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := path.Load(); got != readinessEndpoint {
		t.Errorf("requested %v, want %v", got, readinessEndpoint)
	}

	job.Function.Deploy.HealthEndpoints.Readiness = "/actuator/health"
	if err := waitForFunctionHTTP(t.Context(), job, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := path.Load(); got != "/actuator/health" {
		t.Errorf("requested %v, want the function's readiness endpoint /actuator/health", got)
	}

	// A function that is up answers even when no time is left to wait.
	if err := waitForFunctionHTTP(t.Context(), job, 0); err != nil {
		t.Fatalf("the function answering was not checked once the timeout was used up: %v", err)
	}
}

// TestWaitForFunctionHTTP_NotReady ensures a function answering 503 Service
// Unavailable on its readiness endpoint is waited for until it answers
// otherwise, and that a function never ready fails with that reason.
func TestWaitForFunctionHTTP_NotReady(t *testing.T) {
	var ready atomic.Bool
	function := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ready.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(function.Close)
	_, port, err := net.SplitHostPort(function.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	job := &Job{Host: "127.0.0.1", Port: port}

	err = waitForFunctionHTTP(t.Context(), job, 1500*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "answered 503 (not ready)") {
		t.Fatalf("expected a function stuck at 503 to fail as not ready, got %v", err)
	}

	time.AfterFunc(time.Second, func() { ready.Store(true) })
	start := time.Now()
	if err := waitForFunctionHTTP(t.Context(), job, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < time.Second {
		t.Fatalf("the wait ended after %v, while the function still answered 503", elapsed)
	}
}

// TestWaitForFunctionHTTP_NotReadyProbeCutOff ensures a function that
// answered 503 still fails as not ready when the start timeout cuts off the
// probe after it, rather than as not answering.
func TestWaitForFunctionHTTP_NotReadyProbeCutOff(t *testing.T) {
	var probes atomic.Int32
	function := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if probes.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		// Hold every later probe until the start timeout cuts it off.
		<-r.Context().Done()
	}))
	t.Cleanup(function.Close)
	_, port, err := net.SplitHostPort(function.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	job := &Job{Host: "127.0.0.1", Port: port}

	err = waitForFunctionHTTP(t.Context(), job, 1500*time.Millisecond)
	if probes.Load() < 2 {
		t.Fatalf("the function was probed %d times, want a probe after the 503", probes.Load())
	}
	if err == nil || !strings.Contains(err.Error(), "answered 503 (not ready)") {
		t.Fatalf("expected a function that answered 503 to fail as not ready, got %v", err)
	}
}

// TestNewFunctionProbeClient ensures the function is probed without a proxy:
// with a non-loopback --address, one set in the environment would otherwise
// answer instead of the function.
func TestNewFunctionProbeClient(t *testing.T) {
	transport, ok := newFunctionProbeClient().Transport.(*http.Transport)
	if !ok {
		t.Fatalf("unexpected transport %T", newFunctionProbeClient().Transport)
	}
	if transport.Proxy != nil {
		t.Fatal("the function probe uses a proxy")
	}
}

// acceptAndCloseListener returns the port of a loopback listener that accepts
// connections and closes them at once, as a container engine's port proxy does
// while nothing listens in the container.
func acceptAndCloseListener(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	_, port, err := net.SplitHostPort(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func TestStartKafkaRuntime_NotConfigured(t *testing.T) {
	rt := []string{filepath.Join(t.TempDir(), "never-started")} // fails to start
	for _, k := range []*KafkaConfig{
		nil,
		{Brokers: "broker:9092", ConsumerGroup: "my-group"}, // no topic
	} {
		job, _ := newKafkaJob(t, k)
		if err := startKafkaRuntime(t.Context(), job, time.Second, rt); err != nil {
			t.Fatal(err)
		}
	}
}

// TestStartKafkaRuntime_NoCommand ensures a client without a Kafka runtime
// command still runs the function, and says it will not receive records rather
// than silently consuming nothing.
func TestStartKafkaRuntime_NoCommand(t *testing.T) {
	var rt []string
	job, _ := newKafkaJob(t, kafkaConfig())

	stderr := captureStderr(t, func() {
		if err := startKafkaRuntime(t.Context(), job, time.Second, rt); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{"Warning:", `"my-topic"`} {
		if !strings.Contains(stderr, want) {
			t.Errorf("expected the warning to contain %q, got %q", want, stderr)
		}
	}
}

// TestClientRun_KafkaConfigErrors ensures Client.Run rejects run.kafka as
// Function.Validate does, with the same messages, before starting the function:
// every other command rejects these, too.
func TestClientRun_KafkaConfigErrors(t *testing.T) {
	rt := []string{filepath.Join(t.TempDir(), "never-started")} // fails to start
	tests := []struct {
		name   string
		invoke string
		edit   func(*KafkaConfig)
		want   string
	}{
		{
			name: "incomplete",
			edit: func(k *KafkaConfig) { k.Topic = "" },
			want: "run.kafka.topic is required",
		},
		{
			name:   "not a CloudEvents function",
			invoke: "http",
			want:   "run.kafka is only supported with invoke: cloudevent",
		},
		{
			name: "delivery",
			edit: func(k *KafkaConfig) { k.Delivery = &DeliverySpec{BackoffDelay: "soon"} },
			want: "run.kafka.delivery.backoffDelay",
		},
		{
			name: "security protocol",
			edit: func(k *KafkaConfig) { k.SecurityProtocol = "TLS" },
			want: "run.kafka.securityProtocol must be one of",
		},
		{
			name: "malformed SASL env reference",
			edit: func(k *KafkaConfig) {
				k.SecurityProtocol = "SASL_PLAINTEXT"
				k.SASL = &KafkaSASL{User: "u", Password: "{{ env:KAFKA_PASSWORD"}
			},
			want: "run.kafka.sasl.password has invalid reference format",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k := kafkaConfig()
			if tt.edit != nil {
				tt.edit(k)
			}
			invoke := "cloudevent"
			if tt.invoke != "" {
				invoke = tt.invoke
			}
			f := Function{Root: t.TempDir(), Runtime: "go", Invoke: invoke, Created: time.Now(), Run: RunSpec{Kafka: k}}
			job, _ := newKafkaJob(t, k)
			runner := &stubRunner{job: job}
			client := New(WithRunner(runner), WithKafkaRuntime(rt...))

			_, err := client.Run(t.Context(), f)
			if err == nil || !strings.Contains(err.Error(), "invalid run.kafka: ") || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected an invalid run.kafka error containing %q, got %v", tt.want, err)
			}
			if runner.ran.Load() {
				t.Fatal("the function was started despite the invalid run.kafka")
			}
		})
	}
}

func TestClientRun_UnsetKafkaCredentialEnvDoesNotStartFunction(t *testing.T) {
	const name = "FUNC_TEST_KAFKA_SASL_PASSWORD_UNSET_BEFORE_START"
	previous, wasSet := os.LookupEnv(name)
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if wasSet {
			_ = os.Setenv(name, previous)
		} else {
			_ = os.Unsetenv(name)
		}
	})

	k := kafkaConfig()
	k.SecurityProtocol = "SASL_PLAINTEXT"
	k.SASL = &KafkaSASL{User: "u", Password: "{{ env:" + name + " }}"}
	f := Function{Root: t.TempDir(), Runtime: "go", Invoke: "cloudevent", Created: time.Now(), Run: RunSpec{Kafka: k}}
	runner := &stubRunner{job: &Job{Function: f}}
	client := New(WithRunner(runner), WithKafkaRuntime("unused"))

	job, err := client.Run(t.Context(), f)
	if err == nil || !strings.Contains(err.Error(), "run.kafka.sasl.password") || !strings.Contains(err.Error(), name) {
		t.Fatalf("Client.Run() error = %v, want unset variable %s to be named", err, name)
	}
	if runner.ran.Load() {
		t.Fatal("function was started with an unset Kafka SASL environment reference")
	}
	if job != nil {
		t.Fatalf("Client.Run() job = %v, want nil", job)
	}
}

// TestClientRun_KafkaRuntime ensures Client.Run starts the Kafka runtime for
// whichever runner runs the function, and stops the function when the runtime
// cannot start, rather than leaving it running without Kafka delivery.
func TestClientRun_KafkaRuntime(t *testing.T) {
	f := Function{Root: t.TempDir(), Runtime: "go", Invoke: "cloudevent", Created: time.Now(), Run: RunSpec{Kafka: kafkaConfig()}}

	t.Run("ready", func(t *testing.T) {
		rt, _ := useFakeKafkaRuntime(t, "ready")
		job, functionStopped := newKafkaJob(t, f.Run.Kafka)
		client := New(WithRunner(&stubRunner{job: job}), WithKafkaRuntime(rt...))

		got, err := client.Run(t.Context(), f)
		if err != nil {
			t.Fatal(err)
		}
		if err := got.Stop(); err != nil {
			t.Fatal(err)
		}
		if !functionStopped.Load() {
			t.Error("stopping the job did not stop the function")
		}
	})

	t.Run("runtime fails", func(t *testing.T) {
		rt, _ := useFakeKafkaRuntime(t, "exit")
		job, functionStopped := newKafkaJob(t, f.Run.Kafka)
		client := New(WithRunner(&stubRunner{job: job}), WithKafkaRuntime(rt...))

		if _, err := client.Run(t.Context(), f); err == nil {
			t.Fatal("expected Run to fail when the Kafka runtime cannot start")
		}
		if !functionStopped.Load() {
			t.Error("the function was left running after the Kafka runtime failed to start")
		}
	})
}

// TestClientRun_KafkaStartTimeout ensures one start timeout bounds waiting for
// the function to answer and for the Kafka runtime to become ready together,
// rather than applying to each in turn.
func TestClientRun_KafkaStartTimeout(t *testing.T) {
	f := Function{Root: t.TempDir(), Runtime: "go", Invoke: "cloudevent", Created: time.Now(), Run: RunSpec{Kafka: kafkaConfig()}}
	rt, _ := useFakeKafkaRuntime(t, "unready")
	// Built with -race, the fake runtime would sleep a second before exiting.
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	job, _ := newKafkaJob(t, f.Run.Kafka)
	// The function answers only after a while: until then it drops each
	// request without a response.
	answersFrom := time.Now().Add(3 * time.Second)
	function := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if time.Now().Before(answersFrom) {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
		}
	}))
	t.Cleanup(function.Close)
	_, port, err := net.SplitHostPort(function.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	job.Port = port
	client := New(WithRunner(&stubRunner{job: job}), WithKafkaRuntime(rt...))

	start := time.Now()
	_, err = client.Run(t.Context(), f, RunWithStartTimeout(4*time.Second))
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "did not become ready within the 4s start timeout") {
		t.Fatalf("expected a readiness timeout error, got %v", err)
	}
	// The error says how much of the timeout the function took, about 3s, so
	// the runtime is not blamed for time it never had. The bounds are loose:
	// the share is shown from 1s, and the function's wait cannot exceed 4s.
	m := regexp.MustCompile(`, (\S+) of which the function took to answer`).FindStringSubmatch(err.Error())
	if m == nil {
		t.Fatalf("expected the error to give the function's share of the timeout, got %v", err)
	}
	if took, perr := time.ParseDuration(m[1]); perr != nil || took < time.Second || took > 4*time.Second {
		t.Fatalf("expected the function's share to be about 3s, got %q (%v)", m[1], perr)
	}
	// About 4s with one timeout for both waits; the runtime's wait alone would
	// take the whole timeout again, about 7s.
	if elapsed > 6*time.Second {
		t.Fatalf("the run failed after %v, with a start timeout of 4s", elapsed)
	}
}

// TestClientRun_KafkaSlowBuild ensures a runner that takes longer than the
// start timeout before it starts the function, as the host runner does while
// it builds, does not use up the Kafka runtime's share of it: the function and
// the runtime start in time once the build is done.
func TestClientRun_KafkaSlowBuild(t *testing.T) {
	f := Function{Root: t.TempDir(), Runtime: "go", Invoke: "cloudevent", Created: time.Now(), Run: RunSpec{Kafka: kafkaConfig()}}
	rt, _ := useFakeKafkaRuntime(t, "ready")
	job, _ := newKafkaJob(t, f.Run.Kafka)
	client := New(WithRunner(&stubRunner{job: job, delay: 4 * time.Second}), WithKafkaRuntime(rt...))

	got, err := client.Run(t.Context(), f, RunWithStartTimeout(3*time.Second))
	if err != nil {
		t.Fatalf("a build longer than the start timeout failed the run: %v", err)
	}
	if err := got.Stop(); err != nil {
		t.Fatal(err)
	}
}

// stubRunner is a Runner returning a given, already running, job.
type stubRunner struct {
	job   *Job
	delay time.Duration // how long the function takes to start
	ran   atomic.Bool   // set once Run is called
}

func (r *stubRunner) Run(context.Context, Function, string, time.Duration) (*Job, error) {
	r.ran.Store(true)
	time.Sleep(r.delay)
	return r.job, nil
}

func TestKafkaRuntimeEnv(t *testing.T) {
	retry := 0
	k := &KafkaConfig{
		Brokers:          "b1:9093,b2:9093",
		Topic:            "my-topic",
		ConsumerGroup:    "my-group",
		SecurityProtocol: "SASL_SSL",
		TLS:              &KafkaTLS{CACert: "/ca.crt", ClientCert: "/client.crt", ClientKey: "/client.key", SkipVerify: true},
		SASL:             &KafkaSASL{Mechanism: "SCRAM-SHA-512", User: "my-user", Password: "my-pass"},
		Delivery:         &DeliverySpec{Retry: &retry, BackoffPolicy: "linear", BackoffDelay: "200ms", BackoffMaxDelay: "5s", Timeout: "10s"},
	}
	env, warnings, err := kafkaRuntimeEnv(k)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"KAFKA_BROKERS=b1:9093,b2:9093",
		"KAFKA_TOPIC=my-topic",
		"KAFKA_CONSUMER_GROUP=my-group",
		"KAFKA_SECURITY_PROTOCOL=SASL_SSL",
		"KAFKA_TLS_CA_CERT=/ca.crt",
		"KAFKA_TLS_CLIENT_CERT=/client.crt",
		"KAFKA_TLS_CLIENT_KEY=/client.key",
		"KAFKA_TLS_SKIP_VERIFY=true",
		"KAFKA_SASL_MECHANISM=SCRAM-SHA-512",
		"KAFKA_SASL_USER=my-user",
		"KAFKA_SASL_PASSWORD=my-pass",
		"FUNCTION_DELIVERY_RETRY=0", // an explicit 0 (a single attempt) is passed on
		"FUNCTION_DELIVERY_BACKOFF_POLICY=linear",
		"FUNCTION_DELIVERY_BACKOFF_DELAY=200ms",
		"FUNCTION_DELIVERY_BACKOFF_MAX_DELAY=5s",
		"FUNCTION_REQUEST_TIMEOUT=10s",
	}
	if !reflect.DeepEqual(env, want) {
		t.Fatalf("unexpected runtime env\n got: %q\nwant: %q", env, want)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
}

// TestKafkaRuntimeEnv_Defaults ensures optional settings left unset are not
// passed on, so the runtime applies its own defaults as it does on the
// cluster, except for the two the cluster sidecar also always sets.
func TestKafkaRuntimeEnv_Defaults(t *testing.T) {
	env, _, err := kafkaRuntimeEnv(kafkaConfig())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"KAFKA_BROKERS=broker:9092", "KAFKA_TOPIC=my-topic", "KAFKA_CONSUMER_GROUP=my-group"}
	if !reflect.DeepEqual(env, want) {
		t.Fatalf("got %q, want %q", env, want)
	}

	// An empty TLS block still sets skip-verify (false), and an unset SASL
	// mechanism resolves to PLAIN, matching the scaler's EffectiveMechanism.
	k := kafkaConfig()
	k.TLS = &KafkaTLS{}
	k.SASL = &KafkaSASL{User: "u", Password: "p"}
	k.Delivery = &DeliverySpec{}
	env, _, err = kafkaRuntimeEnv(k)
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, "KAFKA_TLS_SKIP_VERIFY=false", "KAFKA_SASL_MECHANISM=PLAIN", "KAFKA_SASL_USER=u", "KAFKA_SASL_PASSWORD=p")
	if !reflect.DeepEqual(env, want) {
		t.Fatalf("got %q, want %q", env, want)
	}
}

// TestKafkaRuntimeEnv_Credentials ensures SASL credentials are passed on as
// given, and that a cluster reference, which func run cannot resolve, comes
// with a warning naming it, without revealing an inline credential.
func TestKafkaRuntimeEnv_Credentials(t *testing.T) {
	k := kafkaConfig()
	k.SASL = &KafkaSASL{User: "{{ secret:kafka-auth:user }}", Password: "s3cret"}

	env, warnings, err := kafkaRuntimeEnv(k)
	if err != nil {
		t.Fatal(err)
	}
	has := func(e string) bool {
		for _, x := range env {
			if x == e {
				return true
			}
		}
		return false
	}
	if !has("KAFKA_SASL_PASSWORD=s3cret") {
		t.Errorf("expected the inline password passed on, got %q", env)
	}
	if !has("KAFKA_SASL_USER={{ secret:kafka-auth:user }}") {
		t.Errorf("expected the cluster reference passed on verbatim, got %q", env)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "run.kafka.sasl.user") || !strings.Contains(warnings[0], "{{ secret:kafka-auth:user }}") {
		t.Errorf("expected one warning naming run.kafka.sasl.user and its reference, got %q", warnings)
	}
	for _, w := range warnings {
		if strings.Contains(w, "s3cret") {
			t.Errorf("a warning reveals a credential: %q", w)
		}
	}
}

func TestKafkaRuntimeEnv_LocalEnvCredentials(t *testing.T) {
	t.Setenv("FUNC_TEST_KAFKA_SASL_USER", "local-user")
	t.Setenv("FUNC_TEST_KAFKA_SASL_PASSWORD", "local password")
	k := kafkaConfig()
	k.SASL = &KafkaSASL{User: "{{ env:FUNC_TEST_KAFKA_SASL_USER }}", Password: "{{ env:FUNC_TEST_KAFKA_SASL_PASSWORD }}"}

	env, warnings, err := kafkaRuntimeEnv(k)
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	for _, want := range []string{"KAFKA_SASL_USER=local-user", "KAFKA_SASL_PASSWORD=local password"} {
		if !slices.Contains(env, want) {
			t.Errorf("runtime env %q does not contain %q", env, want)
		}
	}
}

func TestKafkaRuntimeEnv_UnsetLocalEnvCredential(t *testing.T) {
	const name = "FUNC_TEST_KAFKA_SASL_PASSWORD_UNSET"
	previous, wasSet := os.LookupEnv(name)
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if wasSet {
			_ = os.Setenv(name, previous)
		} else {
			_ = os.Unsetenv(name)
		}
	})

	k := kafkaConfig()
	k.SASL = &KafkaSASL{User: "u", Password: "{{ env:" + name + " }}"}
	_, _, err := kafkaRuntimeEnv(k)
	if err == nil || !strings.Contains(err.Error(), "run.kafka.sasl.password") || !strings.Contains(err.Error(), name) {
		t.Fatalf("kafkaRuntimeEnv() error = %v, want unset variable %s to be named", err, name)
	}
}

// TestResolveKafkaTLSPaths ensures relative TLS file paths are taken relative
// to the function's directory, absolute ones are kept, and run.kafka itself is
// not modified.
func TestResolveKafkaTLSPaths(t *testing.T) {
	root := t.TempDir()
	abs := filepath.Join(t.TempDir(), "client.crt")
	k := kafkaConfig()
	k.TLS = &KafkaTLS{CACert: filepath.Join("certs", "ca.pem"), ClientCert: abs, SkipVerify: true}

	got := resolveKafkaTLSPaths(k, root)
	want := KafkaTLS{CACert: filepath.Join(root, "certs", "ca.pem"), ClientCert: abs, SkipVerify: true}
	if *got.TLS != want {
		t.Fatalf("got %+v, want %+v", *got.TLS, want)
	}
	if k.TLS.CACert != filepath.Join("certs", "ca.pem") {
		t.Fatalf("run.kafka itself was modified: %+v", *k.TLS)
	}
	if got.Topic != k.Topic || got.Brokers != k.Brokers {
		t.Fatalf("the rest of run.kafka was not kept: %+v", got)
	}

	k.TLS = nil
	if got := resolveKafkaTLSPaths(k, root); got.TLS != nil {
		t.Fatalf("expected no TLS, got %+v", *got.TLS)
	}
}

func TestWithoutKafkaRuntimeEnv(t *testing.T) {
	got := withoutKafkaRuntimeEnv([]string{
		"PATH=/bin",
		"KAFKA_BROKERS=b:9092",
		"kafka_topic=t",
		"KAFKA_SASL_PASSWORD=p",
		"FUNCTION_TARGET=http://x/",
		"FUNCTION_DELIVERY_RETRY=1",
		"FUNCTION_REQUEST_TIMEOUT=1s",
		"LISTEN_ADDRESS=:8081",
		"FUNCTION_MAX_CONCURRENCY=4",
		"function_some_future_setting=x",
		"MY_KAFKA_SETTING=kept",
		"FUNC_VERBOSE=true",
	})
	want := []string{"PATH=/bin", "MY_KAFKA_SETTING=kept", "FUNC_VERBOSE=true"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestKafkaFunctionTarget(t *testing.T) {
	for _, tt := range []struct{ host, port, want string }{
		{"127.0.0.1", "8080", "http://127.0.0.1:8080/"},
		{"", "8080", "http://127.0.0.1:8080/"},
		{"0.0.0.0", "9000", "http://127.0.0.1:9000/"},
		{"::", "9000", "http://[::1]:9000/"},
		{"::1", "9000", "http://[::1]:9000/"},
		{"192.168.1.5", "8080", "http://192.168.1.5:8080/"},
		{"localhost", "8080", "http://localhost:8080/"},
	} {
		if got := kafkaFunctionTarget(tt.host, tt.port); got != tt.want {
			t.Errorf("kafkaFunctionTarget(%q, %q) = %q, want %q", tt.host, tt.port, got, tt.want)
		}
	}
}

// writes records each Write made to it.
type writes []string

func (w *writes) Write(b []byte) (int, error) {
	*w = append(*w, string(b))
	return len(b), nil
}

func TestLinePrefixWriter(t *testing.T) {
	var out writes
	w := newLinePrefixWriter(&out, "[kafka] ")

	for _, s := range []string{"one\ntw", "o\n", "three\nfour\n", "five"} {
		if n, err := w.Write([]byte(s)); err != nil || n != len(s) {
			t.Fatalf("Write(%q) = %v, %v", s, n, err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil { // nothing left to flush
		t.Fatal(err)
	}
	// Each line is written whole, in a single write.
	want := writes{"[kafka] one\n", "[kafka] two\n", "[kafka] three\n", "[kafka] four\n", "[kafka] five\n"}
	if !reflect.DeepEqual(out, want) {
		t.Fatalf("got %q, want %q", out, want)
	}

	// An unterminated line is written out once it reaches the cap.
	out = nil
	if _, err := w.Write([]byte(strings.Repeat("x", kafkaRuntimeMaxLine))); err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || len(out[0]) != len("[kafka] ")+kafkaRuntimeMaxLine+1 {
		t.Fatalf("expected the capped line to be written out, got %d writes", len(out))
	}
}

func TestLinePrefixWriter_Error(t *testing.T) {
	w := newLinePrefixWriter(failingWriter{}, "[kafka] ")
	if _, err := w.Write([]byte("line\n")); err == nil {
		t.Fatal("expected the underlying write error")
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("broken") }

// captureStderr returns what fn writes to os.Stderr.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = orig }()

	out := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		out <- string(b)
	}()
	fn()
	w.Close()
	return <-out
}
