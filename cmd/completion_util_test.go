package cmd

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/spf13/cobra"
	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/k8s"
	"knative.dev/func/pkg/keda"
	"knative.dev/func/pkg/knative"
	"knative.dev/pkg/ptr"
)

func setTestHome(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
}

func writeDockerConfig(t *testing.T, homeDir, content string) {
	t.Helper()
	dockerDir := filepath.Join(homeDir, ".docker")
	if err := os.MkdirAll(dockerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dockerDir, "config.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCompleteRegistryList(t *testing.T) {
	validConfig := `{
		"auths": {
			"ghcr.io": {},
			"quay.io": {},
			"https://index.docker.io/v1/": {}
		}
	}`
	mixedConfig := `{
		"auths": {
			"https://index.docker.io/v1/": {},
			"docker.io": {},
			"index.docker.io": {},
			"https://registry.example.com:5000/v2/": {},
			"https://quay.io/myorg/": {}
		}
	}`

	tests := []struct {
		name          string
		configContent *string
		toComplete    string
		want          []string
		wantDirective cobra.ShellCompDirective
	}{
		{
			name:          "all registries normalized without empty entries",
			configContent: &validConfig,
			toComplete:    "",
			want:          []string{"docker.io", "ghcr.io", "quay.io"},
			wantDirective: cobra.ShellCompDirectiveNoFileComp,
		},
		{
			name:          "docker prefix matches normalized docker hub key",
			configContent: &validConfig,
			toComplete:    "docker",
			want:          []string{"docker.io"},
			wantDirective: cobra.ShellCompDirectiveNoFileComp,
		},
		{
			name:          "prefix match",
			configContent: &validConfig,
			toComplete:    "ghcr",
			want:          []string{"ghcr.io"},
			wantDirective: cobra.ShellCompDirectiveNoFileComp,
		},
		{
			name:          "no prefix match",
			configContent: &validConfig,
			toComplete:    "nonexistent",
			want:          []string{},
			wantDirective: cobra.ShellCompDirectiveNoFileComp,
		},
		{
			name:          "deduplicates docker hub aliases and strips url schemes",
			configContent: &mixedConfig,
			toComplete:    "",
			want:          []string{"docker.io", "quay.io/myorg", "registry.example.com:5000"},
			wantDirective: cobra.ShellCompDirectiveNoFileComp,
		},
		{
			name:          "missing docker config",
			configContent: nil,
			toComplete:    "",
			want:          nil,
			wantDirective: cobra.ShellCompDirectiveError,
		},
		{
			name:          "invalid json",
			configContent: ptr.String("{not valid json"),
			toComplete:    "",
			want:          nil,
			wantDirective: cobra.ShellCompDirectiveError,
		},
		{
			name:          "missing auths key",
			configContent: ptr.String(`{"credsStore": "desktop"}`),
			toComplete:    "",
			want:          nil,
			wantDirective: cobra.ShellCompDirectiveError,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			setTestHome(t, home)
			if tc.configContent != nil {
				writeDockerConfig(t, home, *tc.configContent)
			}

			got, directive := CompleteRegistryList(&cobra.Command{}, nil, tc.toComplete)
			if directive != tc.wantDirective {
				t.Fatalf("directive = %v, want %v", directive, tc.wantDirective)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("registries = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestRegistryFlagCompletionRegistered(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	writeDockerConfig(t, home, `{"auths":{"https://index.docker.io/v1/":{},"ghcr.io":{}}}`)

	cmds := []*cobra.Command{
		NewBuildCmd(NewTestClient()),
		NewDeployCmd(NewTestClient()),
		NewRunCmd(NewTestClient()),
	}

	for _, cmd := range cmds {
		t.Run(cmd.Name(), func(t *testing.T) {
			completionFn, ok := cmd.GetFlagCompletionFunc("registry")
			if !ok {
				t.Fatalf("expected --registry completion function to be registered on %q", cmd.Name())
			}
			got, directive := completionFn(cmd, nil, "")
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Fatalf("directive = %v, want %v", directive, cobra.ShellCompDirectiveNoFileComp)
			}
			want := []string{"docker.io", "ghcr.io"}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("registries = %#v, want %#v", got, want)
			}
		})
	}
}

func TestCompleteOutputFormatList(t *testing.T) {
	got, directive := CompleteOutputFormatList(&cobra.Command{}, nil, "")
	if directive != cobra.ShellCompDirectiveDefault {
		t.Fatalf("directive = %v, want %v", directive, cobra.ShellCompDirectiveDefault)
	}
	want := []string{"plain", "yaml", "json"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("formats = %#v, want %#v", got, want)
	}
}

func TestCompleteBuilderList(t *testing.T) {
	tests := []struct {
		name       string
		toComplete string
		want       []string
	}{
		{
			name:       "all builders",
			toComplete: "",
			want:       KnownBuilders(),
		},
		{
			name:       "prefix match",
			toComplete: "p",
			want:       []string{"pack"},
		},
		{
			name:       "no match",
			toComplete: "zzz",
			want:       []string{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, directive := CompleteBuilderList(&cobra.Command{}, nil, tc.toComplete)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Fatalf("directive = %v, want %v", directive, cobra.ShellCompDirectiveNoFileComp)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("builders = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestCompleteDeployerList(t *testing.T) {
	tests := []struct {
		name       string
		toComplete string
		want       []string
	}{
		{
			name:       "all deployers",
			toComplete: "",
			want: []string{
				knative.KnativeDeployerName,
				k8s.KubernetesDeployerName,
				keda.KedaDeployerName,
			},
		},
		{
			name:       "prefix match",
			toComplete: "k",
			want: []string{
				knative.KnativeDeployerName,
				keda.KedaDeployerName,
			},
		},
		{
			name:       "no match",
			toComplete: "zzz",
			want:       []string{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, directive := CompleteDeployerList(&cobra.Command{}, nil, tc.toComplete)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Fatalf("directive = %v, want %v", directive, cobra.ShellCompDirectiveNoFileComp)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("deployers = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestCompleteExposeList(t *testing.T) {
	got, directive := CompleteExposeList(&cobra.Command{}, nil, "")
	if directive != cobra.ShellCompDirectiveNoFileComp {
		t.Fatalf("directive = %v, want %v", directive, cobra.ShellCompDirectiveNoFileComp)
	}
	if !reflect.DeepEqual(got, fn.ExposeModes) {
		t.Fatalf("expose modes = %#v, want %#v", got, fn.ExposeModes)
	}

	if len(fn.ExposeModes) > 0 {
		prefix := fn.ExposeModes[0][:2]
		filtered, directive := CompleteExposeList(&cobra.Command{}, nil, prefix)
		if directive != cobra.ShellCompDirectiveNoFileComp {
			t.Fatalf("directive = %v, want %v", directive, cobra.ShellCompDirectiveNoFileComp)
		}
		if !slices.Contains(filtered, fn.ExposeModes[0]) {
			t.Fatalf("expected %q in filtered results %#v", fn.ExposeModes[0], filtered)
		}
	}

	none, directive := CompleteExposeList(&cobra.Command{}, nil, "zzz")
	if directive != cobra.ShellCompDirectiveNoFileComp {
		t.Fatalf("directive = %v, want %v", directive, cobra.ShellCompDirectiveNoFileComp)
	}
	if len(none) != 0 {
		t.Fatalf("expected empty slice, got %#v", none)
	}
}

func TestCompleteRuntimeList(t *testing.T) {
	client := fn.New()

	got, directive := CompleteRuntimeList(&cobra.Command{}, nil, "py", client)
	if directive != cobra.ShellCompDirectiveDefault {
		t.Fatalf("directive = %v, want %v", directive, cobra.ShellCompDirectiveDefault)
	}
	want := []string{"python"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("runtimes = %#v, want %#v", got, want)
	}

	all, _ := CompleteRuntimeList(&cobra.Command{}, nil, "", client)
	if !slices.Contains(all, "go") || !slices.Contains(all, "python") {
		t.Fatalf("expected builtin runtimes to include go and python, got %#v", all)
	}
}

func TestCompleteTemplateList(t *testing.T) {
	client := fn.New()

	t.Run("missing language flag", func(t *testing.T) {
		_, directive := CompleteTemplateList(&cobra.Command{}, nil, "", client)
		if directive != cobra.ShellCompDirectiveError {
			t.Fatalf("directive = %v, want %v", directive, cobra.ShellCompDirectiveError)
		}
	})

	t.Run("empty language flag", func(t *testing.T) {
		cmd := &cobra.Command{}
		cmd.Flags().String("language", "", "")
		_, directive := CompleteTemplateList(cmd, nil, "", client)
		if directive != cobra.ShellCompDirectiveError {
			t.Fatalf("directive = %v, want %v", directive, cobra.ShellCompDirectiveError)
		}
	})

	t.Run("unknown language returns empty list", func(t *testing.T) {
		cmd := &cobra.Command{}
		cmd.Flags().String("language", "unknown-lang", "")
		got, directive := CompleteTemplateList(cmd, nil, "", client)
		if directive != cobra.ShellCompDirectiveDefault {
			t.Fatalf("directive = %v, want %v", directive, cobra.ShellCompDirectiveDefault)
		}
		if len(got) != 0 {
			t.Fatalf("templates = %#v, want empty", got)
		}
	})

	t.Run("valid language and prefix", func(t *testing.T) {
		cmd := &cobra.Command{}
		cmd.Flags().String("language", "go", "")

		got, directive := CompleteTemplateList(cmd, nil, "h", client)
		if directive != cobra.ShellCompDirectiveDefault {
			t.Fatalf("directive = %v, want %v", directive, cobra.ShellCompDirectiveDefault)
		}
		want := []string{"http"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("templates = %#v, want %#v", got, want)
		}
	})
}

func TestCompleteBuilderImageList(t *testing.T) {
	t.Run("missing path flag", func(t *testing.T) {
		_, directive := CompleteBuilderImageList(&cobra.Command{}, nil, "")
		if directive != cobra.ShellCompDirectiveError {
			t.Fatalf("directive = %v, want %v", directive, cobra.ShellCompDirectiveError)
		}
	})

	t.Run("returns matching builder images", func(t *testing.T) {
		dir := t.TempDir()
		f := fn.Function{
			Root:    dir,
			Name:    "testfunc",
			Runtime: "go",
			Build: fn.BuildSpec{
				BuilderImages: map[string]string{
					"pack": "gcr.io/paketo-buildpacks/builder:base",
					"s2i":  "registry.access.redhat.com/ubi8/go-toolset",
				},
			},
		}
		if err := f.Write(); err != nil {
			t.Fatal(err)
		}

		cmd := &cobra.Command{}
		cmd.Flags().String("path", dir, "")

		all, directive := CompleteBuilderImageList(cmd, nil, "")
		if directive != cobra.ShellCompDirectiveNoFileComp {
			t.Fatalf("directive = %v, want %v", directive, cobra.ShellCompDirectiveNoFileComp)
		}
		slices.Sort(all)
		wantAll := []string{"pack", "s2i"}
		if !reflect.DeepEqual(all, wantAll) {
			t.Fatalf("builder images = %#v, want %#v", all, wantAll)
		}

		filtered, directive := CompleteBuilderImageList(cmd, nil, "p")
		if directive != cobra.ShellCompDirectiveNoFileComp {
			t.Fatalf("directive = %v, want %v", directive, cobra.ShellCompDirectiveNoFileComp)
		}
		wantFiltered := []string{"pack"}
		if !reflect.DeepEqual(filtered, wantFiltered) {
			t.Fatalf("filtered builder images = %#v, want %#v", filtered, wantFiltered)
		}
	})
}
