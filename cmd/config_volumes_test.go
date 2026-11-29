package cmd

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
	fn "knative.dev/func/pkg/functions"
)

func TestRunAddVolume_PathValidation(t *testing.T) {
	tests := []struct {
		name        string
		mountPath   string
		expectedErr string
	}{
		{
			name:        "empty mount path",
			mountPath:   "",
			expectedErr: "--mount-path is required",
		},
		{
			name:        "relative mount path",
			mountPath:   "etc/config",
			expectedErr: "mount path must be an absolute path (start with /)",
		},
		{
			name:        "root mount path",
			mountPath:   "/",
			expectedErr: "mount path cannot be root '/'",
		},
		{
			name:        "clean root mount path",
			mountPath:   "///",
			expectedErr: "mount path cannot be root '/'",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			cmd.Flags().String("type", "configmap", "")
			cmd.Flags().String("source", "my-cm", "")
			cmd.Flags().String("mount-path", tt.mountPath, "")
			cmd.Flags().Bool("read-only", false, "")
			cmd.Flags().String("size", "", "")
			cmd.Flags().String("medium", "", "")

			tempDir := t.TempDir()
			f := fn.Function{
				Root:    tempDir,
				Name:    "test-fn",
				Runtime: "go",
			}

			err := runAddVolume(cmd, f)
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tt.expectedErr) {
				t.Errorf("expected error %q, got %q", tt.expectedErr, err.Error())
			}
		})
	}
}

func TestRunRemoveVolume_PathValidation(t *testing.T) {
	tests := []struct {
		name        string
		mountPath   string
		expectedErr string
	}{
		{
			name:        "relative mount path",
			mountPath:   "etc/config",
			expectedErr: "mount path must be an absolute path (start with /)",
		},
		{
			name:        "root mount path",
			mountPath:   "/",
			expectedErr: "mount path cannot be root '/'",
		},
		{
			name:        "clean root mount path",
			mountPath:   "///",
			expectedErr: "mount path cannot be root '/'",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			f := fn.Function{
				Root: t.TempDir(),
				Name: "test-fn",
			}

			err := runRemoveVolume(cmd, f, tt.mountPath)
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tt.expectedErr) {
				t.Errorf("expected error %q, got %q", tt.expectedErr, err.Error())
			}
		})
	}
}

func TestRunAddAndRemoveVolume_Success(t *testing.T) {
	tempDir := t.TempDir()
	f := fn.Function{
		Root:    tempDir,
		Name:    "test-fn",
		Runtime: "go",
	}
	err := f.Write()
	if err != nil {
		t.Fatalf("failed to initialize test function: %v", err)
	}

	cmd := &cobra.Command{}
	cmd.Flags().String("type", "configmap", "")
	cmd.Flags().String("source", "my-cm", "")
	cmd.Flags().String("mount-path", "/etc/config", "")
	cmd.Flags().Bool("read-only", false, "")
	cmd.Flags().String("size", "", "")
	cmd.Flags().String("medium", "", "")

	err = runAddVolume(cmd, f)
	if err != nil {
		t.Fatalf("unexpected error adding valid volume: %v", err)
	}

	loaded, err := fn.NewFunction(tempDir)
	if err != nil {
		t.Fatalf("failed to reload function: %v", err)
	}
	if len(loaded.Run.Volumes) != 1 {
		t.Fatalf("expected 1 volume, got %d", len(loaded.Run.Volumes))
	}
	if loaded.Run.Volumes[0].Path == nil || *loaded.Run.Volumes[0].Path != "/etc/config" {
		t.Errorf("expected path /etc/config, got %v", loaded.Run.Volumes[0].Path)
	}

	err = runRemoveVolume(cmd, loaded, "/etc/config")
	if err != nil {
		t.Fatalf("unexpected error removing volume: %v", err)
	}

	loadedAfterRemove, err := fn.NewFunction(tempDir)
	if err != nil {
		t.Fatalf("failed to reload function: %v", err)
	}
	if len(loadedAfterRemove.Run.Volumes) != 0 {
		t.Errorf("expected 0 volumes after removal, got %d", len(loadedAfterRemove.Run.Volumes))
	}
}
