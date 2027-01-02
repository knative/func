//go:build linux

package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Netflix/go-expect"
	"github.com/creack/pty"
	"github.com/hinshun/vt10x"
	"github.com/spf13/cobra"

	"knative.dev/func/pkg/config"
	fn "knative.dev/func/pkg/functions"
	. "knative.dev/func/pkg/testing"
)

// TestRepository_ConfirmName ensures that 'remove' and 'rename' with --confirm
// preselect the repository named in the arguments, so that accepting every
// default acts on that repository and not on the first one in the list.
func TestRepository_ConfirmName(t *testing.T) {
	tests := []struct {
		name    string
		newCmd  func(ClientFactory) *cobra.Command
		args    []string
		prompts []string // each is answered with enter
		want    []string // repositories installed afterwards
		err     error
	}{
		{
			name:    "remove",
			newCmd:  NewRepositoryRemoveCmd,
			args:    []string{"beta", "--confirm"},
			prompts: []string{"Repository to remove:", "Are you sure?"},
			want:    []string{"alpha", "gamma"},
		},
		{
			name:    "remove without a name starts at the first",
			newCmd:  NewRepositoryRemoveCmd,
			args:    []string{"--confirm"},
			prompts: []string{"Repository to remove:", "Are you sure?"},
			want:    []string{"beta", "gamma"},
		},
		{
			name:   "remove a repository which is not installed",
			newCmd: NewRepositoryRemoveCmd,
			args:   []string{"betta", "--confirm"},
			want:   []string{"alpha", "beta", "gamma"},
			err:    fn.ErrRepositoryNotFound,
		},
		{
			name:    "rename",
			newCmd:  NewRepositoryRenameCmd,
			args:    []string{"beta", "delta", "--confirm"},
			prompts: []string{"Repository to rename:", "New name:"},
			want:    []string{"alpha", "delta", "gamma"},
		},
		{
			name:   "rename a repository which is not installed",
			newCmd: NewRepositoryRenameCmd,
			args:   []string{"betta", "delta", "--confirm"},
			want:   []string{"alpha", "beta", "gamma"},
			err:    fn.ErrRepositoryNotFound,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_ = FromTempDirectory(t)
			for _, name := range []string{"alpha", "beta", "gamma"} {
				if err := os.MkdirAll(filepath.Join(config.RepositoriesPath(), name, "go", "http"), 0755); err != nil {
					t.Fatal(err)
				}
			}

			cmd := tt.newCmd(NewClient)
			cmd.SetArgs(tt.args)
			if err := executeAcceptingDefaults(t, cmd, tt.prompts); !errors.Is(err, tt.err) {
				t.Fatalf("expected error %v, got %v", tt.err, err)
			}

			des, err := os.ReadDir(config.RepositoriesPath())
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, de := range des {
				got = append(got, de.Name())
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("expected repositories %v, got %v", tt.want, got)
			}
		})
	}
}

// executeAcceptingDefaults runs cmd in a terminal, answering each of the
// prompts, in order, with enter. A command still waiting for input after that
// is interrupted, and so returns an error.
func executeAcceptingDefaults(t *testing.T, cmd *cobra.Command, prompts []string) error {
	t.Helper()
	ptm, pts, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	c, err := expect.NewConsole(
		expect.WithStdin(ptm),
		expect.WithStdout(vt10x.New(vt10x.WithWriter(pts))),
		expect.WithCloser(ptm, pts),
		expect.WithDefaultTimeout(3*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	go func() {
		for _, p := range prompts {
			if _, err := c.ExpectString(p); err != nil {
				t.Errorf("waiting for prompt %q: %v", p, err)
				break
			}
			_, _ = c.Send(enter)
		}
		_, _ = c.ExpectEOF() // drain the output
	}()

	interrupt := time.AfterFunc(5*time.Second, func() { _, _ = c.Send("\x03") })
	defer interrupt.Stop()

	defer withMockedStdio(t, c)()
	return cmd.Execute()
}
