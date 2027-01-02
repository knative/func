package mcp

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"knative.dev/func/pkg/mcp/mock"
)

// TestTool_Progress ensures that build and deploy send each line of output as
// a progress notification while the command runs, when the client asked for
// progress, and still return the whole output as the result.
func TestTool_Progress(t *testing.T) {
	for _, tool := range []string{"build", "deploy"} {
		t.Run(tool, func(t *testing.T) {
			lines := []string{"Building function image", "Pushing image", "Done"}
			executor := mock.NewExecutor()
			// The same output without streaming, so a tool that never streams
			// fails on the missing notifications, not on its result.
			executor.ExecuteFn = func(context.Context, string, ...string) ([]byte, error) {
				return []byte(strings.Join(lines, "\n") + "\n"), nil
			}
			executor.ExecuteStreamFn = func(_ context.Context, onLine func(string), subcommand string, _ ...string) ([]byte, error) {
				if subcommand != tool {
					t.Fatalf("expected subcommand %q, got %q", tool, subcommand)
				}
				for _, l := range lines {
					onLine(l)
				}
				return []byte(strings.Join(lines, "\n") + "\n"), nil
			}

			var (
				mu       sync.Mutex
				messages []string
				progress []float64
			)
			clientOpts := &mcp.ClientOptions{
				ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
					mu.Lock()
					defer mu.Unlock()
					if req.Params.ProgressToken != "tok" {
						t.Errorf("expected progress token %q, got %v", "tok", req.Params.ProgressToken)
					}
					messages = append(messages, req.Params.Message)
					progress = append(progress, req.Params.Progress)
				},
			}
			client, _, err := newTestPairWithClient(t, clientOpts, WithExecutor(executor))
			if err != nil {
				t.Fatal(err)
			}

			result, err := client.CallTool(t.Context(), &mcp.CallToolParams{
				Name:      tool,
				Arguments: map[string]any{"path": t.TempDir()},
				Meta:      mcp.Meta{"progressToken": "tok"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError {
				t.Fatalf("unexpected error result: %v", result.Content)
			}
			if !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "Done") {
				t.Fatalf("expected the command output in the result, got %v", result.Content)
			}

			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(messages, lines) {
				t.Fatalf("expected progress messages %q, got %q", lines, messages)
			}
			for i := 1; i < len(progress); i++ {
				if progress[i] <= progress[i-1] {
					t.Fatalf("progress must increase with each notification, got %v", progress)
				}
			}
		})
	}
}

// TestTool_Progress_NoToken ensures that without a progress token the tools
// run the command as before and send no notifications.
func TestTool_Progress_NoToken(t *testing.T) {
	executor := mock.NewExecutor()
	executor.ExecuteFn = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("Done\n"), nil
	}
	executor.ExecuteStreamFn = func(context.Context, func(string), string, ...string) ([]byte, error) {
		t.Fatal("ExecuteStream should not be used without a progress token")
		return nil, nil
	}
	client, _, err := newTestPair(t, WithExecutor(executor))
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "deploy",
		Arguments: map[string]any{"path": t.TempDir()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || !executor.ExecuteInvoked {
		t.Fatalf("expected deploy to run through Execute, got %v", result.Content)
	}
}

// TestDefaultExecutor_ExecuteStream verifies that ExecuteStream reports each
// line of stdout and stderr as it is written and returns the combined output.
func TestDefaultExecutor_ExecuteStream(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses a POSIX shell script")
	}
	script := filepath.Join(t.TempDir(), "steps.sh")
	body := "#!/bin/sh\necho one\necho two >&2\nprintf three\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	var got []string
	e := defaultExecutor{s: &Server{prefix: script}}
	out, err := e.ExecuteStream(t.Context(), func(l string) { got = append(got, l) }, "")
	if err != nil {
		t.Fatalf("unexpected error: %v\n%s", err, out)
	}
	if want := []string{"one", "two", "three"}; !slices.Equal(got, want) {
		t.Fatalf("expected lines %q, got %q", want, got)
	}
	if string(out) != "one\ntwo\nthree" {
		t.Fatalf("expected combined output %q, got %q", "one\ntwo\nthree", out)
	}
}
