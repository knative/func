package cmd

import (
	"context"
	"testing"

	"github.com/ory/viper"

	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/mock"
	"knative.dev/func/pkg/pipelines"
	. "knative.dev/func/pkg/testing"
)

// pacMetadataRecorder is a pipelines provider which records the metadata
// passed to ConfigurePAC.
type pacMetadataRecorder struct {
	*mock.PipelinesProvider
	metadata pipelines.PacMetadata
}

func (p *pacMetadataRecorder) ConfigurePAC(ctx context.Context, f fn.Function, metadata any) error {
	p.metadata, _ = metadata.(pipelines.PacMetadata)
	return p.PipelinesProvider.ConfigurePAC(ctx, f, metadata)
}

// TestConfigGitSet_WebhookSecretAndVerbose ensures that the webhook secret and
// verbose settings provided via either flags or environment variables reach
// the pipelines provider and the client.
func TestConfigGitSet_WebhookSecretAndVerbose(t *testing.T) {
	tests := []struct {
		name string
		env  bool // provide values via environment variables rather than flags
	}{
		{name: "flag"},
		{name: "env", env: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// viper.HasChanged, which decides whether to prompt, compares with
			// values read by any previous run within the same process.
			viper.Reset()
			t.Cleanup(viper.Reset)

			root := FromTempDirectory(t)
			_, err := fn.New().Init(fn.Function{Root: root, Name: "myfunc", Runtime: "go", Registry: TestRegistry})
			if err != nil {
				t.Fatal(err)
			}

			provider := &pacMetadataRecorder{PipelinesProvider: mock.NewPipelinesProvider()}

			var verbose bool
			newClient := func(cfg ClientConfig, _ ...fn.Option) (*fn.Client, func()) {
				verbose = cfg.Verbose
				return fn.New(fn.WithPipelinesProvider(provider)), func() {}
			}

			// Git settings and the resources to configure are explicit, so as
			// not to prompt.
			args := []string{
				"--git-url", "https://example.com/repo.git",
				"--git-branch", "main",
				"--git-dir", "sub",
				"--config-cluster",
			}
			if test.env {
				t.Setenv("FUNC_GH_WEBHOOK_SECRET", "my-secret")
				t.Setenv("FUNC_VERBOSE", "true")
			} else {
				args = append(args, "--gh-webhook-secret", "my-secret", "--verbose")
			}

			cmd := NewConfigGitSetCmd(newClient)
			cmd.SetArgs(args)
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}

			if !provider.ConfigurePACInvoked {
				t.Fatal("pipelines provider's ConfigurePAC not invoked")
			}
			if provider.metadata.WebhookSecret != "my-secret" {
				t.Errorf("expected webhook secret 'my-secret', got '%v'", provider.metadata.WebhookSecret)
			}
			if !verbose {
				t.Error("verbose was not passed to the client")
			}
		})
	}
}
