package docker

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	fn "knative.dev/func/pkg/functions"
)

type trackingConn struct {
	net.Conn
	closeCount atomic.Int32
}

func (c *trackingConn) Close() error {
	c.closeCount.Add(1)
	return c.Conn.Close()
}

type mockRunnerDockerClient struct {
	DockerClient

	attachErr error
	startErr  error
	stopErr   error
	removeErr error
	closeErr  error

	waitResultCh chan container.WaitResponse
	waitErrCh    chan error
	onStart      func()

	conn *trackingConn

	createCalls atomic.Int32
	attachCalls atomic.Int32
	startCalls  atomic.Int32
	stopCalls   atomic.Int32
	removeCalls atomic.Int32
	closeCalls  atomic.Int32
}

func newMockRunnerDockerClient(t *testing.T) *mockRunnerDockerClient {
	t.Helper()
	serverConn, clientConn := net.Pipe()
	t.Cleanup(func() {
		_ = serverConn.Close()
		_ = clientConn.Close()
	})
	return &mockRunnerDockerClient{
		waitResultCh: make(chan container.WaitResponse, 1),
		waitErrCh:    make(chan error, 1),
		conn:         &trackingConn{Conn: clientConn},
	}
}

func (m *mockRunnerDockerClient) ContainerCreate(_ context.Context, _ client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
	m.createCalls.Add(1)
	return client.ContainerCreateResult{ID: "ctr-test-id"}, nil
}

func (m *mockRunnerDockerClient) ContainerAttach(_ context.Context, _ string, _ client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
	m.attachCalls.Add(1)
	if m.attachErr != nil {
		return client.ContainerAttachResult{}, m.attachErr
	}
	var res client.ContainerAttachResult
	res.Reader = bufio.NewReader(m.conn)
	res.Conn = m.conn
	return res, nil
}

func (m *mockRunnerDockerClient) ContainerWait(_ context.Context, _ string, _ client.ContainerWaitOptions) client.ContainerWaitResult {
	var res client.ContainerWaitResult
	res.Result = m.waitResultCh
	res.Error = m.waitErrCh
	return res
}

func (m *mockRunnerDockerClient) ContainerStart(_ context.Context, _ string, _ client.ContainerStartOptions) (client.ContainerStartResult, error) {
	m.startCalls.Add(1)
	if m.onStart != nil {
		m.onStart()
	}
	return client.ContainerStartResult{}, m.startErr
}

func (m *mockRunnerDockerClient) ContainerStop(_ context.Context, _ string, _ client.ContainerStopOptions) (client.ContainerStopResult, error) {
	m.stopCalls.Add(1)
	return client.ContainerStopResult{}, m.stopErr
}

func (m *mockRunnerDockerClient) ContainerRemove(_ context.Context, _ string, _ client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
	m.removeCalls.Add(1)
	return client.ContainerRemoveResult{}, m.removeErr
}

func (m *mockRunnerDockerClient) Close() error {
	m.closeCalls.Add(1)
	return m.closeErr
}

func newInitializedTestFunction(t *testing.T) fn.Function {
	t.Helper()
	return fn.Function{
		Root:    t.TempDir(),
		Name:    "test-fn",
		Runtime: "go",
		Created: time.Now(),
		Build: fn.BuildSpec{
			Image: "example.com/test/fn:latest",
		},
	}
}

func unusedLoopbackAddress(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to allocate test port: %v", err)
	}
	addr := lis.Addr().String()
	_ = lis.Close()
	return addr
}

func TestRunner_StopIdempotentAndClosesResources(t *testing.T) {
	mock := newMockRunnerDockerClient(t)
	var out, errOut bytes.Buffer
	r := NewRunner(false, &out, &errOut)
	r.newClient = func() (DockerClient, error) {
		return &closeGuardingClient{pimpl: mock}, nil
	}
	var dialCalls atomic.Int32
	r.dialFn = func(_, _ string, _ time.Duration) error {
		dialCalls.Add(1)
		return nil
	}

	job, err := r.Run(t.Context(), newInitializedTestFunction(t), unusedLoopbackAddress(t), time.Second)
	if err != nil {
		t.Fatalf("unexpected Run error: %v", err)
	}
	if dialCalls.Load() != 1 {
		t.Fatalf("expected readiness dial to run once (no duplicate loop), got %d", dialCalls.Load())
	}

	// Stopping twice must not panic on closeGuardingClient or call Docker twice.
	if err := job.Stop(); err != nil {
		t.Fatalf("first job.Stop() failed: %v", err)
	}
	if err := job.Stop(); err != nil {
		t.Fatalf("second job.Stop() failed: %v", err)
	}

	if mock.stopCalls.Load() != 1 {
		t.Errorf("expected 1 ContainerStop call, got %d", mock.stopCalls.Load())
	}
	if mock.removeCalls.Load() != 1 {
		t.Errorf("expected 1 ContainerRemove call, got %d", mock.removeCalls.Load())
	}
	if mock.conn.closeCount.Load() != 1 {
		t.Errorf("expected 1 conn.Close call, got %d", mock.conn.closeCount.Load())
	}
	if mock.closeCalls.Load() != 1 {
		t.Errorf("expected 1 client.Close call, got %d", mock.closeCalls.Load())
	}
}

