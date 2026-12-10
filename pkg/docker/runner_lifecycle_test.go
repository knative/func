package docker

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	fn "knative.dev/func/pkg/functions"
)

func TestRunnerCleansUpFailedStartup(t *testing.T) {
	startupErr := errors.New("startup failed")
	stopErr := errors.New("stop failed")
	for _, tc := range []struct {
		name      string
		want      string
		cause     error
		configure func(*runTestClient, context.CancelFunc)
	}{
		{"create", "unable to create container", startupErr, func(c *runTestClient, _ context.CancelFunc) { c.createErr = startupErr }},
		{"attach", "unable to attach", startupErr, func(c *runTestClient, _ context.CancelFunc) { c.attachErr = startupErr }},
		{"start", "unable to start container", startupErr, func(c *runTestClient, _ context.CancelFunc) {
			c.start = func() error { return startupErr }
			c.stopErr = stopErr
		}},
		{"exits before readiness", "exited code 23", nil, func(c *runTestClient, _ context.CancelFunc) {
			c.start = func() error {
				c.result <- container.WaitResponse{StatusCode: 23}
				return nil
			}
		}},
		{"stdio closes before exit", "exited code 23", nil, func(c *runTestClient, _ context.CancelFunc) {
			c.start = func() error {
				_ = c.peer.Close()
				time.Sleep(50 * time.Millisecond) // let stdio reach EOF before the exit result
				c.result <- container.WaitResponse{StatusCode: 23}
				return nil
			}
		}},
		{"wait error", "wait failed", startupErr, func(c *runTestClient, _ context.CancelFunc) {
			c.start = func() error {
				c.waitError <- fmt.Errorf("wait failed: %w", startupErr)
				return nil
			}
		}},
		{"timeout", "did not become ready", nil, func(*runTestClient, context.CancelFunc) {}},
		{"cancellation", "context canceled", context.Canceled, func(c *runTestClient, cancel context.CancelFunc) {
			c.start = func() error { cancel(); return nil }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			runner, c := newRunTestClient(t)
			tc.configure(c, cancel)
			timeout := 5 * time.Second
			if tc.name == "timeout" {
				timeout = 250 * time.Millisecond
			}
			_, err := runner.Run(ctx, runTestFunction(t), freeRunTestAddress(t), timeout)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Run() = %v, want error containing %q", err, tc.want)
			}
			if tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Errorf("Run() = %v, want cause %v", err, tc.cause)
			}
			if c.stopErr != nil && (!errors.Is(err, c.stopErr) || !c.forceRemove) {
				t.Errorf("Run() = %v, forced removal = %t, want stop error and forced removal", err, c.forceRemove)
			}
			if !c.closed || c.created != c.removed || c.attached != c.conn.closed {
				t.Errorf("cleanup: client closed = %t, container created/removed = %t/%t, connection attached/closed = %t/%t",
					c.closed, c.created, c.removed, c.attached, c.conn.closed)
			}
			if c.waitContext != nil && c.waitContext.Err() == nil {
				t.Error("container wait context still active after failure")
			}
		})
	}
}

