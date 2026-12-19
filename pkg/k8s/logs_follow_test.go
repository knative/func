package k8s

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

type testPodWatcher struct {
	ch       chan watch.Event
	stopped  chan struct{}
	stopOnce sync.Once
}

func newTestPodWatcher(buf int) *testPodWatcher {
	return &testPodWatcher{
		ch:      make(chan watch.Event, buf),
		stopped: make(chan struct{}),
	}
}

func (w *testPodWatcher) Stop() {
	w.stopOnce.Do(func() {
		close(w.ch)
		close(w.stopped)
	})
}

func (w *testPodWatcher) ResultChan() <-chan watch.Event {
	return w.ch
}

type blockingStreamWriter struct {
	startedOnce sync.Once
	started     chan struct{}
	ctx         context.Context
}

func (w *blockingStreamWriter) Write(p []byte) (int, error) {
	w.startedOnce.Do(func() { close(w.started) })
	<-w.ctx.Done()
	return 0, w.ctx.Err()
}

func TestGetPodLogs_ClientCreationError(t *testing.T) {
	badConfig := filepath.Join(t.TempDir(), "bad-kubeconfig")
	if err := os.WriteFile(badConfig, []byte(":\n  - [invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", badConfig)

	_, err := GetPodLogs(t.Context(), "default", "pod-a", "")
	if err == nil {
		t.Fatal("expected error when kubeconfig is invalid, got nil")
	}
}

func TestEmptyContainerRejected(t *testing.T) {
	want := `no matching pod has a container "", only user-container`

	t.Run("snapshot", func(t *testing.T) {
		client := fake.NewClientset(runningPod("pod-a", "example.com/img:v1"))
		opts := snapshotOpts()
		opts.Container = ""

		err := snapshotPodLogs(t.Context(), client, "default", opts, &bytes.Buffer{})
		if err == nil || err.Error() != want {
			t.Fatalf("expected %q, got %v", want, err)
		}
	})

	t.Run("follow", func(t *testing.T) {
		client := fake.NewClientset(runningPod("pod-a", "example.com/img:v1"))
		opts := snapshotOpts()
		opts.Container = ""
		opts.Follow = true

		err := followPodLogs(t.Context(), client, "default", opts, &bytes.Buffer{})
		if err == nil || err.Error() != want {
			t.Fatalf("expected %q, got %v", want, err)
		}
	})

	t.Run("follow on scale-up", func(t *testing.T) {
		client := fake.NewClientset()
		w := newTestPodWatcher(2)
		client.PrependWatchReactor("pods", func(k8stesting.Action) (bool, watch.Interface, error) {
			return true, w, nil
		})
		w.ch <- watch.Event{Type: watch.Added, Object: runningPod("pod-a", "example.com/img:v1")}
		w.Stop()

		opts := snapshotOpts()
		opts.Container = ""
		opts.Follow = true

		err := followPodLogs(t.Context(), client, "default", opts, &bytes.Buffer{})
		if err == nil || err.Error() != want {
			t.Fatalf("expected %q, got %v", want, err)
		}
	})
}

func TestFollowPodLogs_UnexpectedWatchObjectAndWatchError(t *testing.T) {
	t.Run("ignores non-pod watch objects without panicking", func(t *testing.T) {
		client := fake.NewClientset()
		w := newTestPodWatcher(4)
		client.PrependWatchReactor("pods", func(k8stesting.Action) (bool, watch.Interface, error) {
			return true, w, nil
		})

		var requested atomic.Int32
		client.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
			if action.GetSubresource() == "log" {
				requested.Add(1)
			}
			return false, nil, nil
		})

		pod := runningPod("pod-a", "example.com/img:v1")
		w.ch <- watch.Event{Type: watch.Added, Object: &metav1.Status{Message: "unexpected"}}
		w.ch <- watch.Event{Type: watch.Added, Object: pod}
		w.Stop()

		out := &bytes.Buffer{}
		opts := snapshotOpts()
		opts.Follow = true
		if err := followPodLogs(t.Context(), client, "default", opts, out); err != nil {
			t.Fatalf("followPodLogs failed: %v", err)
		}
		if requested.Load() != 1 || out.String() != fakeLogs {
			t.Fatalf("expected logs from 1 pod (%q), got requests=%d out=%q", fakeLogs, requested.Load(), out.String())
		}
	})

	t.Run("returns error on watch.Error event", func(t *testing.T) {
		client := fake.NewClientset()
		w := newTestPodWatcher(2)
		client.PrependWatchReactor("pods", func(k8stesting.Action) (bool, watch.Interface, error) {
			return true, w, nil
		})

		w.ch <- watch.Event{
			Type: watch.Error,
			Object: &metav1.Status{
				Status:  metav1.StatusFailure,
				Reason:  metav1.StatusReasonExpired,
				Message: "too old resource version",
				Code:    410,
			},
		}
		w.Stop()

		opts := snapshotOpts()
		opts.Follow = true
		err := followPodLogs(t.Context(), client, "default", opts, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "watch error") {
			t.Fatalf("expected watch error, got: %v", err)
		}
	})

	t.Run("cancel with no pods is not an error", func(t *testing.T) {
		client := fake.NewClientset()
		w := newTestPodWatcher(2)
		client.PrependWatchReactor("pods", func(k8stesting.Action) (bool, watch.Interface, error) {
			return true, w, nil
		})

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		w.ch <- watch.Event{
			Type: watch.Error,
			Object: &metav1.Status{
				Status:  metav1.StatusFailure,
				Message: "unable to decode an event from the watch stream: context canceled",
			},
		}
		w.Stop()

		opts := snapshotOpts()
		opts.Follow = true
		err := followPodLogs(ctx, client, "default", opts, &bytes.Buffer{})
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled follow returned %q; expected nil or context.Canceled", err)
		}
	})

	t.Run("watch error is not masked by later context cancellation", func(t *testing.T) {
		client := fake.NewClientset()
		w := newTestPodWatcher(4)
		client.PrependWatchReactor("pods", func(k8stesting.Action) (bool, watch.Interface, error) {
			return true, w, nil
		})

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		out := &blockingStreamWriter{
			started: make(chan struct{}),
			ctx:     ctx,
		}
		opts := snapshotOpts()
		opts.Follow = true

		errCh := make(chan error, 1)
		go func() {
			errCh <- followPodLogs(ctx, client, "default", opts, out)
		}()

		pod := runningPod("pod-a", "example.com/img:v1")
		pod.UID = types.UID("uid-1")
		w.ch <- watch.Event{Type: watch.Added, Object: pod}

		select {
		case <-out.started:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for stream to start")
		}

		w.ch <- watch.Event{
			Type: watch.Error,
			Object: &metav1.Status{
				Status:  metav1.StatusFailure,
				Reason:  metav1.StatusReasonExpired,
				Message: "too old resource version",
				Code:    410,
			},
		}

		// Wait until followPodLogs handles the watch.Error and stops w while
		// ctx is still active, then cancel active streams.
		select {
		case <-w.stopped:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for watch to stop after watch.Error")
		}
		cancel()

		err := <-errCh
		if err == nil || !strings.Contains(err.Error(), "too old resource version") {
			t.Fatalf("expected watch error to surface, got: %v", err)
		}
		if errors.Is(err, context.Canceled) {
			t.Fatalf("expected watch error not to wrap context.Canceled, got: %v", err)
		}
	})
}