func TestRunner_CleansUpOnCopyStdioError(t *testing.T) {
	mock := newMockRunnerDockerClient(t)
	mock.attachErr = errors.New("attach failed")

	r := NewRunner(false, &bytes.Buffer{}, &bytes.Buffer{})
	r.newClient = func() (DockerClient, error) {
		return &closeGuardingClient{pimpl: mock}, nil
	}

	_, err := r.Run(t.Context(), newInitializedTestFunction(t), unusedLoopbackAddress(t), time.Second)
	if err == nil || !strings.Contains(err.Error(), "attach failed") {
		t.Fatalf("expected attach error, got: %v", err)
	}

	if mock.stopCalls.Load() != 0 {
		t.Errorf("expected 0 ContainerStop calls for unstarted container, got %d", mock.stopCalls.Load())
	}
	if mock.removeCalls.Load() != 1 {
		t.Errorf("expected 1 ContainerRemove call, got %d", mock.removeCalls.Load())
	}
	if mock.closeCalls.Load() != 1 {
		t.Errorf("expected 1 client.Close call, got %d", mock.closeCalls.Load())
	}
}

func TestRunner_CleansUpOnContainerStartError(t *testing.T) {
	mock := newMockRunnerDockerClient(t)
	mock.startErr = errors.New("start failed")

	r := NewRunner(false, &bytes.Buffer{}, &bytes.Buffer{})
	r.newClient = func() (DockerClient, error) {
		return &closeGuardingClient{pimpl: mock}, nil
	}

	_, err := r.Run(t.Context(), newInitializedTestFunction(t), unusedLoopbackAddress(t), time.Second)
	if err == nil || !strings.Contains(err.Error(), "start failed") {
		t.Fatalf("expected start error, got: %v", err)
	}

	if mock.stopCalls.Load() != 0 {
		t.Errorf("expected 0 ContainerStop calls when ContainerStart failed, got %d", mock.stopCalls.Load())
	}
	if mock.removeCalls.Load() != 1 {
		t.Errorf("expected 1 ContainerRemove call, got %d", mock.removeCalls.Load())
	}
	if mock.conn.closeCount.Load() != 1 {
		t.Errorf("expected 1 conn.Close call, got %d", mock.conn.closeCount.Load())
	}
	if mock.closeCalls.Load() != 1 {
		t.Errorf("expected 1 client.Close call, got %d", mock.closeCalls.Load())
	}
}

func TestRunner_CleansUpOnStartTimeout(t *testing.T) {
	mock := newMockRunnerDockerClient(t)
	r := NewRunner(false, &bytes.Buffer{}, &bytes.Buffer{})
	r.newClient = func() (DockerClient, error) {
		return &closeGuardingClient{pimpl: mock}, nil
	}
	r.dialFn = func(_, _ string, _ time.Duration) error {
		return errors.New("connection refused")
	}

	_, err := r.Run(t.Context(), newInitializedTestFunction(t), unusedLoopbackAddress(t), 40*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "did not become ready") {
		t.Fatalf("expected readiness timeout error, got: %v", err)
	}

	if mock.stopCalls.Load() != 1 {
		t.Errorf("expected 1 ContainerStop call, got %d", mock.stopCalls.Load())
	}
	if mock.removeCalls.Load() != 1 {
		t.Errorf("expected 1 ContainerRemove call, got %d", mock.removeCalls.Load())
	}
	if mock.conn.closeCount.Load() != 1 {
		t.Errorf("expected 1 conn.Close call, got %d", mock.conn.closeCount.Load())
	}
	if mock.closeCalls.Load() != 1 {
		t.Errorf("expected 1 client.Close call, got %d", mock.closeCalls.Load())
	}
}

func TestRunner_ZeroStartTimeoutWaitsUntilReady(t *testing.T) {
	mock := newMockRunnerDockerClient(t)
	r := NewRunner(false, &bytes.Buffer{}, &bytes.Buffer{})
	r.newClient = func() (DockerClient, error) {
		return &closeGuardingClient{pimpl: mock}, nil
	}
	var dialAttempts atomic.Int32
	r.dialFn = func(_, _ string, _ time.Duration) error {
		if dialAttempts.Add(1) < 2 {
			return errors.New("not ready yet")
		}
		return nil
	}

	job, err := r.Run(t.Context(), newInitializedTestFunction(t), unusedLoopbackAddress(t), 0)
	if err != nil {
		t.Fatalf("expected Run with startTimeout=0 to wait until ready, got error: %v", err)
	}
	if dialAttempts.Load() < 2 {
		t.Errorf("expected at least 2 dial attempts, got %d", dialAttempts.Load())
	}
	if err := job.Stop(); err != nil {
		t.Fatalf("unexpected error stopping job: %v", err)
	}
}

