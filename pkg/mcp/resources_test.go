package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/mcp/mock"
)

// functionStateURI returns the func://function resource URI for the given
// path, percent-encoding everything except RFC 3986 unreserved characters
// (as RFC 6570 form-style query expansion does).
func functionStateURI(path string) string {
	var b strings.Builder
	for i := 0; i < len(path); i++ {
		c := path[i]
		if ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9') ||
			c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return "func://function?path=" + b.String()
}

// readResourceText reads a resource and returns its single content.
func readResourceText(t *testing.T, client *mcp.ClientSession, uri string) *mcp.ResourceContents {
	t.Helper()
	result, err := client.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		t.Fatalf("reading %q: %v", uri, err)
	}
	if len(result.Contents) != 1 {
		t.Fatalf("expected 1 content, got %d", len(result.Contents))
	}
	return result.Contents[0]
}

// TestResource_FunctionState verifies that func://function reads the
// Function at the given path rather than the server's working directory.
func TestResource_FunctionState(t *testing.T) {
	root := t.TempDir()
	appA := filepath.Join(root, "app-a")
	appB := filepath.Join(root, "app-b")
	empty := filepath.Join(root, "empty")
	for _, dir := range []string{appA, appB, empty} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []fn.Function{
		{Name: "app-a", Runtime: "go", Registry: "quay.io/user", Root: appA},
		{Name: "app-b", Runtime: "go", Registry: "quay.io/user", Root: appB},
	} {
		if _, err := fn.New().Init(f); err != nil {
			t.Fatal(err)
		}
	}

	// Start the server inside a different Function (app-a), so a handler
	// that reads the working directory would return the wrong Function.
	cwd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(cwd) }) // Change back out before cleanup on Windows
	_ = os.Chdir(appA)

	client, _, err := newTestPair(t)
	if err != nil {
		t.Fatal(err)
	}

	// Errors are returned as text/plain content.
	errorCases := []struct {
		name string
		uri  string
		want string
	}{
		{"no path", "func://function", "path must be absolute"},
		{"relative path", "func://function?path=app-b", "path must be absolute"},
		{"no Function at path", functionStateURI(empty), "no Function found"},
	}
	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			content := readResourceText(t, client, tc.uri)
			if content.MIMEType != "text/plain" {
				t.Fatalf("expected MIME type 'text/plain' for error, got %q", content.MIMEType)
			}
			if !strings.Contains(content.Text, tc.want) {
				t.Fatalf("expected error message to contain %q, got: %s", tc.want, content.Text)
			}
		})
	}

	// Success: the Function at the given path, not the working directory.
	content := readResourceText(t, client, functionStateURI(appB))
	if content.MIMEType != "application/json" {
		t.Fatalf("expected MIME type 'application/json', got %q", content.MIMEType)
	}
	var state fn.Function
	if err := json.Unmarshal([]byte(content.Text), &state); err != nil {
		t.Fatalf("failed to unmarshal function state: %v", err)
	}
	if state.Name != "app-b" {
		t.Fatalf("expected Name='app-b' (from path), got %q", state.Name)
	}
	if state.Runtime != "go" {
		t.Fatalf("expected Runtime='go', got %q", state.Runtime)
	}
	if state.Created.IsZero() {
		t.Fatal("expected Created timestamp to be set")
	}
}

