package plugin

import (
	"context"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"knative.dev/client/pkg/plugin"

	"knative.dev/func/cmd"
)

func init() {
	plugin.InternalPlugins = append(plugin.InternalPlugins, &funcPlugin{})
}

type funcPlugin struct{}

func (f *funcPlugin) Name() string {
	return "kn-func"
}

func (f *funcPlugin) Execute(args []string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		<-sigs
		cancel()
	}()

	info, _ := debug.ReadBuildInfo()
	rootCmd := cmd.NewRootCmd(cmd.RootCommandConfig{Name: "kn func", Version: funcVersion(info)})

	oldArgs := os.Args
	defer (func() {
		os.Args = oldArgs
	})()
	os.Args = append([]string{"kn-func"}, args...)
	return rootCmd.ExecuteContext(ctx)
}

// funcVersion returns the version of func that kn was built with: that of the
// knative.dev/func module among the build's dependencies. Modules whose path
// merely starts the same, such as knative.dev/func-adapter-kafka, which func
// depends on itself, are not func.
func funcVersion(info *debug.BuildInfo) cmd.Version {
	version := cmd.Version{}
	if info == nil {
		return version
	}
	for _, dep := range info.Deps {
		if dep.Path == "knative.dev/func" {
			version.Vers = dep.Version
			version.Hash = dep.Sum
		}
	}
	return version
}

// Description for function subcommand visible in 'kn --help'
func (f *funcPlugin) Description() (string, error) {
	return "Function plugin", nil
}

func (f *funcPlugin) CommandParts() []string {
	return []string{"func"}
}

// Path is empty because its an internal plugin
func (f *funcPlugin) Path() string {
	return ""
}