func TestRunner_CleansUpOnContextCancel(t *testing.T) {
	mock := newMockRunnerDockerClient(t)
	r := NewRunner(false, &bytes.Buffer{}, &bytes.Buffer{})
	r.newClient = func() (DockerClient, error) {
		return &closeGuardingClient{pimpl: mock}, nil
	}
	r.dialFn = func(_, _ string, _ time.Duration) error {
		return errors.New("not listening")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()

	_, err := r.Run(ctx, newInitializedTestFunction(t), unusedLoopbackAddress(t), 5*time.Second)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got: %v", err)
	}

	if mock.stopCalls.Load() != 1 || mock.removeCalls.Load() != 1 || mock.conn.closeCount.Load() != 1 || mock.closeCalls.Load() != 1 {
		t.Errorf("expected full cleanup on context cancellation, got stop=%d remove=%d connClose=%d clientClose=%d",
			mock.stopCalls.Load(), mock.removeCalls.Load(), mock.conn.closeCount.Load(), mock.closeCalls.Load())
	}
}

func TestRunner_FailsFastOnPrematureExit(t *testing.T) {
	mock := newMockRunnerDockerClient(t)
	mock.onStart = func() {
		mock.waitResultCh <- container.WaitResponse{StatusCode: 137}
	}

	r := NewRunner(false, &bytes.Buffer{}, &bytes.Buffer{})
	r.newClient = func() (DockerClient, error) {
		return &closeGuardingClient{pimpl: mock}, nil
	}
	r.dialFn = func(_, _ string, _ time.Duration) error {
		return errors.New("not listening")
	}

	start := time.Now()
	_, err := r.Run(t.Context(), newInitializedTestFunction(t), unusedLoopbackAddress(t), 5*time.Second)
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("expected fail-fast on premature container exit, took %v", elapsed)
	}
	if err == nil || !strings.Contains(err.Error(), "exited code 137") {
		t.Fatalf("expected exited code 137 error, got: %v", err)
	}
	if mock.stopCalls.Load() != 1 || mock.removeCalls.Load() != 1 || mock.conn.closeCount.Load() != 1 || mock.closeCalls.Load() != 1 {
		t.Errorf("expected full cleanup on premature exit, got stop=%d remove=%d connClose=%d clientClose=%d",
			mock.stopCalls.Load(), mock.removeCalls.Load(), mock.conn.closeCount.Load(), mock.closeCalls.Load())
	}
}

func TestRunner_StopAlwaysClosesConnAndClientOnStopError(t *testing.T) {
	mock := newMockRunnerDockerClient(t)
	mock.stopErr = errors.New("stop failed")

	r := NewRunner(false, &bytes.Buffer{}, &bytes.Buffer{})
	r.newClient = func() (DockerClient, error) {
		return &closeGuardingClient{pimpl: mock}, nil
	}
	r.dialFn = func(_, _ string, _ time.Duration) error {
		return nil
	}

	job, err := r.Run(t.Context(), newInitializedTestFunction(t), unusedLoopbackAddress(t), time.Second)
	if err != nil {
		t.Fatalf("unexpected Run error: %v", err)
	}

	stopErr := job.Stop()
	if stopErr == nil || !strings.Contains(stopErr.Error(), "stop failed") {
		t.Fatalf("expected stop error, got: %v", stopErr)
	}
	if mock.removeCalls.Load() != 1 || mock.conn.closeCount.Load() != 1 || mock.closeCalls.Load() != 1 {
		t.Errorf("expected remove, conn close, and client close even after stop error; got remove=%d connClose=%d clientClose=%d",
			mock.removeCalls.Load(), mock.conn.closeCount.Load(), mock.closeCalls.Load())
	}
}

func TestRunner_CleansUpOnNewJobError(t *testing.T) {
	mock := newMockRunnerDockerClient(t)
	r := NewRunner(false, &bytes.Buffer{}, &bytes.Buffer{})
	r.newClient = func() (DockerClient, error) {
		return &closeGuardingClient{pimpl: mock}, nil
	}
	r.dialFn = func(_, _ string, _ time.Duration) error {
		return nil
	}

	// Zero Created means f.Initialized() is false, so fn.NewJob fails after start.
	f := fn.Function{
		Root:    t.TempDir(),
		Name:    "uninitialized",
		Runtime: "go",
		Build:   fn.BuildSpec{Image: "example.com/test/fn:latest"},
	}

	_, err := r.Run(t.Context(), f, unusedLoopbackAddress(t), time.Second)
	if err == nil || !strings.Contains(err.Error(), "initialized function required") {
		t.Fatalf("expected NewJob initialized error, got: %v", err)
	}
	if mock.stopCalls.Load() != 1 || mock.removeCalls.Load() != 1 || mock.conn.closeCount.Load() != 1 || mock.closeCalls.Load() != 1 {
		t.Errorf("expected full cleanup on NewJob error, got stop=%d remove=%d connClose=%d clientClose=%d",
			mock.stopCalls.Load(), mock.removeCalls.Load(), mock.conn.closeCount.Load(), mock.closeCalls.Load())
	}
}
