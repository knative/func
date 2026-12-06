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

func multiContainerPod(name, image string) *corev1.Pod {
	pod := runningPod(name, image)
	pod.Spec.Containers = append(pod.Spec.Containers,
		corev1.Container{Name: "queue-proxy", Image: "example.com/queue-proxy:v1"})
	pod.Status.ContainerStatuses = append(pod.Status.ContainerStatuses, corev1.ContainerStatus{
		Name:  "queue-proxy",
		State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
	})
	return pod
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

func TestGetPodLogs_StreamsAndResolvesEmptyContainer(t *testing.T) {
	client := fake.NewClientset(multiContainerPod("pod-a", "example.com/img:v1"))

	logs, err := getPodLogs(t.Context(), client, "default", "pod-a", "")
	if err != nil {
		t.Fatalf("unexpected error with empty container: %v", err)
	}
	if logs != fakeLogs {
		t.Errorf("expected %q, got %q", fakeLogs, logs)
	}

	podLogOpts := requestedPodLogOptions(t, client)
	if podLogOpts.Container != "user-container" {
		t.Errorf("expected resolved container %q, got %q", "user-container", podLogOpts.Container)
	}
}

func TestEmptyContainerSelectsFirstAndSendsContainerName(t *testing.T) {
	t.Run("snapshot", func(t *testing.T) {
		client := fake.NewClientset(
			multiContainerPod("pod-a", "example.com/img:v1"),
			multiContainerPod("pod-b", "example.com/img:v2"),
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
		if got := requestedPodLogOptions(t, client).Container; got != "user-container" {
			t.Errorf("expected resolved container %q, got %q", "user-container", got)
		}
		if want := fakeLogs + "\n"; out.String() != want {
			t.Errorf("expected %q, got %q", want, out.String())
		}
	})

	t.Run("follow", func(t *testing.T) {
		pod := multiContainerPod("pod-a", "example.com/img:v1")
		client := fake.NewClientset(pod)
		w := newTestPodWatcher(2)
		client.PrependWatchReactor("pods", func(k8stesting.Action) (bool, watch.Interface, error) {
			return true, w, nil
		})
		w.ch <- watch.Event{Type: watch.Added, Object: pod}
		w.Stop()

		opts := PodLogsOptions{
			Namespace:     "default",
			LabelSelector: "app=test",
			Follow:        true,
		}
		out := &bytes.Buffer{}
		if err := followPodLogs(t.Context(), client, "default", opts, out); err != nil {
			t.Fatalf("followPodLogs failed: %v", err)
		}
		if got := requestedPodLogOptions(t, client).Container; got != "user-container" {
			t.Errorf("expected resolved container %q, got %q", "user-container", got)
		}
		if out.String() != fakeLogs {
			t.Errorf("expected %q, got %q", fakeLogs, out.String())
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
