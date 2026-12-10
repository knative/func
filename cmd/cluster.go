package cmd

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"knative.dev/func/pkg/cluster"
)

// NewClusterCmd creates the parent command for cluster management.
//
// The command is marked Hidden and gated behind the FUNC_ENABLE_CLUSTER
// environment variable: invoking any subcommand without it set returns a
// non-zero exit and a helpful message. The command still appears in
// explicit `func cluster --help`, but not in the top-level listing.
func NewClusterCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "cluster",
		Aliases: []string{"clusters"},
		Short:   "Manage local clusters (experimental)",
		Hidden:  true,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if os.Getenv("FUNC_ENABLE_CLUSTER") == "" {
				return fmt.Errorf(
					"'%s cluster' is an experimental feature and is not enabled by default.\n"+
						"Set FUNC_ENABLE_CLUSTER to a non-empty value to enable it, e.g.:\n"+
						"  export FUNC_ENABLE_CLUSTER=1",
					cmd.Root().Name())
			}
			return nil
		},
		Long: `
NAME
	{{rootCmdUse}} cluster - Manage local development clusters (experimental)

SYNOPSIS
	{{rootCmdUse}} cluster <create|delete|list> [flags]

DESCRIPTION
	Manages local development clusters with Knative, Tekton, and other
	components pre-installed, alongside a local container registry for
	function image builds.

	This is an experimental feature; set FUNC_ENABLE_CLUSTER to a
	non-empty value to enable it.

	See '{{rootCmdUse}} cluster create --help' for the full list of
	configurable components and flags.

EXAMPLES
	o Create a default development cluster
	  $ {{rootCmdUse}} cluster create

	o Create a minimal cluster (Kubernetes + Contour + registry; no Serving/Eventing)
	  $ {{rootCmdUse}} cluster create --serving=false --eventing=false

	o List existing clusters
	  $ {{rootCmdUse}} cluster list

	o Remove the default cluster
	  $ {{rootCmdUse}} cluster delete

`,
	}
	cmd.AddCommand(NewClusterCreateCmd())
	cmd.AddCommand(NewClusterDeleteCmd())
	cmd.AddCommand(NewClusterListCmd())
	return cmd
}

// NewClusterCreateCmd creates the 'func cluster create' command.
func NewClusterCreateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a local development cluster",
		Long: `
NAME
	{{rootCmdUse}} cluster create - Create a local development cluster

SYNOPSIS
	{{rootCmdUse}} cluster create [-n|--name] [--domain] [--serving] [--eventing]
	             [--tekton] [--keda] [--kafka] [--container-engine]
	             [--namespace] [--pac-host]
	             [--skip-binaries] [--skip-registry-config] [--no-cleanup]
	             [--retries]

DESCRIPTION
	Creates a local development cluster preconfigured to run Functions,
	along with a local container registry and the components needed for
	the function runtime (Serving, Eventing, Tekton, etc).

	The generated kubeconfig is written under the func config directory and
	does not alter the system's existing kubernetes configuration. To use the
	cluster, export the KUBECONFIG path shown on successful creation, e.g.:

	  export KUBECONFIG=~/.config/func/clusters/func.local/kubeconfig.yaml

	Installed components are controlled by the --serving, --eventing,
	--tekton, --keda and --kafka flags. --serving and --eventing default to
	true (hack/cluster.sh always installs Serving). Contour is always present for
	the registry host Ingress: with Serving (default path) or standalone when
	--serving=false. Required binaries are downloaded into the func config
	directory on first use unless --skip-binaries is set.

	--kafka installs the Strimzi operator and a single-node Kafka broker in
	the "kafka" namespace, reachable in the cluster at
	func-kafka-kafka-bootstrap.kafka.svc:9093 (TLS + SCRAM-SHA-512). It also
	creates the topic "test-topic" and the user "test-kafka-user", whose
	password is in the Secret "test-kafka-user" in the "kafka" namespace.

EXAMPLES
	o Create a default development cluster (Serving + Eventing + registry)
	  $ {{rootCmdUse}} cluster create

	o Create a minimal cluster (Kubernetes + Contour + registry; no Serving/Eventing)
	  $ {{rootCmdUse}} cluster create --serving=false --eventing=false

	o Create a cluster with KEDA and a Kafka broker, for Kafka functions
	  $ {{rootCmdUse}} cluster create --keda --kafka

	o Create a cluster with a custom name and domain
	  $ {{rootCmdUse}} cluster create --name myproject --domain example.local

	o Preserve a failed cluster for inspection
	  $ {{rootCmdUse}} cluster create --no-cleanup
`,

		PreRunE: bindClusterEnv(clusterCreateEnvs),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg := newClusterCreateConfig(cmd.Flags())
			if err := cluster.Create(cmd.Context(), cfg, cmd.OutOrStderr()); err != nil {
				return err
			}
			// Scriptable output: on success stdout receives only the
			// kubeconfig path, so callers can do e.g.
			//   export KUBECONFIG=$(func cluster create)
			fmt.Fprintln(cmd.OutOrStdout(), cfg.Kubeconfig())
			return nil
		},
	}

	cmd.Flags().StringP("name", "n", "func",
		"Cluster name ($FUNC_CLUSTER_NAME)")
	cmd.Flags().Int("retries", 1,
		"Max cluster allocation attempts ($FUNC_CLUSTER_RETRIES)")
	cmd.Flags().Bool("serving", true,
		"Install Knative Serving ($FUNC_CLUSTER_SERVING)")
	cmd.Flags().Bool("eventing", true,
		"Install Knative Eventing ($FUNC_CLUSTER_EVENTING)")
	cmd.Flags().Bool("tekton", false,
		"Install Tekton + Pipelines-as-Code for in-cluster (remote) builds ($FUNC_CLUSTER_TEKTON)")
	cmd.Flags().Bool("keda", false,
		"Install KEDA ($FUNC_CLUSTER_KEDA)")
	cmd.Flags().Bool("kafka", false,
		"Install a single-node Kafka broker (Strimzi) ($FUNC_CLUSTER_KAFKA)")
	cmd.Flags().String("domain", "localtest.me",
		"DNS domain for services ($FUNC_CLUSTER_DOMAIN)")
	cmd.Flags().String("container-engine", "",
		"Container engine: docker or podman; auto-detected if unset, preferring docker when both are installed ($FUNC_CONTAINER_ENGINE)")
	cmd.Flags().String("namespace", "default",
		"Kubernetes namespace for RBAC bindings ($FUNC_NAMESPACE)")
	cmd.Flags().String("pac-host", "pac-ctr.localtest.me",
		"PAC controller hostname ($FUNC_INT_PAC_HOST)")
	cmd.Flags().Bool("skip-binaries", false,
		"Skip automatic binary downloads ($FUNC_SKIP_BINARIES)")
	cmd.Flags().Bool("skip-registry-config", false,
		"Skip host registry configuration ($FUNC_SKIP_REGISTRY_CONFIG)")
	cmd.Flags().Bool("no-cleanup", false,
		"Don't delete cluster on failure ($FUNC_NO_CLEANUP)")

	return cmd
}

