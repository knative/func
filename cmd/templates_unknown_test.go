package cmd

import (
	"errors"
	"testing"

	fn "knative.dev/func/pkg/functions"
	. "knative.dev/func/pkg/testing"
)

// TestTemplates_UnknownLanguage ensures an unknown language runtime is an
// error rather than an empty list.
func TestTemplates_UnknownLanguage(t *testing.T) {
	_ = FromTempDirectory(t)
	cmd := NewTemplatesCmd(NewClient)
	cmd.SetArgs([]string{"nope"})
	if err := cmd.Execute(); !errors.Is(err, fn.ErrRuntimeNotFound) {
		t.Fatalf("expected ErrRuntimeNotFound, got %v", err)
	}
}
