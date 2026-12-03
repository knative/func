package functions

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func unusedLoopbackPort(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to allocate loopback port: %v", err)
	}
	defer lis.Close()
	_, port, err := net.SplitHostPort(lis.Addr().String())
	if err != nil {
		t.Fatalf("failed to parse allocated address %q: %v", lis.Addr().String(), err)
	}
	return port
}

func initializedTestFn(t *testing.T, rt string) Function {
	t.Helper()
	return Function{
		Root:    t.TempDir(),
		Name:    "test-fn",
		Runtime: rt,
		Created: time.Now(),
	}
}

func TestWaitFor_FailsFastOnProcessError(t *testing.T) {
	f := initializedTestFn(t, "go")
	port := unusedLoopbackPort(t)
	job, err := NewJob(f, "127.0.0.1", port, nil, nil, false)
	if err != nil {
		t.Fatalf("NewJob failed: %v", err)
	}
	t.Cleanup(func() { _ = job.Stop() })

	go func() {
		time.Sleep(20 * time.Millisecond)
		job.Errors <- errors.New("startup panic")
	}()

	start := time.Now()
	err = waitFor(t.Context(), job, 10*time.Second)
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("expected fail-fast on job error, took %v", elapsed)
	}
	if err == nil || !strings.Contains(err.Error(), "startup panic") {
		t.Fatalf("expected startup panic error, got: %v", err)
	}
}

func TestWaitFor_FailsFastOnCleanEarlyExit(t *testing.T) {
	f := initializedTestFn(t, "go")
	port := unusedLoopbackPort(t)
	job, err := NewJob(f, "127.0.0.1", port, nil, nil, false)
	if err != nil {
		t.Fatalf("NewJob failed: %v", err)
	}
	t.Cleanup(func() { _ = job.Stop() })

	go func() {
		time.Sleep(20 * time.Millisecond)
		job.Errors <- nil
	}()

	start := time.Now()
	err = waitFor(t.Context(), job, 10*time.Second)
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("expected fail-fast on premature clean exit, took %v", elapsed)
	}
	if err == nil || !strings.Contains(err.Error(), "exited before becoming ready") {
		t.Fatalf("expected premature exit error, got: %v", err)
	}
}

func TestWaitFor_TimeoutAndCancel(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		f := initializedTestFn(t, "go")
		port := unusedLoopbackPort(t)
		job, err := NewJob(f, "127.0.0.1", port, nil, nil, false)
		if err != nil {
			t.Fatalf("NewJob failed: %v", err)
		}
		t.Cleanup(func() { _ = job.Stop() })

		err = waitFor(t.Context(), job, 60*time.Millisecond)
		var timeoutErr ErrRunTimeout
		if !errors.As(err, &timeoutErr) {
			t.Fatalf("expected ErrRunTimeout, got: %v", err)
		}
	})

	t.Run("cancel", func(t *testing.T) {
		f := initializedTestFn(t, "go")
		port := unusedLoopbackPort(t)
		job, err := NewJob(f, "127.0.0.1", port, nil, nil, false)
		if err != nil {
			t.Fatalf("NewJob failed: %v", err)
		}
		t.Cleanup(func() { _ = job.Stop() })

		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			time.Sleep(30 * time.Millisecond)
			cancel()
		}()

		err = waitFor(ctx, job, 5*time.Second)
		if !errors.Is(err, ErrContextCanceled) {
			t.Fatalf("expected ErrContextCanceled, got: %v", err)
		}
	})
}

func TestWaitFor_SucceedsOnceEndpointReady(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != readinessEndpoint {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	host, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("SplitHostPort failed: %v", err)
	}

	f := initializedTestFn(t, "go")
	job, err := NewJob(f, host, port, nil, nil, false)
	if err != nil {
		t.Fatalf("NewJob failed: %v", err)
	}
	t.Cleanup(func() { _ = job.Stop() })

	if err := waitFor(t.Context(), job, 5*time.Second); err != nil {
		t.Fatalf("expected waitFor to succeed, got: %v", err)
	}
	if attempts.Load() < 2 {
		t.Errorf("expected at least 2 readiness polls, got %d", attempts.Load())
	}
}