// clusterCreateEnvs maps each flag of 'func cluster create' to the
// environment variable that sets it, as named in its help. The cluster
// names are the ones hack/cluster.sh reads.
var clusterCreateEnvs = map[string]string{
	"name":                 "FUNC_CLUSTER_NAME",
	"retries":              "FUNC_CLUSTER_RETRIES",
	"serving":              "FUNC_CLUSTER_SERVING",
	"eventing":             "FUNC_CLUSTER_EVENTING",
	"tekton":               "FUNC_CLUSTER_TEKTON",
	"keda":                 "FUNC_CLUSTER_KEDA",
	"kafka":                "FUNC_CLUSTER_KAFKA",
	"domain":               "FUNC_CLUSTER_DOMAIN",
	"container-engine":     "FUNC_CONTAINER_ENGINE",
	"namespace":            "FUNC_NAMESPACE",
	"pac-host":             "FUNC_INT_PAC_HOST",
	"skip-binaries":        "FUNC_SKIP_BINARIES",
	"skip-registry-config": "FUNC_SKIP_REGISTRY_CONFIG",
	"no-cleanup":           "FUNC_NO_CLEANUP",
}

// clusterDeleteEnvs is clusterCreateEnvs for 'func cluster delete'.
var clusterDeleteEnvs = map[string]string{
	"skip-registry-config": "FUNC_SKIP_REGISTRY_CONFIG",
}

// bindClusterEnv returns a PreRunE which sets each flag that was not given
// on the command line from its environment variable in envs, if that is
// set and not empty.
//
// The cluster commands read their flags this way instead of through
// bindEnv: bindEnv reads FUNC_<flag> for every flag, so FUNC_KEDA or
// FUNC_NAME set for something else would change the cluster, and the
// FUNC_CLUSTER_* names in the help would do nothing.
func bindClusterEnv(envs map[string]string) bindFunc {
	return func(cmd *cobra.Command, args []string) error {
		for name, env := range envs {
			flag := cmd.Flags().Lookup(name)
			if flag == nil {
				return fmt.Errorf("no flag %q for %s", name, env)
			}
			val := os.Getenv(env)
			if flag.Changed || val == "" {
				continue
			}
			if err := flag.Value.Set(val); err != nil {
				return fmt.Errorf("invalid value %q for %s: %w", val, env, err)
			}
		}
		return nil
	}
}

