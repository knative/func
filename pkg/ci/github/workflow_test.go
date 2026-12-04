package github

import (
	"bytes"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/ory/viper"
	"gotest.tools/v3/assert"
)

func TestGitHubWorkflow_Export(t *testing.T) {
	// GIVEN
	viper.Set("platform", "github")
	t.Cleanup(func() { viper.Reset() })
	bufferWriter := NewBufferWriter()

	// WHEN
	opts := WorkflowConfig{}

	gw, workflowErr := newGitHubWorkflow(WorkflowConfig{}, "go", &bytes.Buffer{})
	assert.NilError(t, workflowErr, "unexpected error when creating GitHub Workflow")

	exportErr := gw.Export(opts.fnGitHubWorkflowFilepath("path/to/functions"), bufferWriter, true, &bytes.Buffer{})

	// THEN
	assert.NilError(t, exportErr, "unexpected error when exporting GitHub Workflow")
	assert.Assert(t, strings.Contains(bufferWriter.Buffer.String(), gw.Name))
}

func TestCreateFuncCLIInstallStep(t *testing.T) {
	tests := []struct {
		name     string
		cfg      WorkflowConfig
		expected []string
		absent   []string
	}{
		{
			name: "defaults: only version and name",
			cfg: WorkflowConfig{
				FuncCliVersion: "knative-v1.23.0",
			},
			expected: []string{"version: knative-v1.23.0", "name: func"},
			absent:   []string{"binarySource", "binarySubpath"},
		},
		{
			name: "binarySource without subpath",
			cfg: WorkflowConfig{
				FuncCliVersion: "knative-v1.23.0",
				BinarySource:   "https://example.com/func",
			},
			expected: []string{"binarySource: https://example.com/func"},
			absent:   []string{"binarySubpath", "version:"},
		},
		{
			name: "binarySource with binarySubpath for tar.gz download",
			cfg: WorkflowConfig{
				FuncCliVersion: "knative-v1.23.0",
				BinarySource:   "https://example.com/func.tar.gz",
				BinarySubpath:  "bin/func",
			},
			expected: []string{
				"binarySource: https://example.com/func.tar.gz",
				"binarySubpath: bin/func",
			},
			absent: []string{"version:"},
		},
		{
			name: "binarySubpath is not emitted without binarySource",
			cfg: WorkflowConfig{
				FuncCliVersion: "knative-v1.23.0",
				BinarySubpath:  "bin/func",
			},
			expected: []string{"version: knative-v1.23.0"},
			absent:   []string{"binarySubpath"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			steps := createFuncCLIInstallStep(tt.cfg, nil)
			raw, err := stepToYaml(steps[0])
			assert.NilError(t, err)

			for _, e := range tt.expected {
				assert.Assert(t, strings.Contains(string(raw), e), "expected %q in:\n%s", e, raw)
			}
			for _, a := range tt.absent {
				assert.Assert(t, !strings.Contains(string(raw), a), "expected %q to be absent in:\n%s", a, raw)
			}
		})
	}
}

func stepToYaml(s step) ([]byte, error) {
	var buf bytes.Buffer
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)
	if err := encoder.Encode(s); err != nil {
		return nil, err
	}
	encoder.Close()
	return buf.Bytes(), nil
}