func TestRunnerReadyJobCanStop(t *testing.T) {
	runner, c := newRunTestClient(t)
	addr := freeRunTestAddress(t)
	c.start = func() error {
		listener, err := net.Listen("tcp", addr)
		if err != nil {
			return err
		}
		t.Cleanup(func() { _ = listener.Close() })
		return nil
	}
	job, err := runner.Run(t.Context(), runTestFunction(t), addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if c.waitCondition != container.WaitConditionNextExit || c.closed || c.removed {
		t.Errorf("startup: wait condition = %q, client closed = %t, container removed = %t", c.waitCondition, c.closed, c.removed)
	}
	if err := job.Stop(); err != nil {
		t.Fatal(err)
	}
	if !c.closed || !c.removed || !c.conn.closed || c.waitContext.Err() == nil {
		t.Error("Stop did not release all resources")
	}
}

func TestRunnerCleansUpWhenJobFails(t *testing.T) {
	runner, c := newRunTestClient(t)
	addr := freeRunTestAddress(t)
	c.start = func() error {
		listener, err := net.Listen("tcp", addr)
		if err != nil {
			return err
		}
		t.Cleanup(func() { _ = listener.Close() })
		return nil
	}
	f := runTestFunction(t)
	f.Created = time.Time{} // fn.NewJob rejects an uninitialized function
	job, err := runner.Run(t.Context(), f, addr, 2*time.Second)
	if err == nil || job != nil {
		t.Fatalf("Run() = %v, %v, want nil job and an error", job, err)
	}
	if !c.closed || !c.removed || !c.conn.closed {
		t.Errorf("cleanup: client closed = %t, container removed = %t, connection closed = %t", c.closed, c.removed, c.conn.closed)
	}
}

func TestWaitForContainerPrefersQueuedExit(t *testing.T) {
	want := errors.New("exited")
	for range 20 {
		errs := make(chan error, 1)
		errs <- want
		// A zero timeout makes the deadline ready together with the queued exit.
		if err := waitForContainer(t.Context(), DefaultHost, "0", 0, errs); !errors.Is(err, want) {
			t.Fatalf("waitForContainer() = %v, want %v", err, want)
		}
	}
}

func freeRunTestAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", DefaultHost+":0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func runTestFunction(t *testing.T) fn.Function {
	return fn.Function{
		Root: t.TempDir(), Created: time.Now(),
		Build: fn.BuildSpec{Image: "example.com/function:latest"},
	}
}

type runTestClient struct {
	DockerClient
	conn                          *runTestConn
	peer                          net.Conn
	result                        chan container.WaitResponse
	waitError                     chan error
	waitContext                   context.Context
	waitCondition                 container.WaitCondition
	start                         func() error
	createErr, attachErr, stopErr error
	created, attached, removed    bool
	closed, forceRemove           bool
}

func newRunTestClient(t *testing.T) (*Runner, *runTestClient) {
	t.Helper()
	conn, peer := net.Pipe()
	t.Cleanup(func() { _ = conn.Close(); _ = peer.Close() })
	c := &runTestClient{
		conn: &runTestConn{Conn: conn}, peer: peer, result: make(chan container.WaitResponse, 1), waitError: make(chan error, 1),
		start: func() error { return nil },
	}
	runner := NewRunner(false, io.Discard, io.Discard)
	runner.newClient = func(string) (DockerClient, string, error) { return c, "", nil }
	return runner, c
}

func (c *runTestClient) ContainerCreate(context.Context, client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
	if c.createErr != nil {
		return client.ContainerCreateResult{}, c.createErr
	}
	c.created = true
	return client.ContainerCreateResult{ID: "container-id"}, nil
}

func (c *runTestClient) ContainerAttach(context.Context, string, client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
	if c.attachErr != nil {
		return client.ContainerAttachResult{}, c.attachErr
	}
	c.attached = true
	return client.ContainerAttachResult{HijackedResponse: client.HijackedResponse{Conn: c.conn, Reader: bufio.NewReader(c.conn)}}, nil
}

func (c *runTestClient) ContainerWait(ctx context.Context, _ string, opts client.ContainerWaitOptions) client.ContainerWaitResult {
	c.waitContext = ctx
	c.waitCondition = opts.Condition
	go func() { // like Moby, report the canceled wait
		<-ctx.Done()
		select {
		case c.waitError <- ctx.Err():
		default:
		}
	}()
	return client.ContainerWaitResult{Result: c.result, Error: c.waitError}
}

func (c *runTestClient) ContainerStart(context.Context, string, client.ContainerStartOptions) (client.ContainerStartResult, error) {
	return client.ContainerStartResult{}, c.start()
}

func (c *runTestClient) ContainerStop(ctx context.Context, _ string, _ client.ContainerStopOptions) (client.ContainerStopResult, error) {
	if err := ctx.Err(); err != nil {
		return client.ContainerStopResult{}, err
	}
	return client.ContainerStopResult{}, c.stopErr
}

func (c *runTestClient) ContainerRemove(ctx context.Context, _ string, opts client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
	if err := ctx.Err(); err != nil {
		return client.ContainerRemoveResult{}, err
	}
	c.removed = true
	c.forceRemove = opts.Force
	return client.ContainerRemoveResult{}, nil
}

func (c *runTestClient) Close() error {
	c.closed = true
	return nil
}

type runTestConn struct {
	net.Conn
	closed bool
}

func (c *runTestConn) Close() error {
	c.closed = true
	return c.Conn.Close()
}
