package cmd

import (
	"testing"

	. "knative.dev/func/pkg/testing"
)

// TestCreate_ExtraArgs ensures arguments beyond the path are not ignored.
func TestCreate_ExtraArgs(t *testing.T) {
	_ = FromTempDirectory(t)
	cmd := NewCreateCmd(NewClient)
	cmd.SetArgs([]string{"--language=go", "a", "b"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected an error for a second positional argument")
	}
}
