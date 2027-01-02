package mcp

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Helpers

func resultToString(result *mcp.CallToolResult) string {
	if len(result.Content) > 0 {
		if tc, ok := result.Content[0].(*mcp.TextContent); ok {
			return tc.Text
		}
	}
	return fmt.Sprintf("%v", result.Content)
}

// appendStringFlag adds a string flag to args only if the value is non-nil and non-empty.
// This ensures we only pass flags that were explicitly provided by the user.
func appendStringFlag(args []string, flag string, value *string) []string {
	if value != nil && *value != "" {
		return append(args, flag, *value)
	}
	return args
}

// appendBoolFlag adds a boolean flag to args only if the value is non-nil.
// When true, appends the flag (e.g. --push). When false, appends
// flag=false (e.g. --push=false) to allow explicit disabling.
func appendBoolFlag(args []string, flag string, value *bool) []string {
	if value != nil {
		if *value {
			return append(args, flag)
		}
		return append(args, flag+"=false")
	}
	return args
}

// appendPositional appends values as positional arguments, after a "--"
// separator. The CLI stops parsing flags at "--", so a value that starts with
// "-" (e.g. a name of "--all") is never read as a flag. Call it last: anything
// appended after it is also treated as a positional argument.
func appendPositional(args []string, values ...string) []string {
	args = append(args, "--")
	return append(args, values...)
}

// ptr returns a pointer to the given value.
// Useful for setting optional annotation fields.
func ptr[T any](v T) *T {
	return &v
}

// validatePath rejects relative paths. Since cmd.Dir is not set in the executor,
// relative paths resolve against the MCP server's CWD, not the user's project root.
func validatePath(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("path must be absolute (the MCP server's working directory is not the user's project root), got %q", path)
	}
	return nil
}

// executeWithProgress runs a subcommand for a tool call. When the client
// asked for progress (a progress token on the call), each line of output is
// sent as a progress notification while the command runs. That lets clients
// which time out silent requests keep waiting on a long build or deploy.
func (s *Server) executeWithProgress(ctx context.Context, r *mcp.CallToolRequest, subcommand string, args ...string) ([]byte, error) {
	token := r.Params.GetProgressToken()
	if token == nil || r.Session == nil {
		return s.executor.Execute(ctx, subcommand, args...)
	}
	var n float64
	return s.executor.ExecuteStream(ctx, func(line string) {
		n++
		// A failed notification must not stop the command; the result
		// still carries the whole output.
		_ = r.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
			ProgressToken: token,
			Progress:      n,
			Message:       line,
		})
	}, subcommand, args...)
}
