package k8s

import (
	"bytes"
	"context"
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
	stopOnce sync.Once
}

func newTestPodWatcher(buf int) *testPodWatcher {
	return &testPodWatcher{
		ch: make(chan watch.Event, buf),
	}
}

func (w *testPodWatcher) Stop() {
	w.stopOnce.Do(func() {
		close(w.ch)
	})
}

func (w *testPodWatcher) ResultChan() <-chan watch.Event {
	return w.ch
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

func TestGetPodLogs_StreamsAndAllowsEmptyContainer(t *testing.T) {
	client := fake.NewClientset(runningPod("pod-a", "example.com/img:v1"))

	logs, err := getPodLogs(t.Context(), client, "default", "pod-a", "")
	if err != nil {
		t.Fatalf("unexpected error with empty container: %v", err)
	}
	if logs != fakeLogs {
		t.Errorf("expected %q, got %q", fakeLogs, logs)
	}

	podLogOpts := requestedPodLogOptions(t, client)
	if podLogOpts.Container != "" {
		t.Errorf("expected empty container in PodLogOptions, got %q", podLogOpts.Container)
	}
}

func TestSnapshotPodLogs_EmptyContainerSelectsFirst(t *testing.T) {
	client := fake.NewClientset(
		runningPod("pod-a", "example.com/img:v1"),
		runningPod("pod-b", "example.com/img:v2"),
	)

	opts := PodLogsOptions{
		Namespace:     "default",
		LabelSelector: "app=test",
		Image:         "example.com/img:v2",
	}

	out := &bytes.Buffer{}
	if err := snapshotPodLogs(t.Context(), client, "default", opts, out); err != nil {
		t.Fatalf("snapshotPodLogs failed: %v", err)
	}

	if want := fakeLogs + "\n"; out.String() != want {
		t.Errorf("expected %q, got %q", want, out.String())
	}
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
				Reason:  metav1.StatusReasonForbidden,
				Message: "pods watch forbidden",
				Code:    403,
			},
		}

		opts := snapshotOpts()
		opts.Follow = true
		err := followPodLogs(t.Context(), client, "default", opts, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "watch error") {
			t.Fatalf("expected watch error, got: %v", err)
		}
	})
}

type notifyingBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	wrote chan struct{}
}

func (b *notifyingBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	n, err := b.buf.Write(p)
	b.mu.Unlock()
	select {
	case b.wrote <- struct{}{}:
	default:
	}
	return n, err
}

func (b *notifyingBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestFollowPodLogs_NoDuplicateLogsOnPodUpdates(t *testing.T) {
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

	podV1 := runningPod("pod-a", "example.com/img:v1")
	podV1.UID = types.UID("uid-1")
	podV1Modified := runningPod("pod-a", "example.com/img:v1")
	podV1Modified.UID = types.UID("uid-1")
	podV1Modified.Status.ContainerStatuses[0].State = corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{ExitCode: 0},
	}

	// Recreated pod sharing the same name must still be collected.
	podV2 := runningPod("pod-a", "example.com/img:v1")
	podV2.UID = types.UID("uid-2")

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	out := &notifyingBuffer{wrote: make(chan struct{}, 8)}
	opts := snapshotOpts()
	opts.Follow = true

	errCh := make(chan error, 1)
	go func() {
		errCh <- followPodLogs(ctx, client, "default", opts, out)
	}()

	w.ch <- watch.Event{Type: watch.Added, Object: podV1}
	select {
	case <-out.wrote:
	case <-ctx.Done():
		t.Fatal("timed out waiting for initial log write")
	}
	// Allow the initial copyPodLogs goroutine to finish and return nil before
	// sending status updates on the same pod UID.
	time.Sleep(15 * time.Millisecond)

	// Subsequent status updates for uid-1 must not replay its logs.
	w.ch <- watch.Event{Type: watch.Modified, Object: podV1Modified}
	w.ch <- watch.Event{Type: watch.Modified, Object: podV1Modified}
	// A new pod UID with the same name must stream its logs.
	w.ch <- watch.Event{Type: watch.Added, Object: podV2}
	w.Stop()

	if err := <-errCh; err != nil {
		t.Fatalf("followPodLogs returned error: %v", err)
	}
	if logCalls.Load() != 2 {
		t.Errorf("expected exactly 2 pod log fetches (1 per UID), got %d", logCalls.Load())
	}
	if want := fakeLogs + fakeLogs; out.String() != want {
		t.Errorf("expected %q, got %q", want, out.String())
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
