package github

import (
	"fmt"
	"io"
)

const (
	MainLayoutPlainText = `
GitHub Workflow Configuration
  Workflow filepath:  %s
  Workflow name:      %s
  Branch:             %s
  Builder:            %s
  Remote build:       %s
  Runner:             %s
  Test step:          %s
  Registry login:     %s
  Manual dispatch:    %s
  Workflow overwrite: %s
`
	RequireWithLoginPlainText = `
  Required Secrets & Variables:
    %s
    %s
    %s
    %s
`

	RequireWithoutLoginPlainText = `
  Required Secrets & Variables:
    %s
    %s
`

	PostExportWithLoginPlainText = `
GitHub Workflow created at: %s

Create the following Secrets & Variables on github.com:
  %s
  %s
  %s
  %s
`

	PostExportWithoutLoginPlainText = `
GitHub Workflow created at: %s

Create the following Secrets & Variables on github.com:
  %s
  %s
`
)

func PrintConfiguration(cfg WorkflowConfig, runtime string, w io.Writer) error {
	builder, err := determineBuilder(runtime, cfg.Builder, cfg.RemoteBuild)
	if err != nil {
		return err
	}

	if _, err := fmt.Fprintf(w, MainLayoutPlainText,
		cfg.outputPath(),
		cfg.WorkflowName,
		cfg.Branch,
		builder,
		enabledOrDisabled(cfg.RemoteBuild),
		determineRunner(cfg.SelfHostedRunner),
		enabledOrDisabled(cfg.TestStep),
		enabledOrDisabled(cfg.RegistryLogin),
		enabledOrDisabled(cfg.WorkflowDispatch),
		enabledOrDisabled(cfg.Force),
	); err != nil {
		return err
	}

	if cfg.RegistryLogin {
		if _, err := fmt.Fprintf(w, RequireWithLoginPlainText,
			secretsPrefix(cfg.KubeconfigSecret),
			secretsPrefix(cfg.RegistryPassSecret),
			varsPrefix(cfg.RegistryLoginUrlVar),
			varsPrefix(cfg.RegistryUserVar),
		); err != nil {
			return err
		}

		return nil
	}

	if _, err := fmt.Fprintf(w, RequireWithoutLoginPlainText,
		secretsPrefix(cfg.KubeconfigSecret),
		varsPrefix(cfg.RegistryUrlVar),
	); err != nil {
		return err
	}

	return nil
}

func PrintPostExportMessage(opts WorkflowConfig, w io.Writer) error {
	if opts.RegistryLogin {
		_, err := fmt.Fprintf(w, PostExportWithLoginPlainText,
			opts.outputPath(),
			secretsPrefix(opts.KubeconfigSecret),
			secretsPrefix(opts.RegistryPassSecret),
			varsPrefix(opts.RegistryLoginUrlVar),
			varsPrefix(opts.RegistryUserVar),
		)
		return err
	}

	_, err := fmt.Fprintf(w, PostExportWithoutLoginPlainText,
		opts.outputPath(),
		secretsPrefix(opts.KubeconfigSecret),
		varsPrefix(opts.RegistryUrlVar),
	)
	return err
}

func enabledOrDisabled(value bool) string {
	if value {
		return "enabled"
	}
	return "disabled"
}
