package cmd

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// preRun parses args and runs the PreRunE of a cluster command, which reads
// the environment.
func preRun(t *testing.T, cmd *cobra.Command, args ...string) error {
	t.Helper()
	if err := cmd.ParseFlags(args); err != nil {
		t.Fatal(err)
	}
	return cmd.PreRunE(cmd, nil)
}

// TestClusterCreate_Kafka ensures --kafka is off by default and turns on
// the Kafka install when set.
func TestClusterCreate_Kafka(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{"default", nil, false},
		{"--kafka", []string{"--kafka"}, true},
		{"--kafka=false", []string{"--kafka=false"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := NewClusterCreateCmd()
			if err := preRun(t, cmd, tc.args...); err != nil {
				t.Fatal(err)
			}
			if got := newClusterCreateConfig(cmd.Flags()).Kafka; got != tc.want {
				t.Errorf("Kafka = %v, want %v", got, tc.want)
			}
		})
	}
}

// nonDefault returns a valid value for the flag which is not its default.
func nonDefault(t *testing.T, flag *pflag.Flag) string {
	t.Helper()
	switch flag.Value.Type() {
	case "bool":
		if flag.DefValue == "true" {
			return "false"
		}
		return "true"
	case "int":
		return "7"
	case "string":
		return "from-env"
	}
	t.Fatalf("flag %s: no test value for type %s", flag.Name, flag.Value.Type())
	return ""
}

// TestClusterCreate_Env ensures every flag is set by the environment
// variable its help names.
func TestClusterCreate_Env(t *testing.T) {
	for name, env := range clusterCreateEnvs {
		t.Run(env, func(t *testing.T) {
			cmd := NewClusterCreateCmd()
			flag := cmd.Flags().Lookup(name)
			want := nonDefault(t, flag)
			t.Setenv(env, want)

			if err := preRun(t, cmd); err != nil {
				t.Fatal(err)
			}
			if got := flag.Value.String(); got != want {
				t.Errorf("%s=%s: --%s = %q, want %q", env, want, name, got, want)
			}
		})
	}
}

// TestClusterCreate_EnvConfig ensures values from the environment reach the
// cluster config.
func TestClusterCreate_EnvConfig(t *testing.T) {
	t.Setenv("FUNC_CLUSTER_NAME", "envname")
	t.Setenv("FUNC_CLUSTER_RETRIES", "5")
	t.Setenv("FUNC_CLUSTER_SERVING", "false")
	t.Setenv("FUNC_CLUSTER_KEDA", "true")
	t.Setenv("FUNC_INT_PAC_HOST", "pac.example.com")

	cmd := NewClusterCreateCmd()
	if err := preRun(t, cmd); err != nil {
		t.Fatal(err)
	}
	cfg := newClusterCreateConfig(cmd.Flags())
	if cfg.Name != "envname" || cfg.Retries != 5 || cfg.Serving || !cfg.Keda || cfg.PacHost != "pac.example.com" {
		t.Errorf("unexpected config from the environment: %+v", cfg)
	}
	if !cfg.Eventing || cfg.Domain != "localtest.me" {
		t.Errorf("flags not in the environment should keep their defaults: %+v", cfg)
	}
}

// TestClusterCreate_NoGenericEnv ensures the FUNC_<flag> names, which are
// generic and may be set for other commands, do not change the cluster.
func TestClusterCreate_NoGenericEnv(t *testing.T) {
	for _, env := range []string{
		"FUNC_NAME", "FUNC_RETRIES", "FUNC_SERVING", "FUNC_EVENTING",
		"FUNC_TEKTON", "FUNC_KEDA", "FUNC_KAFKA", "FUNC_DOMAIN", "FUNC_PAC_HOST",
	} {
		t.Run(env, func(t *testing.T) {
			cmd := NewClusterCreateCmd()
			name := strings.ReplaceAll(strings.ToLower(strings.TrimPrefix(env, "FUNC_")), "_", "-")
			flag := cmd.Flags().Lookup(name)
			t.Setenv(env, nonDefault(t, flag))

			if err := preRun(t, cmd); err != nil {
				t.Fatal(err)
			}
			if got := flag.Value.String(); got != flag.DefValue {
				t.Errorf("%s changed --%s to %q, want the default %q", env, name, got, flag.DefValue)
			}
		})
	}
}

