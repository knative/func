package cmd

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/k8s"
	"knative.dev/func/pkg/keda"
	"knative.dev/func/pkg/knative"
)

func CompleteFunctionList(cmd *cobra.Command, args []string, toComplete string) (strings []string, directive cobra.ShellCompDirective) {
	kc := k8s.NewClient(k8s.GetClientConfig())
	listers := []fn.Lister{
		knative.NewLister(kc, false),
		k8s.NewLister(kc, false),
	}

	items := []fn.ListItem{}
	for _, lister := range listers {
		list, err := lister.List(cmd.Context(), "")
		if err != nil {
			directive = cobra.ShellCompDirectiveError
			return
		}
		items = append(items, list...)
	}

	for _, item := range items {
		strings = append(strings, item.Name)
	}
	directive = cobra.ShellCompDirectiveDefault
	return
}

func CompleteRuntimeList(cmd *cobra.Command, args []string, toComplete string, client *fn.Client) (matches []string, directive cobra.ShellCompDirective) {
	runtimes, err := client.Runtimes()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error listing runtimes for flag completion: %v", err)
		return
	}
	for _, runtime := range runtimes {
		if strings.HasPrefix(runtime, toComplete) {
			matches = append(matches, runtime)
		}
	}
	return
}

func CompleteTemplateList(cmd *cobra.Command, args []string, toComplete string, client *fn.Client) (matches []string, directive cobra.ShellCompDirective) {
	directive = cobra.ShellCompDirectiveError

	lang, err := cmd.Flags().GetString("language")
	if err != nil {
		fmt.Fprintf(os.Stderr, "cannot list templates: %v", err)
		return
	}
	if lang == "" {
		fmt.Fprintln(os.Stderr, "cannot list templates: language not specified")
		return
	}

	templates, err := client.Templates().List(lang)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cannot list templates: %v", err)
		return
	}

	directive = cobra.ShellCompDirectiveDefault
	for _, t := range templates {
		if strings.HasPrefix(t, toComplete) {
			matches = append(matches, t)
		}
	}

	return
}

func CompleteOutputFormatList(cmd *cobra.Command, args []string, toComplete string) (strings []string, directive cobra.ShellCompDirective) {
	directive = cobra.ShellCompDirectiveDefault
	strings = []string{"plain", "yaml", "json"}
	return
}

func CompleteRegistryList(cmd *cobra.Command, args []string, toComplete string) (registries []string, directive cobra.ShellCompDirective) {
	directive = cobra.ShellCompDirectiveError
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	file, err := os.Open(filepath.Join(home, ".docker", "config.json"))
	if err != nil {
		return
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	var data map[string]interface{}
	err = decoder.Decode(&data)
	if err != nil {
		return
	}
	auth, ok := data["auths"].(map[string]interface{})
	if !ok {
		return
	}
	registries = make([]string, 0, len(auth))
	seen := make(map[string]struct{}, len(auth))
	for reg := range auth {
		reg = normalizeRegistryKey(reg)
		if reg == "" {
			continue
		}
		if _, dup := seen[reg]; dup {
			continue
		}
		seen[reg] = struct{}{}
		if strings.HasPrefix(reg, toComplete) {
			registries = append(registries, reg)
		}
	}
	sort.Strings(registries)
	directive = cobra.ShellCompDirectiveNoFileComp
	return
}

// normalizeRegistryKey converts Docker config.json auth keys (such as
// "https://index.docker.io/v1/" written by `docker login`) into bare registry
// references accepted by func's --registry flag.
func normalizeRegistryKey(reg string) string {
	reg = strings.TrimSpace(reg)
	if strings.Contains(reg, "://") {
		if u, err := url.Parse(reg); err == nil && u.Host != "" {
			if u.Host == "index.docker.io" || u.Host == "registry-1.docker.io" {
				return "docker.io"
			}
			p := strings.TrimRight(u.Path, "/")
			if p == "" || p == "/v1" || p == "/v2" {
				return u.Host
			}
			return u.Host + p
		}
	}
	reg = strings.TrimRight(reg, "/")
	if reg == "index.docker.io" || reg == "index.docker.io/v1" || reg == "registry-1.docker.io" {
		return "docker.io"
	}
	return reg
}

func CompleteBuilderImageList(cmd *cobra.Command, args []string, complete string) (builderImages []string, directive cobra.ShellCompDirective) {
	directive = cobra.ShellCompDirectiveError

	var (
		err  error
		path string
		f    fn.Function
	)

	path, err = cmd.Flags().GetString("path")
	if err != nil {
		return
	}

	f, err = fn.NewFunction(path)
	if err != nil {
		return
	}

	builderImages = make([]string, 0, len(f.Build.BuilderImages))
	for name := range f.Build.BuilderImages {
		if len(complete) == 0 {
			builderImages = append(builderImages, name)
			continue
		}
		if strings.HasPrefix(name, complete) {
			builderImages = append(builderImages, name)
		}
	}

	directive = cobra.ShellCompDirectiveNoFileComp
	return
}

func CompleteBuilderList(cmd *cobra.Command, args []string, complete string) (matches []string, d cobra.ShellCompDirective) {
	d = cobra.ShellCompDirectiveNoFileComp
	matches = []string{}

	if len(complete) == 0 {
		matches = KnownBuilders()
		return
	}

	for _, b := range KnownBuilders() {
		if strings.HasPrefix(b, complete) {
			matches = append(matches, b)
		}
	}

	return
}

func CompleteDeployerList(cmd *cobra.Command, args []string, complete string) (matches []string, d cobra.ShellCompDirective) {
	deployers := []string{
		knative.KnativeDeployerName,
		k8s.KubernetesDeployerName,
		keda.KedaDeployerName,
	}

	d = cobra.ShellCompDirectiveNoFileComp
	matches = []string{}

	if len(complete) == 0 {
		matches = deployers
		return
	}

	for _, b := range deployers {
		if strings.HasPrefix(b, complete) {
			matches = append(matches, b)
		}
	}

	return
}

func CompleteExposeList(cmd *cobra.Command, args []string, complete string) (matches []string, d cobra.ShellCompDirective) {
	values := fn.ExposeModes

	d = cobra.ShellCompDirectiveNoFileComp
	matches = []string{}

	if len(complete) == 0 {
		matches = values
		return
	}

	for _, v := range values {
		if strings.HasPrefix(v, complete) {
			matches = append(matches, v)
		}
	}

	return
}