func TestFollowPodLogs_DedupAndContainerRestarts(t *testing.T) {
	client := fake.NewClientset()
	w := newTestPodWatcher(8)
	client.PrependWatchReactor("pods", func(k8stesting.Action) (bool, watch.Interface, error) {
		return true, w, nil
	})

	var logCalls atomic.Int32
	client.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() == "log" {
			logCalls.Add(1)
		}
		return false, nil, nil
	})

	podWithContainer := func(uid, containerID string, restarts int32, terminated bool) *corev1.Pod {
		p := runningPod("pod-a", "example.com/img:v1")
		p.UID = types.UID(uid)
		p.Status.ContainerStatuses[0].ContainerID = containerID
		p.Status.ContainerStatuses[0].RestartCount = restarts
		if terminated {
			p.Status.ContainerStatuses[0].State = corev1.ContainerState{
				Terminated: &corev1.ContainerStateTerminated{ExitCode: 0},
			}
		}
		return p
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	out := &SynchronizedBuffer{}
	opts := snapshotOpts()
	opts.Follow = true

	copyDone := make(chan string, 8)
	errCh := make(chan error, 1)
	go func() {
		errCh <- followPodLogsWithNotify(ctx, client, "default", opts, out, func(key string) {
			copyDone <- key
		})
	}()

	// Initial container instance completes cleanly.
	w.ch <- watch.Event{Type: watch.Added, Object: podWithContainer("uid-1", "containerd://c1", 0, false)}
	select {
	case gotKey := <-copyDone:
		if want := "uid-1/containerd://c1"; gotKey != want {
			t.Fatalf("expected completed key %q, got %q", want, gotKey)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for initial log copy to complete")
	}

	// Status updates on the same container instance must not replay its logs.
	w.ch <- watch.Event{Type: watch.Modified, Object: podWithContainer("uid-1", "containerd://c1", 0, true)}
	w.ch <- watch.Event{Type: watch.Modified, Object: podWithContainer("uid-1", "containerd://c1", 0, true)}

	// A restarted container in the same pod gets a new ContainerID and must stream.
	w.ch <- watch.Event{Type: watch.Modified, Object: podWithContainer("uid-1", "containerd://c2", 1, false)}
	select {
	case gotKey := <-copyDone:
		if want := "uid-1/containerd://c2"; gotKey != want {
			t.Fatalf("expected restarted key %q, got %q", want, gotKey)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for restarted container log copy")
	}

	// A recreated pod sharing the same name with a new UID must also stream.
	w.ch <- watch.Event{Type: watch.Added, Object: podWithContainer("uid-2", "containerd://c1", 0, false)}
	select {
	case gotKey := <-copyDone:
		if want := "uid-2/containerd://c1"; gotKey != want {
			t.Fatalf("expected new UID key %q, got %q", want, gotKey)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for recreated pod log copy")
	}

	w.Stop()
	if err := <-errCh; err != nil {
		t.Fatalf("followPodLogs returned error: %v", err)
	}
	if logCalls.Load() != 3 {
		t.Errorf("expected 3 log fetches (initial, restart, recreated pod), got %d", logCalls.Load())
	}
	if want := fakeLogs + fakeLogs + fakeLogs; out.String() != want {
		t.Errorf("expected %q, got %q", want, out.String())
	}
}

func TestFollowPodLogs_RetriesAfterStreamError(t *testing.T) {
	client := fake.NewClientset()
	w := newTestPodWatcher(4)
	client.PrependWatchReactor("pods", func(k8stesting.Action) (bool, watch.Interface, error) {
		return true, w, nil
	})

	// The first log request fails, later ones stream.
	var logCalls atomic.Int32
	client.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() == "log" && logCalls.Add(1) == 1 {
			return true, nil, errors.New("stream broke")
		}
		return false, nil, nil
	})

	pod := runningPod("pod-a", "example.com/img:v1")
	pod.UID = "uid-1"
	pod.Status.ContainerStatuses[0].ContainerID = "containerd://c1"

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	out := &SynchronizedBuffer{}
	opts := snapshotOpts()
	opts.Follow = true

	copyDone := make(chan string, 4)
	errCh := make(chan error, 1)
	go func() {
		errCh <- followPodLogsWithNotify(ctx, client, "default", opts, out, func(key string) {
			copyDone <- key
		})
	}()

	wait := func(what string) {
		select {
		case <-copyDone:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", what)
		}
	}

	w.ch <- watch.Event{Type: watch.Added, Object: pod}
	wait("the failed stream")

	// The next event for the same container instance must stream it again.
	w.ch <- watch.Event{Type: watch.Modified, Object: pod}
	wait("the retried stream")

	w.Stop()
	<-errCh
	if n := logCalls.Load(); n != 2 {
		t.Errorf("expected 2 log requests (failed, retried), got %d", n)
	}
	if out.String() != fakeLogs {
		t.Errorf("expected %q, got %q", fakeLogs, out.String())
	}
}

func TestFollowPodLogs_ConcurrentPodsRaceSafe(t *testing.T) {
	client := fake.NewClientset()
	w := newTestPodWatcher(8)
	client.PrependWatchReactor("pods", func(k8stesting.Action) (bool, watch.Interface, error) {
		return true, w, nil
	})

	for _, name := range []string{"pod-1", "pod-2", "pod-3"} {
		pod := runningPod(name, "example.com/img:v1")
		pod.UID = types.UID("uid-" + name)
		w.ch <- watch.Event{Type: watch.Added, Object: pod}
	}
	w.Stop()

	// Intentionally pass an unsynchronized bytes.Buffer to verify followPodLogs
	// synchronizes concurrent writes internally under -race.
	out := &bytes.Buffer{}
	opts := snapshotOpts()
	opts.Follow = true
	if err := followPodLogs(t.Context(), client, "default", opts, out); err != nil {
		t.Fatalf("followPodLogs failed: %v", err)
	}
	if count := strings.Count(out.String(), fakeLogs); count != 3 {
		t.Errorf("expected 3 pods' logs in output, got %d (%q)", count, out.String())
	}
}