// TestClusterCreate_FlagOverEnv ensures a flag given on the command line
// wins over its environment variable.
func TestClusterCreate_FlagOverEnv(t *testing.T) {
	t.Setenv("FUNC_CLUSTER_KEDA", "true")
	t.Setenv("FUNC_CLUSTER_NAME", "envname")

	cmd := NewClusterCreateCmd()
	if err := preRun(t, cmd, "--keda=false", "--name", "flagname"); err != nil {
		t.Fatal(err)
	}
	cfg := newClusterCreateConfig(cmd.Flags())
	if cfg.Keda || cfg.Name != "flagname" {
		t.Errorf("expected the flags to win, got Keda=%v Name=%q", cfg.Keda, cfg.Name)
	}
}

// TestClusterCreate_EmptyEnv ensures an empty variable counts as unset.
func TestClusterCreate_EmptyEnv(t *testing.T) {
	t.Setenv("FUNC_CLUSTER_NAME", "")
	t.Setenv("FUNC_CLUSTER_SERVING", "")

	cmd := NewClusterCreateCmd()
	if err := preRun(t, cmd); err != nil {
		t.Fatal(err)
	}
	cfg := newClusterCreateConfig(cmd.Flags())
	if cfg.Name != "func" || !cfg.Serving {
		t.Errorf("expected defaults, got Name=%q Serving=%v", cfg.Name, cfg.Serving)
	}
}

// TestClusterCreate_InvalidEnv ensures an invalid value is an error which
// names the variable.
func TestClusterCreate_InvalidEnv(t *testing.T) {
	for env, val := range map[string]string{
		"FUNC_CLUSTER_RETRIES": "many",
		"FUNC_CLUSTER_KEDA":    "yes please",
	} {
		t.Run(env, func(t *testing.T) {
			t.Setenv(env, val)
			err := preRun(t, NewClusterCreateCmd())
			if err == nil || !strings.Contains(err.Error(), env) {
				t.Errorf("expected an error naming %s, got %v", env, err)
			}
		})
	}
}

// TestClusterDelete_Env ensures delete reads FUNC_SKIP_REGISTRY_CONFIG.
func TestClusterDelete_Env(t *testing.T) {
	t.Setenv("FUNC_SKIP_REGISTRY_CONFIG", "true")

	cmd := NewClusterDeleteCmd()
	if err := preRun(t, cmd); err != nil {
		t.Fatal(err)
	}
	if !newClusterDeleteConfig(cmd.Flags()).SkipRegistryConfig {
		t.Error("expected SkipRegistryConfig from FUNC_SKIP_REGISTRY_CONFIG")
	}
}

// TestClusterEnv_Help ensures each flag's help names the variable which
// sets it, and that every flag has one.
func TestClusterEnv_Help(t *testing.T) {
	for _, tc := range []struct {
		cmd  *cobra.Command
		envs map[string]string
	}{
		{NewClusterCreateCmd(), clusterCreateEnvs},
		{NewClusterDeleteCmd(), clusterDeleteEnvs},
	} {
		tc.cmd.Flags().VisitAll(func(flag *pflag.Flag) {
			env, ok := tc.envs[flag.Name]
			if !ok {
				t.Errorf("%s: flag --%s has no environment variable", tc.cmd.Name(), flag.Name)
				return
			}
			if !strings.Contains(flag.Usage, "($"+env+")") {
				t.Errorf("%s: help of --%s should name ($%s): %q", tc.cmd.Name(), flag.Name, env, flag.Usage)
			}
		})
	}
}