func TestDefaultRunner_CleansUpRunDirOnRunError(t *testing.T) {
	f := initializedTestFn(t, "node")
	r := newDefaultRunner(New(), io.Discard, io.Discard)

	job, err := r.Run(t.Context(), f, "", time.Second)
	var notImpl ErrRunnerNotImplemented
	if !errors.As(err, &notImpl) {
		t.Fatalf("expected ErrRunnerNotImplemented, got: %v", err)
	}
	if job != nil {
		t.Fatalf("expected nil job on error, got: %+v", job)
	}

	runsRoot := filepath.Join(f.Root, RunDataDir, runsDir)
	entries, readErr := os.ReadDir(runsRoot)
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatalf("failed reading runs directory %q: %v", runsRoot, readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("expected run directories to be cleaned up on error, found %d remaining", len(entries))
	}
}

func TestJob_StopOrderingAndZeroValue(t *testing.T) {
	// Zero-value Job.Stop() must be a safe no-op.
	if err := (&Job{}).Stop(); err != nil {
		t.Fatalf("expected zero-value Job.Stop() to return nil, got: %v", err)
	}

	f := initializedTestFn(t, "go")
	port := unusedLoopbackPort(t)
	var dirExistedDuringOnStop bool
	var createdJob *Job
	job, err := NewJob(f, "127.0.0.1", port, nil, func() error {
		_, statErr := os.Stat(createdJob.Dir())
		dirExistedDuringOnStop = statErr == nil
		return nil
	}, false)
	if err != nil {
		t.Fatalf("NewJob failed: %v", err)
	}
	createdJob = job

	if err := job.Stop(); err != nil {
		t.Fatalf("job.Stop() failed: %v", err)
	}
	if !dirExistedDuringOnStop {
		t.Error("expected job.onStop to execute before run directory is removed")
	}
	if _, err := os.Stat(job.Dir()); !os.IsNotExist(err) {
		t.Errorf("expected run directory %q to be removed after Stop(), got stat err: %v", job.Dir(), err)
	}
}

func TestRunner_HelperProcess(t *testing.T) {
	if os.Getenv("FUNC_TEST_HELPER_PROCESS") != "1" {
		return
	}
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	fmt.Println("ready")
	select {
	case <-sigCh:
	case <-time.After(10 * time.Second):
	}
	os.Exit(0)
}

func TestDefaultRunner_StopTerminatesProcessBeforeDirRemoval(t *testing.T) {
	f := initializedTestFn(t, "go")
	port := unusedLoopbackPort(t)

	runCtx, cancelRun := context.WithCancel(t.Context())
	var (
		stopOnce   sync.Once
		createdJob *Job
	)
	onStop := func() error {
		stopOnce.Do(func() {
			cancelRun()
			if createdJob != nil && createdJob.procDone != nil {
				<-createdJob.procDone
			}
		})
		return nil
	}

	job, err := NewJob(f, "127.0.0.1", port, nil, onStop, false)
	if err != nil {
		cancelRun()
		t.Fatalf("NewJob failed: %v", err)
	}
	createdJob = job

	cmd := exec.CommandContext(runCtx, os.Args[0], "-test.run=^TestRunner_HelperProcess$")
	cmd.Env = append(os.Environ(), "FUNC_TEST_HELPER_PROCESS=1")
	cmd.Cancel = func() error {
		if runtime.GOOS == "windows" {
			return cmd.Process.Kill()
		}
		return cmd.Process.Signal(os.Interrupt)
	}
	cmd.WaitDelay = 5 * time.Second

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancelRun()
		t.Fatalf("StdoutPipe failed: %v", err)
	}
	if err := cmd.Start(); err != nil {
		cancelRun()
		t.Fatalf("cmd.Start failed: %v", err)
	}

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready" {
		cancelRun()
		_ = cmd.Wait()
		t.Fatalf("helper process failed to become ready (line=%q, err=%v)", line, err)
	}

	done := make(chan struct{})
	job.procDone = done
	go func() {
		defer close(done)
		job.Errors <- cmd.Wait()
	}()

	// Stop twice: first call must terminate the helper process and wait for it
	// to exit before removing job.Dir(); second call must be a safe no-op.
	if err := job.Stop(); err != nil {
		t.Fatalf("first job.Stop() failed: %v", err)
	}
	select {
	case <-done:
	default:
		t.Fatal("expected helper process to finish before job.Stop() returned")
	}
	if err := job.Stop(); err != nil {
		t.Fatalf("second job.Stop() failed: %v", err)
	}
	if _, err := os.Stat(job.Dir()); !os.IsNotExist(err) {
		t.Errorf("expected run directory %q to be deleted after Stop(), got err: %v", job.Dir(), err)
	}
}