// TestResource_Help verifies that every help resource handler invokes the
// executor with an empty subcommand and the correct command arguments ending
// with "--help". This is the regression test for the bug where the empty
// subcommand was unconditionally appended, injecting a spurious "" argument
// into every help command.
func TestResource_Help(t *testing.T) {
	cases := []struct {
		name     string
		uri      string
		wantArgs []string // arguments expected after the empty subcommand
	}{
		{
			name:     "root help",
			uri:      "func://help",
			wantArgs: []string{"--help"},
		},
		{
			name:     "version help",
			uri:      "func://help/version",
			wantArgs: []string{"version", "--help"},
		},
		{
			name:     "create help",
			uri:      "func://help/create",
			wantArgs: []string{"create", "--help"},
		},
		{
			name:     "build help",
			uri:      "func://help/build",
			wantArgs: []string{"build", "--help"},
		},
		{
			name:     "deploy help",
			uri:      "func://help/deploy",
			wantArgs: []string{"deploy", "--help"},
		},
		{
			name:     "list help",
			uri:      "func://help/list",
			wantArgs: []string{"list", "--help"},
		},
		{
			name:     "delete help",
			uri:      "func://help/delete",
			wantArgs: []string{"delete", "--help"},
		},
		{
			name:     "run help",
			uri:      "func://help/run",
			wantArgs: []string{"run", "--help"},
		},
		{
			name:     "config volumes help",
			uri:      "func://help/config/volumes",
			wantArgs: []string{"config", "volumes", "--help"},
		},
		{
			name:     "config volumes add help",
			uri:      "func://help/config/volumes/add",
			wantArgs: []string{"config", "volumes", "add", "--help"},
		},
		{
			name:     "config labels help",
			uri:      "func://help/config/labels",
			wantArgs: []string{"config", "labels", "--help"},
		},
		{
			name:     "config labels add help",
			uri:      "func://help/config/labels/add",
			wantArgs: []string{"config", "labels", "add", "--help"},
		},
		{
			name:     "config envs help",
			uri:      "func://help/config/envs",
			wantArgs: []string{"config", "envs", "--help"},
		},
		{
			name:     "config envs add help",
			uri:      "func://help/config/envs/add",
			wantArgs: []string{"config", "envs", "add", "--help"},
		},
		{
			name:     "repository list help",
			uri:      "func://help/repository/list",
			wantArgs: []string{"repository", "list", "--help"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const helpOutput = "Usage: func ...\n"

			executor := mock.NewExecutor()
			executor.ExecuteFn = func(_ context.Context, subcommand string, args ...string) ([]byte, error) {
				// subcommand must always be empty: help resources encode the
				// command path entirely in args, not in the subcommand field.
				if subcommand != "" {
					t.Errorf("expected empty subcommand, got %q", subcommand)
				}
				// No arg may be an empty string — that was the original bug.
				for i, a := range args {
					if a == "" {
						t.Errorf("args[%d] is an empty string (full args: %v)", i, args)
					}
				}
				if len(args) != len(tc.wantArgs) {
					t.Fatalf("expected args %v, got %v", tc.wantArgs, args)
				}
				for i := range args {
					if args[i] != tc.wantArgs[i] {
						t.Errorf("args[%d] = %q, want %q", i, args[i], tc.wantArgs[i])
					}
				}
				return []byte(helpOutput), nil
			}

			client, _, err := newTestPair(t, WithExecutor(executor))
			if err != nil {
				t.Fatal(err)
			}

			result, err := client.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: tc.uri})
			if err != nil {
				t.Fatalf("ReadResource(%q): %v", tc.uri, err)
			}

			if len(result.Contents) != 1 {
				t.Fatalf("expected 1 content, got %d", len(result.Contents))
			}
			if result.Contents[0].Text != helpOutput {
				t.Errorf("expected output %q, got %q", helpOutput, result.Contents[0].Text)
			}
			if !executor.ExecuteInvoked {
				t.Fatal("executor was not invoked")
			}
		})
	}
}

