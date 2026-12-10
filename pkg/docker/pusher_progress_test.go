package docker

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/client"

	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/oci"
)

func TestDockerFallbackPushFinishesProgressOnFailure(t *testing.T) {
	want := errors.New("registry unavailable")
	pusher := NewPusher(
		WithPusherDockerClientFactory(func() (PusherDockerClient, error) { return fallbackPushTestClient{}, nil }),
		WithTransport(pushTestTransport{err: want}),
	)
	output := pushProgressOutput{finished: make(chan struct{})}
	f := fn.Function{Build: fn.BuildSpec{Image: "registry.example.com/functions/f:latest"}}
	if _, err := pusher.push(t.Context(), f, oci.Credentials{}, output); !errors.Is(err, want) {
		t.Fatalf("push() error = %v, want %v", err, want)
	}
	select {
	case <-output.finished:
	default:
		t.Error("push returned before the progress worker finished")
	}
}

type fallbackPushTestClient struct{ PusherDockerClient }

func (fallbackPushTestClient) Ping(context.Context, client.PingOptions) (client.PingResult, error) {
	return client.PingResult{}, nil
}

func (fallbackPushTestClient) ImageInspect(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
	return client.ImageInspectResult{InspectResponse: image.InspectResponse{ID: "sha256:" + strings.Repeat("a", 64)}}, nil
}

func (fallbackPushTestClient) Close() error { return nil }

type pushTestTransport struct{ err error }

func (t pushTestTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, t.err }

type pushProgressOutput struct{ finished chan struct{} }

func (o pushProgressOutput) Write(p []byte) (int, error) {
	if string(p) == "\n" {
		close(o.finished)
	}
	return len(p), nil
}