func newClusterCreateConfig(flags *pflag.FlagSet) cluster.ClusterConfig {
	str := func(name string) string { v, _ := flags.GetString(name); return v }
	boolean := func(name string) bool { v, _ := flags.GetBool(name); return v }
	retries, _ := flags.GetInt("retries")
	return cluster.ClusterConfig{
		Name:                    str("name"),
		Domain:                  str("domain"),
		Serving:                 boolean("serving"),
		Eventing:                boolean("eventing"),
		Tekton:                  boolean("tekton"),
		Keda:                    boolean("keda"),
		Kafka:                   boolean("kafka"),
		Retries:                 retries,
		Namespace:               str("namespace"),
		PacHost:                 str("pac-host"),
		SkipBinaries:            boolean("skip-binaries"),
		SkipRegistryConfig:      boolean("skip-registry-config"),
		NoCleanup:               boolean("no-cleanup"),
		ContainerEngineOverride: str("container-engine"),
		KubectlOverride:         os.Getenv("FUNC_TEST_KUBECTL"),        // override binary path
		KindOverride:            os.Getenv("FUNC_TEST_KIND"),           // override binary path
		GitHubActions:           os.Getenv("GITHUB_ACTIONS") == "true", // detect CI environments
	}
}

// NewClusterDeleteCmd creates the 'func cluster delete' command.
func NewClusterDeleteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "delete [name]",
		Short: "Delete a local development cluster",
		Long: `
NAME
	{{rootCmdUse}} cluster delete - Delete a local development cluster

SYNOPSIS
	{{rootCmdUse}} cluster delete [name] [--skip-registry-config]

DESCRIPTION
	Deletes a local development cluster. The in-cluster registry is removed
	with the Kind cluster; host registry trust is reverted only when this is
	the last func-managed cluster. If no name is given, the default cluster
	"func" is deleted.

	When no func-managed clusters are tracked, delete still runs the cleanup
	path (no error) so host registry trust can be cleared. A name that does
	not match any tracked cluster is an error when others exist.

	When multiple func-managed clusters exist, specify which one by name.
	Use '{{rootCmdUse}} cluster list' to see existing clusters.

	Pass --skip-registry-config to mirror a create invocation that
	used the same flag; otherwise delete attempts to remove host
	registry-trust entries it never added (harmless but noisy, and may
	prompt for sudo).

EXAMPLES
	o Delete the default "func" cluster
	  $ {{rootCmdUse}} cluster delete

	o Delete a named cluster
	  $ {{rootCmdUse}} cluster delete myproject

`,

		PreRunE: bindClusterEnv(clusterDeleteEnvs),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runClusterDelete(cmd, args)
		},
	}

	cmd.Flags().Bool("skip-registry-config", false,
		"Skip host registry configuration revert ($FUNC_SKIP_REGISTRY_CONFIG)")

	return cmd
}

func newClusterDeleteConfig(flags *pflag.FlagSet) cluster.ClusterConfig {
	skipRegistryConfig, _ := flags.GetBool("skip-registry-config")
	return cluster.ClusterConfig{
		Name:               "func",
		SkipRegistryConfig: skipRegistryConfig,
		KubectlOverride:    os.Getenv("FUNC_TEST_KUBECTL"),
		KindOverride:       os.Getenv("FUNC_TEST_KIND"),
		GitHubActions:      os.Getenv("GITHUB_ACTIONS") == "true",
	}
}

func runClusterDelete(cmd *cobra.Command, args []string) error {
	cfg := newClusterDeleteConfig(cmd.Flags())
	if len(args) > 0 {
		cfg.Name = args[0]
	}

	// If clusters are tracked and a non-matching name was given, refuse with
	// a clear message — otherwise hand off to Delete, which handles both
	// "delete the matched cluster" and "nothing tracked" (idempotent cleanup
	// of host registry trust when List() is empty).
	clusters := cluster.List()
	if len(clusters) > 0 {
		matched := false
		for _, c := range clusters {
			if c == cfg.Name {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("cluster %q not found; existing clusters: %v\nUse 'func cluster create' to create one", cfg.Name, clusters)
		}
	}
	return cluster.Delete(cmd.Context(), cfg, cmd.OutOrStderr())
}

// NewClusterListCmd creates the 'func cluster list' command.
func NewClusterListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List local development clusters",
		Long: `
NAME
	{{rootCmdUse}} cluster list - List local development clusters

SYNOPSIS
	{{rootCmdUse}} cluster list

DESCRIPTION
	Lists local development clusters managed by func. Output is the bare
	cluster name, one per line.

EXAMPLES
	o List existing clusters
	  $ {{rootCmdUse}} cluster list

`,
		RunE: func(cmd *cobra.Command, args []string) error {
			for _, name := range cluster.List() {
				fmt.Fprintln(cmd.OutOrStdout(), name)
			}
			return nil
		},
	}
}