// TestResource_HelpInstructionsRegistered verifies that every help resource
// URI referenced in the server instructions is actually registered, so an
// agent following the instructions never hits "resource not found".
func TestResource_HelpInstructionsRegistered(t *testing.T) {
	client, _, err := newTestPair(t)
	if err != nil {
		t.Fatal(err)
	}

	listed, err := client.ListResources(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	registered := make(map[string]bool, len(listed.Resources))
	for _, r := range listed.Resources {
		registered[r.URI] = true
	}

	// Both the readonly and non-readonly instructions must be covered.
	re := regexp.MustCompile(`func://help(?:/[a-z0-9-]+)*`)
	for name, text := range map[string]string{
		"instructions":          instructionsBody,
		"readonly instructions": readonlyWarning + instructionsBody,
	} {
		uris := re.FindAllString(text, -1)
		if len(uris) == 0 {
			t.Fatalf("%s: no func://help URIs found; is the pattern stale?", name)
		}
		for _, uri := range uris {
			if !registered[uri] {
				t.Errorf("%s references %q, which is not a registered resource", name, uri)
			}
		}
	}
}

// TestInstructions_MentionEveryTool guards against the agent instructions
// drifting from the tool set: every registered tool must be named in the
// instructions, otherwise agents (who are told to read them first) have no
// guidance for it.
func TestInstructions_MentionEveryTool(t *testing.T) {
	client, _, err := newTestPair(t)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := client.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) == 0 {
		t.Fatal("no tools registered; discovery is broken")
	}
	for _, tool := range listed.Tools {
		if !strings.Contains(instructionsBody, "`"+tool.Name+"`") &&
			!strings.Contains(instructionsBody, tool.Name+",") &&
			!strings.Contains(instructionsBody, tool.Name+"\n") {
			t.Errorf("tool %q is not mentioned in instructions.md", tool.Name)
		}
	}
}

// TestReadonlyWarning_ListsGuardedRepositoryTools ensures the read-only
// warning names the repository tools which are refused in read-only mode,
// and agrees with the handlers: each named tool must actually be refused,
// and the read-only one must not be.
func TestReadonlyWarning_ListsGuardedRepositoryTools(t *testing.T) {
	client, _, err := newTestPairWithReadonly(t, true)
	if err != nil {
		t.Fatal(err)
	}

	guarded := map[string]map[string]any{
		"repository_add":    {"name": "x", "url": "https://example.com/templates"},
		"repository_rename": {"old": "x", "new": "y"},
		"repository_remove": {"name": "x"},
	}
	for tool, args := range guarded {
		if !strings.Contains(readonlyWarning, tool) {
			t.Errorf("readonly warning does not mention %q", tool)
		}
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError {
			t.Errorf("%q is listed as disabled in read-only mode but was accepted", tool)
		}
	}

	if !strings.Contains(readonlyWarning, "repository_list") {
		t.Error("readonly warning does not list repository_list as available")
	}
}

func TestResource_Listings(t *testing.T) {
	cases := []struct {
		name           string
		uri            string
		subcommand     string
		expectedOutput string
	}{
		{
			name:       "languages",
			uri:        "func://languages",
			subcommand: "languages",
			expectedOutput: `go
node
python
etc
`,
		},
		{
			name:       "templates",
			uri:        "func://templates",
			subcommand: "templates",
			expectedOutput: `LANGUAGE     TEMPLATE
go           cloudevents
go           http
node         cloudevents
node         http
python       cloudevents
python       http
etc          etc
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			executor := mock.NewExecutor()
			executor.ExecuteFn = func(ctx context.Context, subcommand string, args ...string) ([]byte, error) {
				if subcommand != tc.subcommand {
					t.Fatalf("expected subcommand %q, got %q", tc.subcommand, subcommand)
				}
				if len(args) != 0 {
					t.Fatalf("expected no args, got %v", args)
				}
				return []byte(tc.expectedOutput), nil
			}

			client, _, err := newTestPair(t, WithExecutor(executor))
			if err != nil {
				t.Fatal(err)
			}

			result, err := client.ReadResource(t.Context(), &mcp.ReadResourceParams{
				URI: tc.uri,
			})
			if err != nil {
				t.Fatal(err)
			}

			if len(result.Contents) != 1 {
				t.Fatalf("expected 1 content, got %d", len(result.Contents))
			}

			content := result.Contents[0]
			if content.URI != tc.uri {
				t.Fatalf("expected URI %q, got %q", tc.uri, content.URI)
			}
			if content.MIMEType != "text/plain" {
				t.Fatalf("expected MIME type 'text/plain', got %q", content.MIMEType)
			}
			if content.Text != tc.expectedOutput {
				t.Fatalf("expected output:\n%s\ngot:\n%s", tc.expectedOutput, content.Text)
			}

			if !executor.ExecuteInvoked {
				t.Fatal("executor was not invoked")
			}
		})
	}
}
