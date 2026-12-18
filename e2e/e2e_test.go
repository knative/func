//go:build e2e

/*
Package e2e provides an end-to-end test suite for the Functions CLI "func".

See README.md for more details.
*/
package e2e

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	fn "knative.dev/func/pkg/functions"

	"github.com/cloudevents/sdk-go/v2/binding"
	"github.com/cloudevents/sdk-go/v2/event"
	cehttp "github.com/cloudevents/sdk-go/v2/protocol/http"
	v1alpha1 "github.com/functions-dev/func-operator/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	fnhttp "knative.dev/func/pkg/http"
	"knative.dev/func/pkg/k8s"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// DefaultBin is the default binary to run, relative to this test file.
	// This is the binary built by default when running 'make'.
	// This can be customized with FUNC_E2E_BIN.
	// Note this is always relative to this test file.
	DefaultBin = "../func"

	// DefaultClean indicates whether or not tests should clean up after
	// themselves by deleting Function instances created during run.
	// Setting this to false significantly increases testing speed, but
	// results in lingering function instances after at test run.  Set to
	// "false" when expecting the test cluster to be removed after a test run,
	// such as in CI, but set to "true" for development, when the same test
	// cluster may be used across multiple test runs during debugging.
	DefaultClean = true

	// DefaultCleanImages indicates whether or not tests should clean up container
	// images and volumes after themselves. This is separate from DefaultClean
	// which handles cluster resources. This is necessary in CI which quickly
	// runs out of disk space during Quarkus and Springboot builds.
	// Disable with FUNC_E2E_CLEAN_IMAGES="false".
	DefaultCleanImages = true

	// DefaultGocoverdir defines the default path to use for the GOCOVERDIR
	// while executing tests.  This value can be altered using
	// FUNC_E2E_GOCOVERDIR. While this value could be passed through using
	// its original environment variable name "GOCOVERDIR", to keep with the
	// isolation of environment provided for all other values, this one is
	// likewise also isolated using the "FUNC_E2E_" prefix.
	DefaultGocoverdir = "../.coverage"

	// DefaultKubeconfig is the default path (relative to this test file) at
	// which the kubeconfig can be found which was created when setting up
	// a local test cluster using the cluster.sh script.  This can be
	// overridden using FUNC_E2E_KUBECONFIG.
	DefaultKubeconfig = "../hack/bin/kubeconfig.yaml"

	// DefaultNamespace for E2E tests. Defaults to "default" but can be
	// overridden using FUNC_E2E_NAMESPACE environment variable.
	DefaultNamespace = "default"

	// DefaultBrokerHost is the hostname of the Knative broker ingress.
	// Defaults to "broker.localtest.me" but can be overridden using
	// FUNC_E2E_BROKER_HOST environment variable.
	DefaultBrokerHost = "broker.localtest.me"

	// DefaultRegistry to use when running the e2e tests.  This is the URL
	// of the registry created by default when using the cluster.sh script
	// to set up a local testing cluster, but can be customized with
	// FUNC_E2E_REGISTRY.
	DefaultRegistry = "registry.localtest.me/func"

	// DefaultClusterRegistry to use for in-cluster (remote) builds.
	// This is the cluster-internal registry URL accessible from within
	// the cluster for Tekton builds. Can be customized with
	// FUNC_E2E_CLUSTER_REGISTRY.
	DefaultClusterRegistry = "registry.localtest.me/func"

	// DefaultVerbose sets the default for the --verbose flag of all commands.
	DefaultVerbose = false

	// DefaultTools is the path to supporting tools.
	DefaultTools = "../hack/bin"

	// DefaultTestdata is the path to supporting testdata
	DefaultTestdata = "./testdata"
)

// Final Settings
// Populated during init phase (see init func in Helpers below)
var (
	// Bin is the absolute path to the binary to use when testing.
	// Can be set with FUNC_E2E_BIN.
	Bin string

	// Clean instructs the system to remove resources created during testing.
	// Defaults to true.  Can be disabled with FUNC_E2E_CLEAN to speed up tests,
	// if the cluster is expected to be removed upon completion (such as in CI)
	Clean bool

	// CleanImages instructs the system to remove container images and volumes
	// created during testing. Separate from Clean which handles cluster resources.
	CleanImages bool

	// DockerHost is the DOCKER_HOST value to use for tests.
	// Can be set with FUNC_E2E_DOCKER_HOST.
	DockerHost string

	// Gocoverdir is the path to the directory which will be used for Go's
	// coverage reporting, provided to the test binary as GOCOVERDIR.  By
	// default the current user's environment is not used, and by default this
	// is set to ../.coverage (as relative to this test file).  This value
	// can be overridden with FUNC_E2E_GOCOVERDIR.
	Gocoverdir string

	// Kubeconfig is the path at which a kubeconfig suitable for running
	// E2E tests can be found.  By default the config located in
	// hack/bin/kubeconfig.yaml will be used.  This is created when running
	// hack/cluster.sh to set up a local test cluster.
	// To avoid confusion, the current user's KUBECONFIG will not be used.
	// Instead, this can be set explicitly using FUNC_E2E_KUBECONFIG.
	Kubeconfig string

	// Matrix indicates a full matrix test should be run.  Defaults to false.
	// Enable with FUNC_E2E_MATRIX=true
	Matrix bool

	// MatrixBuilders specifies builders to check during matrix tests.
	// Can be set with FUNC_E2E_MATRIX_BUILDERS.
	MatrixBuilders = []string{"host", "s2i", "pack"}

	// MatrixRuntimes for which runtime-specific tests should be run.  Defaults
	// to all core language runtimes.  Can be set with FUNC_E2E_MATRIX_RUNTIMES
	MatrixRuntimes = []string{"go", "python", "node", "typescript", "rust", "quarkus", "springboot"}

	// MatrixTemplates specifies the templates to check during matrix tests.
	MatrixTemplates = []string{"http", "cloudevents"}

	// BrokerHost is the hostname of the Knative broker ingress.
	// Defaults to "broker.localtest.me". Can be set with FUNC_E2E_BROKER_HOST.
	BrokerHost string

	// Namespace is the Kubernetes namespace where functions will be deployed
	// during tests. Defaults to "default".
	// Can be set with FUNC_E2E_NAMESPACE
	Namespace string

	// namespaceExplicit records whether FUNC_E2E_NAMESPACE was set, as opposed
	// to Namespace holding its default. setupEnv forces the CLI's namespace
	// only when it was, so an unset run keeps deploying wherever the
	// kubeconfig's current context points.
	namespaceExplicit bool

	// Plugin indicates func is being run as a plugin within Bin, and
	// the value of this argument is the subcommand.  For example, when
	// running e2e tests as a plugin to `kn`, Bin will be /path/to/kn and
	// 'Plugin' would be 'func'.  The resultant commands would then be
	//  /path/to/kn func {command}
	// Can be set with FUNC_E2E_PLUGIN
	Plugin string

	// PodmanHost is the DOCKER_HOST value to use specifically for Podman tests.
	// Can be set with FUNC_E2E_PODMAN_HOST.
	PodmanHost string

	// Registry is the container registry to use by default for tests;
	// defaulting to the local container registry set up by the allocation
	// script running on localhost:5000.
	// Can be set with FUNC_E2E_REGISTRY
	Registry string

	// RegistryInsecure makes func skip TLS verification with Registry, for a
	// registry whose certificate the machine running the tests does not
	// trust. Defaults to true for registry.localtest.me, which serves plain
	// HTTP.
	// Can be set with FUNC_E2E_REGISTRY_INSECURE
	RegistryInsecure bool

	// ClusterRegistry is the cluster-internal container registry to use
	// for in-cluster (remote) builds with Tekton. This is the registry
	// accessible from within the cluster.
	// Can be set with FUNC_E2E_CLUSTER_REGISTRY
	ClusterRegistry string

	// Podman indicates that the Pack and S2I builders should be used and
	// checked with the Podman container engine.
	// Set with FUNC_E2E_PODMAN
	Podman bool = false

	// ConfigCI enables Config CI tests which deploy functions via
	// generated GitHub Actions workflows using nektos/act.
	// Set with FUNC_E2E_CONFIG_CI
	ConfigCI bool = false

	// KafkaDeploy enables Kafka deploy tests which need a Kafka broker and KEDA
	// on the cluster, as installed by hack/cluster.sh with FUNC_CLUSTER_KAFKA=true.
	// Set with FUNC_E2E_KAFKA_DEPLOY
	KafkaDeploy bool = false

	// Verbose mode for all command runs.
	// Set with FUNC_E2E_VERBOSE
	Verbose bool

	// Tools is the path to tools which the E2E tests should use with
	// precedence.  It's a path, and is prepended to PATH.  By default this
	// is ./hack/bin which contains commands installed via ./hack/binaries.sh
	// (and should be of a known compatible version). Set with FUNC_E2E_TOOLS
	Tools string

	// Testdata is the path to the testdata directory, defaulting to ./testdata
	// Set with FUNC_E2E_TESTDATA
	Testdata string
)

// ----------------------------------------------------------------------------
// Test Initialization
// ----------------------------------------------------------------------------
//
// NOTE: Deprecated ENVS for backwards compatibility are mapped as follows:
// OLD                  New                           Final Variable
// ---------------------------------------------------
// E2E_FUNC_BIN      => FUNC_E2E_BIN               => Bin
// E2E_USE_KN_FUNC   => FUNC_E2E_PLUGIN            => Plugin
// E2E_REGISTRY_URL  => FUNC_E2E_REGISTRY          => Registry
// E2E_RUNTIMES      => FUNC_E2E_MATRIX_RUNTIMES   => MatrixRuntimes
//
// init global settings for the current run from environment
// we read E2E config settings passed via the FUNC_E2E_* environment
// variables.  These globals are used when creating test cases.
// Some tests pass these values as flags, sometimes as environment variables,
// sometimes not at all; hence why the actual environment setup is deferred
// into each test, merely reading them in here during E2E process init.
func init() {
	fmt.Fprintln(os.Stderr, "Initializing E2E Tests")
	fmt.Fprintln(os.Stderr, "----------------------")

	// Dump full environment when CI_DEBUGGING is set
	// (useful primarily when debugging a CI environment)
	if os.Getenv("CI_DEBUGGING") != "" {
		fmt.Fprintln(os.Stderr, "--  Initial Environment: ")
		for _, env := range os.Environ() {
			fmt.Fprintln(os.Stderr, "  ", env)
		}
		fmt.Fprintln(os.Stderr, "---------------------")
	}

	fmt.Fprintln(os.Stderr, "--  Preserved Environment: ")
	fmt.Fprintf(os.Stderr, "  HOME=%v\n", os.Getenv("HOME"))
	fmt.Fprintf(os.Stderr, "  PATH=%v\n", os.Getenv("PATH"))
	fmt.Fprintf(os.Stderr, "  XDG_CONFIG_HOME=%v\n", os.Getenv("XDG_CONFIG_HOME"))
	fmt.Fprintf(os.Stderr, "  XDG_RUNTIME_DIR=%v\n", os.Getenv("XDG_RUNTIME_DIR"))
	fmt.Fprintln(os.Stderr, "--  Config Provided: ")
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_BIN=%v\n", os.Getenv("FUNC_E2E_BIN"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_CLEAN=%v\n", os.Getenv("FUNC_E2E_CLEAN"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_CLEAN_IMAGES=%v\n", os.Getenv("FUNC_E2E_CLEAN_IMAGES"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_DOCKER_HOST=%v\n", os.Getenv("FUNC_E2E_DOCKER_HOST"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_BROKER_HOST=%v\n", os.Getenv("FUNC_E2E_BROKER_HOST"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_GOCOVERDIR=%v\n", os.Getenv("FUNC_E2E_GOCOVERDIR"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_HOME=%v\n", os.Getenv("FUNC_E2E_HOME"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_KUBECONFIG=%v\n", os.Getenv("FUNC_E2E_KUBECONFIG"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_MATRIX=%v\n", os.Getenv("FUNC_E2E_MATRIX"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_MATRIX_BUILDERS=%v\n", os.Getenv("FUNC_E2E_MATRIX_BUILDERS"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_MATRIX_RUNTIMES=%v\n", os.Getenv("FUNC_E2E_MATRIX_RUNTIMES"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_NAMESPACE=%v\n", os.Getenv("FUNC_E2E_NAMESPACE"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_PLUGIN=%v\n", os.Getenv("FUNC_E2E_PLUGIN"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_PODMAN_HOST=%v\n", os.Getenv("FUNC_E2E_PODMAN_HOST"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_REGISTRY=%v\n", os.Getenv("FUNC_E2E_REGISTRY"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_REGISTRY_INSECURE=%v\n", os.Getenv("FUNC_E2E_REGISTRY_INSECURE"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_PODMAN=%v\n", os.Getenv("FUNC_E2E_PODMAN"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_CONFIG_CI=%v\n", os.Getenv("FUNC_E2E_CONFIG_CI"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_KAFKA_DEPLOY=%v\n", os.Getenv("FUNC_E2E_KAFKA_DEPLOY"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_TOOLS=%v\n", os.Getenv("FUNC_E2E_TOOLS"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_TESTDATA=%v\n", os.Getenv("FUNC_E2E_TESTDATA"))
	fmt.Fprintf(os.Stderr, "  FUNC_E2E_VERBOSE=%v\n", os.Getenv("FUNC_E2E_VERBOSE"))
	fmt.Fprintf(os.Stderr, "  (deprecated) E2E_FUNC_BIN=%v\n", os.Getenv("E2E_FUNC_BIN"))
	fmt.Fprintf(os.Stderr, "  (deprecated) E2E_REGISTRY_URL=%v\n", os.Getenv("E2E_REGISTRY_URL"))
	fmt.Fprintf(os.Stderr, "  (deprecated) E2E_RUNTIMES=%v\n", os.Getenv("E2E_RUNTIMES"))
	fmt.Fprintf(os.Stderr, "  (deprecated) E2E_USE_KN_FUNC=%v\n", os.Getenv("E2E_USE_KN_FUNC"))

	fmt.Fprintln(os.Stderr, "---------------------")

	// Read all envs into their final variables
	readEnvs()

	fmt.Fprintln(os.Stderr, "Final Config:")
	fmt.Fprintf(os.Stderr, "  Bin=%v\n", Bin)
	fmt.Fprintf(os.Stderr, "  BrokerHost=%v\n", BrokerHost)
	fmt.Fprintf(os.Stderr, "  Clean=%v\n", Clean)
	fmt.Fprintf(os.Stderr, "  CleanImages=%v\n", CleanImages)
	fmt.Fprintf(os.Stderr, "  DockerHost=%v\n", DockerHost)
	fmt.Fprintf(os.Stderr, "  Gocoverdir=%v\n", Gocoverdir)
	fmt.Fprintf(os.Stderr, "  KafkaDeploy=%v\n", KafkaDeploy)
	fmt.Fprintf(os.Stderr, "  Kubeconfig=%v\n", Kubeconfig)
	fmt.Fprintf(os.Stderr, "  Matrix=%v\n", Matrix)
	fmt.Fprintf(os.Stderr, "  MatrixBuilders=%v\n", toCSV(MatrixBuilders))
	fmt.Fprintf(os.Stderr, "  MatrixRuntimes=%v\n", toCSV(MatrixRuntimes))
	fmt.Fprintf(os.Stderr, "  MatrixTemplates=%v\n", toCSV(MatrixTemplates))
	fmt.Fprintf(os.Stderr, "  Namespace=%v\n", Namespace)
	fmt.Fprintf(os.Stderr, "  Plugin=%v\n", Plugin)
	fmt.Fprintf(os.Stderr, "  PodmanHost=%v\n", PodmanHost)
	fmt.Fprintf(os.Stderr, "  Registry=%v\n", Registry)
	fmt.Fprintf(os.Stderr, "  RegistryInsecure=%v\n", RegistryInsecure)
	fmt.Fprintf(os.Stderr, "  ClusterRegistry=%v\n", ClusterRegistry)
	fmt.Fprintf(os.Stderr, "  Podman=%v\n", Podman)
	fmt.Fprintf(os.Stderr, "  Tools=%v\n", Tools)
	fmt.Fprintf(os.Stderr, "  Testdata=%v\n", Testdata)
	fmt.Fprintf(os.Stderr, "  Verbose=%v\n", Verbose)
	fmt.Fprintf(os.Stderr, "  SocatImage=%v\n", k8s.SocatImage)

	// Coverage
	// --------
	// Create Gocoverdir if it does not already exist
	if err := os.MkdirAll(Gocoverdir, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "error creating coverage directory %q: %v\n", Gocoverdir, err)
	}

	// Version
	fmt.Fprintln(os.Stderr, "---------------------")
	fmt.Fprintln(os.Stderr, "Func Version:")
	printVersion()
	fmt.Fprintln(os.Stderr, "--- init complete ---")
}

// readEnvs and apply defaults, populating the named global variables with
// the final values which will be used by all tests.
func readEnvs() {
	// Bin - path to binary which will be used when running the tests.
	Bin = getEnvPath("FUNC_E2E_BIN", "E2E_FUNC_BIN", DefaultBin)
	// Final =          current ENV, deprecated ENV, default

	// BrokerHost - the hostname of the Knative broker ingress
	BrokerHost, _ = getEnv("FUNC_E2E_BROKER_HOST", "", DefaultBrokerHost)

	// Clean up deployed functions before starting next test
	Clean = getEnvBool("FUNC_E2E_CLEAN", "", DefaultClean)

	// Clean up container images and volumes after tests
	CleanImages = getEnvBool("FUNC_E2E_CLEAN_IMAGES", "", DefaultCleanImages)

	// DockerHost - the DOCKER_HOST to use for container operations (not including podman-specific tests)
	DockerHost, _ = getEnv("FUNC_E2E_DOCKER_HOST", "", "")

	// Gocoverdir - the coverage directory to use while testing the go binary.
	Gocoverdir = getEnvPath("FUNC_E2E_GOCOVERDIR", "", DefaultGocoverdir)

	// Kubeconfig - the kubeconfig to pass ass KUBECONFIG env to test
	// environments.
	Kubeconfig = getEnvPath("FUNC_E2E_KUBECONFIG", "", DefaultKubeconfig)

	// Matrix - optionally enable matrix test
	Matrix = getEnvBool("FUNC_E2E_MATRIX", "", false)

	// Builders - can optionally pass a list of builders to test, overriding
	// the default of testing all. Example "FUNC_E2E_MATRIX_BUILDERS=pack,s2i"
	MatrixBuilders = getEnvList("FUNC_E2E_MATRIX_BUILDERS", "", toCSV(MatrixBuilders))

	// Runtimes - can optionally pass a list of runtimes to test, overriding
	// the default of testing all builtin runtimes.
	// Example "FUNC_E2E_MATRIX_RUNTIMES=go,python"
	MatrixRuntimes = getEnvList("FUNC_E2E_MATRIX_RUNTIMES", "E2E_RUNTIMES", toCSV(MatrixRuntimes))

	// Templates
	MatrixTemplates = getEnvList("FUNC_E2E_MATRIX_TEMPLATES", "", toCSV(MatrixTemplates))

	// Namespace - the Kubernetes namespace where functions will be deployed.
	// namespaceExplicit records whether FUNC_E2E_NAMESPACE was set, as
	// opposed to Namespace holding its default. Only an explicitly set
	// namespace is forced on the CLI; see setupEnv.
	Namespace, namespaceExplicit = getEnv("FUNC_E2E_NAMESPACE", "", DefaultNamespace)

	// Plugin - if set, func is a plugin and Bin is the one plugging. The value
	// is the name of the subcommand.
	Plugin, _ = getEnv("FUNC_E2E_PLUGIN", "E2E_USE_KN_FUNC", "")
	// Plugin Backwards compatibility:
	// If set to "true", the default value is "func" because the deprecated
	// value was literal string "true".
	if Plugin == "true" {
		Plugin = "func"
	}

	// Podman - optionally enable Podman S2I and Builder test
	Podman = getEnvBool("FUNC_E2E_PODMAN", "", false)

	// ConfigCI - optionally enable Config CI tests
	ConfigCI = getEnvBool("FUNC_E2E_CONFIG_CI", "", false)

	// KafkaDeploy - optionally enable Kafka deploy tests
	KafkaDeploy = getEnvBool("FUNC_E2E_KAFKA_DEPLOY", "", false)

	// PodmanHost - the DOCKER_HOST to use specifically during Podman tests
	// If FUNC_E2E_PODMAN is enabled but FUNC_E2E_PODMAN_HOST is not set,
	// try to auto-detect the Podman socket path
	PodmanHost, _ = getEnv("FUNC_E2E_PODMAN_HOST", "", "")
	if Podman && PodmanHost == "" {
		PodmanHost = detectPodmanSocket()
		if PodmanHost != "" {
			fmt.Fprintf(os.Stderr, "  Auto-detected Podman socket: %s\n", PodmanHost)
		}
	}

	// Registry - the registry URL including any account/repository at that
	// registry.  Example:  docker.io/alice.  Default is the local registry.
	Registry, _ = getEnv("FUNC_E2E_REGISTRY", "E2E_REGISTRY_URL", DefaultRegistry)

	// RegistryInsecure - skip TLS verification with Registry. The default
	// local registry serves plain HTTP, so there it defaults to true.
	RegistryInsecure = getEnvBool("FUNC_E2E_REGISTRY_INSECURE", "", strings.Contains(Registry, "registry.localtest.me"))

	// ClusterRegistry - the cluster-internal registry URL for in-cluster builds
	ClusterRegistry, _ = getEnv("FUNC_E2E_CLUSTER_REGISTRY", "", DefaultClusterRegistry)

	// Verbose env as a truthy boolean
	Verbose = getEnvBool("FUNC_E2E_VERBOSE", "", DefaultVerbose)

	// Tools - the path to supporting tools.
	Tools = getEnvPath("FUNC_E2E_TOOLS", "", DefaultTools)

	// Testdata - the path to supporting testdata
	Testdata = getEnvPath("FUNC_E2E_TESTDATA", "", DefaultTestdata)
}

// ----------------------------------------------------------------------------
// Helpers
// ----------------------------------------------------------------------------

// fromCleanEnv provides a clean environment for a function E2E test.
func fromCleanEnv(t *testing.T, name string) (root string) {
	root = cdTemp(t, name)
	setupEnv(t)
	return
}

// cdTmp changes to a new temporary directory for running the test.
// Essentially equivalent to creating a new directory before beginning to
// use func.  The path created is returned.
func cdTemp(t *testing.T, name string) string {
	pwd, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	tmp := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(tmp, 0755); err != nil {
		panic(err)
	}
	if err := os.Chdir(tmp); err != nil {
		panic(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(pwd); err != nil {
			panic(err)
		}
	})
	return tmp
}

// setupEnv before running a test to remove all environment variables and
// set the required environment variables to those specified during
// initialization.
//
// Every test must be run with a nearly completely isolated environment,
// otherwise a developer's local environment will affect the E2E tests when
// run locally outside of CI. Some environment variables, provided via
// FUNC_E2E_* or other settings, are explicitly set here.
func setupEnv(t *testing.T) {
	t.Helper()
	// Preserve HOME, PATH and some XDG paths, and PATH
	home := os.Getenv("HOME")
	path := Tools + ":" + os.Getenv("PATH") // Prepend E2E tools
	xdgConfigHome := os.Getenv("XDG_CONFIG_HOME")
	xdgRuntimeDir := os.Getenv("XDG_RUNTIME_DIR")
	// Preserve SSH environment variables for git operations (needed when
	// git configs rewrite HTTPS URLs to SSH URLs)
	sshAuthSock := os.Getenv("SSH_AUTH_SOCK")
	sshAgentPid := os.Getenv("SSH_AGENT_PID")

	// Clear everything else
	os.Clearenv()

	os.Setenv("HOME", home)
	os.Setenv("PATH", path)
	os.Setenv("XDG_CONFIG_HOME", xdgConfigHome)
	os.Setenv("XDG_RUNTIME_DIR", xdgRuntimeDir)
	if sshAuthSock != "" {
		os.Setenv("SSH_AUTH_SOCK", sshAuthSock)
	}
	if sshAgentPid != "" {
		os.Setenv("SSH_AGENT_PID", sshAgentPid)
	}
	os.Setenv("KUBECONFIG", Kubeconfig)
	os.Setenv("GOCOVERDIR", Gocoverdir)
	os.Setenv("FUNC_VERBOSE", fmt.Sprintf("%t", Verbose))

	// The Registry will be set either during first-time setup using the
	// global config, or already defaulted by the user via environment variable.
	os.Setenv("FUNC_REGISTRY", Registry)

	// The CLI reads FUNC_NAMESPACE through viper's "func" env prefix, so this
	// is what makes FUNC_E2E_NAMESPACE reach the deploy. Set only when
	// FUNC_E2E_NAMESPACE was set explicitly: without it the CLI falls back
	// to the kubeconfig's current context, which is the long-standing
	// behaviour and what CI relies on.
	if namespaceExplicit {
		os.Setenv("FUNC_NAMESPACE", Namespace)
	}

	// The environment was cleared above, so a FUNC_REGISTRY_INSECURE set by
	// the caller never reaches func: FUNC_E2E_REGISTRY_INSECURE carries it.
	if RegistryInsecure {
		os.Setenv("FUNC_REGISTRY_INSECURE", "true")
	}

	// If the docker host is set, it should affect any tests which perform
	// container operations except for podman-specific tests.  These use
	// the FUNC_E2E_PODMAN_HOST value during test execution directly.
	os.Setenv("DOCKER_HOST", DockerHost)

	// The following host-builder related settings will become the defaults
	// once the host builder supports the core runtimes.  Setting them here in
	// order to futureproof individual tests.
	os.Setenv("FUNC_BUILDER", "host") // default to host builder
}

// setupPodmanEnvs
// - configures VM to treat registry.localtest.me as an insecure registry
// - creates an XDG_CONFIG_HOME and XDG_DATA_HOME
func setupPodman(t *testing.T) error {
	t.Helper()

	// Podman Socket
	os.Setenv("DOCKER_HOST", PodmanHost)

	// Podman Config
	// NOTE: the unqualified-search-registries and short-name-mode may be
	// unnecessary.
	cfg := `unqualified-search-registries = ["docker.io", "quay.io", "registry.fedoraproject.org", "registry.access.redhat.com"]
short-name-mode="permissive"

[[registry]]
location="registry.localtest.me"
insecure=true
`
	cfgPath := filepath.Join(t.TempDir(), "registries.conf")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0644); err != nil {
		return fmt.Errorf("failed to create registries.conf: %v", err)
	}
	os.Setenv("CONTAINERS_REGISTRIES_CONF", cfgPath)

	// Done if Linux
	if runtime.GOOS == "linux" {
		// Podman machine setup is only needed on macOS/Windows
		// On Linux, Podman runs natively without a VM
		t.Log("Running on Linux - Podman machine setup not needed")
		return nil

	}

	// Windows and Darwin must run Podman in a VM.
	// connect the pipes

	// List available machines (debug)
	t.Log("Available Podman Machines:")
	listCmd := exec.Command("podman", "machine", "list")
	output, err := listCmd.CombinedOutput()
	if err != nil {
		return err
	}
	t.Logf("%s", output)

	// Check if a Podman machine is running
	// The output contains "Currently running" or similar text when a machine is active
	if !strings.Contains(string(output), "Currently running") && !strings.Contains(string(output), "Running") {
		return fmt.Errorf("Podman machine is not running. Please start it with: podman machine start podman-machine-default")
	}

	return nil
}

// newCmd returns an *exec.Cmd
// bin will be FUNC_E2E_BIN, and if FUNC_E2E_PLUGIN is set, the subcommand
// will be set as well. Arguments are set to those provided.
func newCmd(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	bin := Bin

	// If Plugin provided, it is a subcommand so prepend it to args.
	if Plugin != "" {
		args = append([]string{Plugin}, args...)
	}

	// Add verbose flag if Verbose is set
	if Verbose {
		args = append(args, "-v")
	}

	// Debug

	b := strings.Builder{}
	for _, arg := range args {
		b.WriteString(arg + " ")
	}
	base := filepath.Base(bin)
	t.Logf("$ %v %v\n", base, b.String())

	cmd := exec.Command(bin, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd
}

// newCmdOutput is newCmd for tests that read the output: CombinedOutput
// refuses a command whose streams are already set, so leave them unset.
func newCmdOutput(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	cmd := newCmd(t, args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	return cmd
}

// disableNpmAudit turns npm's audit off in the builds of the node or
// typescript function at root, by adding NPM_CONFIG_AUDIT=false to its build
// envs. Call it right after func init. Other runtimes are left alone.
//
// npm audits after every install, and no test reads the audit's summary. An
// advisory on a package deep in a large dependency tree can make the audit
// take a minute per build, as npm then checks every published version of each
// package that depends on the flagged one. The price: e2e builds skip the
// audit that users' builds run, so the tests do not show such a slowdown.
func disableNpmAudit(t *testing.T, root, runtime string) {
	t.Helper()
	if runtime != "node" && runtime != "typescript" {
		return
	}
	f, err := fn.NewFunction(root)
	if err != nil {
		t.Fatal(err)
	}
	name, value := "NPM_CONFIG_AUDIT", "false"
	f.Build.BuildEnvs = append(f.Build.BuildEnvs, fn.Env{Name: &name, Value: &value})
	if err := f.Write(); err != nil {
		t.Fatal(err)
	}
}

type waitOption func(*waitCfg)

type waitCfg struct {
	timeout       time.Duration // total time to wait
	interval      time.Duration // time between retries
	warnThreshold time.Duration // start warning after this long
	warnInterval  time.Duration // only warn this often
	content       string        // match content vs default HTTP OK
	template      string        // template name
}

func withWaitTimeout(t time.Duration) waitOption {
	return func(cfg *waitCfg) {
		cfg.timeout = t
	}
}

func withTemplate(t string) waitOption {
	return func(cfg *waitCfg) {
		cfg.template = t
	}
}

func withContentMatch(c string) waitOption {
	return func(cfg *waitCfg) {
		cfg.content = c
	}
}

func waitFor(t *testing.T, address string, options ...waitOption) (ok bool) {
	t.Helper()
	cfg := waitCfg{}
	for _, o := range options {
		o(&cfg)
	}
	if cfg.template == "cloudevents" {
		return waitForCloudevent(t, address, options...)
	} else if cfg.content != "" {
		return waitForContent(t, address, cfg.content, "expected content not found", options...)
	} else {
		return waitForContent(t, address, "OK", "expected OK response", options...)
	}
}

// waitForCloudevent returns true if there is a service at the given address
// which accepts CloudEvents and responds with HTTP 200 when given a cloudevent
func waitForCloudevent(t *testing.T, address string, options ...waitOption) (ok bool) {
	t.Helper()

	cfg := waitCfg{
		timeout:       2 * time.Minute,
		interval:      5 * time.Second,
		warnThreshold: 30 * time.Second,
		warnInterval:  10 * time.Second,
	}
	for _, o := range options {
		o(&cfg)
	}

	client := httpClient(t)

	startTime := time.Now()
	lastWarnTime := time.Time{}
	attemptCount := 0

	for time.Since(startTime) < cfg.timeout {
		attemptCount++
		time.Sleep(cfg.interval)

		req, err := http.NewRequest("POST", address, strings.NewReader(`{"message": "test"}`))
		if err != nil {
			t.Fatalf("error creating request: %v", err)
			return false
		}

		// Set CloudEvents headers
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Ce-Id", "test-event-1")
		req.Header.Set("Ce-Type", "test.event.type")
		req.Header.Set("Ce-Source", "e2e-test")
		req.Header.Set("Ce-Specversion", "1.0")

		res, err := client.Do(req)
		if err != nil {
			elapsed := time.Since(startTime)
			if elapsed > cfg.warnThreshold && time.Since(lastWarnTime) >= cfg.warnInterval {
				t.Logf("unable to contact function (attempt %v, elapsed %v). %v", attemptCount, elapsed.Round(time.Second), err)
				lastWarnTime = time.Now()
			}
			continue
		}
		defer res.Body.Close()

		if res.StatusCode == 200 {
			// Validate that the response is a proper CloudEvent
			// CloudEvents can be in either binary or structured mode

			// Read the response body first
			body, err := io.ReadAll(res.Body)
			if err != nil {
				t.Logf("Error reading response body: %v", err)
				continue
			}

			// Ensure body is valid JSON
			var jsonBody any
			if err := json.Unmarshal(body, &jsonBody); err != nil {
				elapsed := time.Since(startTime)
				if elapsed > cfg.warnThreshold && time.Since(lastWarnTime) >= cfg.warnInterval {
					t.Logf("Function returned 200 but invalid JSON body (attempt %v, elapsed %v): %v", attemptCount, elapsed.Round(time.Second), err)
					lastWarnTime = time.Now()
				}
				continue
			}

			// Check for CloudEvent response (either mode)
			contentType := res.Header.Get("Content-Type")
			ceSpecVersion := res.Header.Get("Ce-Specversion")

			if contentType == "application/cloudevents+json" {
				// Valid structured CloudEvent
				t.Logf("Received valid structured CloudEvent response")
				return true
			} else if ceSpecVersion != "" {
				// Valid binary CloudEvent
				t.Logf("Received valid binary CloudEvent response")
				return true
			}

			// Neither structured nor binary CloudEvent
			elapsed := time.Since(startTime)
			if elapsed > cfg.warnThreshold && time.Since(lastWarnTime) >= cfg.warnInterval {
				t.Logf("Function returned 200 but response is not a CloudEvent (attempt %v, elapsed %v)", attemptCount, elapsed.Round(time.Second))
				t.Logf("Content-Type: %s, Ce-Specversion: %s", contentType, ceSpecVersion)
				lastWarnTime = time.Now()
			}
			continue
		}

		if res.StatusCode == 500 {
			body, _ := io.ReadAll(res.Body)
			t.Log("500 response received; canceling retries.")
			t.Logf("Response: %s\n", body)
			return false
		}

		elapsed := time.Since(startTime)
		if elapsed > cfg.warnThreshold && time.Since(lastWarnTime) >= cfg.warnInterval {
			t.Logf("Function responded with status %d (attempt %v, elapsed %v)", res.StatusCode, attemptCount, elapsed.Round(time.Second))
			lastWarnTime = time.Now()
		}
	}

	t.Logf("Could not validate CloudEvents function after %v (timeout %v)", time.Since(startTime).Round(time.Second), cfg.timeout)
	return false
}

// kafkaRecordEvent returns the CloudEvent the Kafka runtime
// (knative-extensions/func-adapter-kafka) delivers to a function for a plain
// Kafka record, one without ce_* headers: the record's bytes as
// application/octet-stream data, of type dev.knative.kafka.event, with the
// record's coordinates in extensions. It is a copy of kafkaMessageToEvent in
// that repository's kafka/consumer.go, which is not exported, at the version
// of knative.dev/func-adapter-kafka in go.mod: check it again when that
// version changes.
func kafkaRecordEvent(brokers, topic string, partition int32, offset int64, timestamp time.Time, key, value []byte) event.Event {
	e := event.New()
	e.SetSpecVersion("1.0")
	e.SetID(fmt.Sprintf("partition:%d/offset:%d", partition, offset))
	e.SetSource(fmt.Sprintf("kafka://%s/%s", brokers, topic))
	e.SetType("dev.knative.kafka.event")
	e.SetTime(timestamp)
	_ = e.SetData("application/octet-stream", value)
	e.SetExtension("kafkatopic", topic)
	e.SetExtension("kafkapartition", partition)
	e.SetExtension("kafkaoffset", strconv.FormatInt(offset, 10))
	if len(key) > 0 {
		e.SetExtension("kafkakey", base64.StdEncoding.EncodeToString(key))
		if kafkaKeyHeaderSafe(key) {
			e.SetSubject(string(key))
		}
	}
	return e
}

// kafkaKeyHeaderSafe reports whether the Kafka runtime sets a record's key as
// the event's subject: only a key that is valid UTF-8 with no control
// characters, which can go in a header as it is. It mirrors keyHeaderSafe in
// the runtime's kafka/consumer.go.
func kafkaKeyHeaderSafe(key []byte) bool {
	if !utf8.Valid(key) {
		return false
	}
	for _, r := range string(key) {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// assertAcceptsKafkaRecordEvent fails the test unless the function at address
// answers with a 2xx to the CloudEvent the Kafka runtime delivers for a plain
// Kafka record (see kafkaRecordEvent), sent as the runtime sends it: in binary
// mode, its data a payload that is neither JSON nor UTF-8. The runtime commits
// a record only once the function answers it with a 2xx, and by default
// retries without limit, so a function that rejects this event blocks its
// partition. Only the status is checked, as the runtime ignores the response.
//
// Call it once the function is up (waitFor). It retries, for a minute, only
// while the function cannot be reached or the platform answers for it (502,
// 503, 504); any other answer that is not a 2xx fails the test at once.
func assertAcceptsKafkaRecordEvent(t *testing.T, address string) {
	t.Helper()
	const (
		timeout  = time.Minute
		interval = 2 * time.Second
	)
	// A text key, so the event carries a subject as well as kafkakey.
	key := []byte("func-e2e-key")
	// A record value as a binary format (Avro, Protobuf) would give: not
	// JSON, and not valid UTF-8.
	value := []byte("func e2e kafka record, not JSON: \x00\x01\xfe\xff")
	e := kafkaRecordEvent("kafka-bootstrap.kafka:9092", "func-e2e-topic", 0, 42,
		time.Now().UTC().Truncate(time.Millisecond), key, value)
	// The runtime validates each event before it sends it.
	if err := e.Validate(); err != nil {
		t.Fatalf("the Kafka record event is not valid: %v", err)
	}

	client := httpClient(t)
	deadline := time.Now().Add(timeout)
	for attempt := 1; ; attempt++ {
		req, err := http.NewRequest(http.MethodPost, address, nil)
		if err != nil {
			t.Fatalf("error creating request: %v", err)
		}
		if err := cehttp.WriteRequest(binding.WithForceBinary(t.Context()), (*binding.EventMessage)(&e), req); err != nil {
			t.Fatalf("error encoding the Kafka record event: %v", err)
		}

		var retry string
		res, err := client.Do(req)
		if err != nil {
			retry = err.Error()
		} else {
			body, _ := io.ReadAll(res.Body)
			res.Body.Close()
			switch {
			case res.StatusCode >= 200 && res.StatusCode < 300:
				t.Logf("Function accepted the Kafka record event (status %d)", res.StatusCode)
				return
			case res.StatusCode == http.StatusBadGateway, res.StatusCode == http.StatusServiceUnavailable, res.StatusCode == http.StatusGatewayTimeout:
				retry = fmt.Sprintf("status %d: %s", res.StatusCode, body)
			default:
				t.Fatalf("function rejected the CloudEvent the Kafka runtime delivers for a plain Kafka record (type %s, %s data), "+
					"which would block the record's partition: status %d, response: %s",
					e.Type(), e.DataContentType(), res.StatusCode, body)
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("function did not answer the CloudEvent the Kafka runtime delivers for a plain Kafka record "+
				"after %d attempts in %v; last: %s", attempt, timeout, retry)
		}
		t.Logf("Kafka record event not delivered (attempt %d), retrying: %s", attempt, retry)
		time.Sleep(interval)
	}
}

// waitFor an endpoint to return an OK response which includes the given
// content.
//
// If the Function returns a 500, it is considered a positive test failure
// by the implementation and retries are discontinued.
//
// Reasoning: This will be a false negative if port 8080 is being used
// by another process.  This will fail because, if a service is already running
// on port 8080, Functions will automatically choose to run the next higher
// unused port.  And this will be a false positive if there happens to be
// a service not already running on the port which happens to implement an
// echo.  For example there is another process outside the E2Es which is
// currently executing a `func run`
// Note that until this is implemented, this temporary implementation also
// forces single-threaded test execution.
func waitForContent(t *testing.T, address, content, errMsg string, options ...waitOption) (ok bool) {
	t.Helper()
	cfg := waitCfg{
		timeout:       2 * time.Minute,
		interval:      5 * time.Second,
		warnThreshold: 30 * time.Second,
		warnInterval:  10 * time.Second,
	}
	for _, o := range options {
		o(&cfg)
	}

	var (
		mismatchLast     = ""    // cache the last content for squelching purposes.
		mismatchReported = false // note that the given content was reported
	)

	client := httpClient(t)

	startTime := time.Now()
	lastWarnTime := time.Time{}
	attemptCount := 0

	for time.Since(startTime) < cfg.timeout {
		attemptCount++
		time.Sleep(cfg.interval)
		res, err := client.Get(address)
		if err != nil {
			elapsed := time.Since(startTime)
			if elapsed > cfg.warnThreshold && time.Since(lastWarnTime) >= cfg.warnInterval {
				t.Logf("unable to contact function (attempt %v, elapsed %v). %v", attemptCount, elapsed.Round(time.Second), err)
				lastWarnTime = time.Now()
			}
			continue
		}
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Logf("error reading function response. %v", err)
			continue
		}
		defer res.Body.Close()
		if res.StatusCode == 500 {
			t.Log("500 response received; canceling retries.")
			t.Logf("Response: %s\n", body)
			return false
		}
		if !strings.Contains(string(body), content) {
			if string(body) != mismatchLast || !mismatchReported {
				if errMsg == "" {
					errMsg = "expected content not found"
				}
				t.Log("Response received, but " + errMsg)
				t.Logf("Response: %s\n", body)
				mismatchLast = string(body)
				mismatchReported = true
			}
			continue
		}
		return true
	}
	t.Logf("Could not validate function after %v (timeout %v)", time.Since(startTime).Round(time.Second), cfg.timeout)
	return
}

// isAbnormalExit checks an error returned from a cmd.Wait and returns true
// if the error is something other than a known exit 130 from a SIGINT.
func isAbnormalExit(t *testing.T, err error) bool {
	t.Helper()
	if err == nil {
		return false // no error is not an abnormal error.
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		exitCode := exitErr.ExitCode()
		// When interrupted, the exit will exit with an ExitError, but
		// should be exit code 130 (the code for SIGINT)
		if exitCode != 0 && exitCode != 130 {
			t.Fatalf("Function exited code %v", exitErr.ExitCode())
			return true
		}
	} else {
		t.Fatalf("Function errored during execution. %v", err)
		return true
	}
	return false
}

// setSecret creates or replaces a secret.
func setSecret(t *testing.T, name, ns string, data map[string][]byte) {
	t.Helper()
	ctx := t.Context()
	config, err := k8s.GetClientConfig().ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	_ = clientset.CoreV1().Secrets(ns).Delete(ctx, name, metav1.DeleteOptions{})
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Data:       data,
	}
	_, err = clientset.CoreV1().Secrets(ns).Create(ctx, secret, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
}

// setConfigMap creates or replaces a configMap
func setConfigMap(t *testing.T, name, ns string, data map[string]string) {
	t.Helper()
	ctx := t.Context()
	config, err := k8s.GetClientConfig().ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	_ = clientset.CoreV1().ConfigMaps(ns).Delete(ctx, name, metav1.DeleteOptions{})
	configMap := corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Data:       data,
	}
	_, err = clientset.CoreV1().ConfigMaps(ns).Create(ctx, &configMap, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
}

// containsInstance checks if the list includes the given instance.
func containsInstance(t *testing.T, list []fn.ListItem, name, namespace string) bool {
	t.Helper()
	for _, v := range list {
		if v.Name == name && v.Namespace == namespace {
			return true
		}
	}
	return false
}

// requiresKnative skips a test which deploys with the Knative deployer on a
// cluster which does not serve Knative Services, such as one where functions
// are deployed with the raw or keda deployer only.  It reads the suite's
// cluster, so call it after fromCleanEnv.
func requiresKnative(t *testing.T) {
	t.Helper()
	config, err := k8s.GetClientConfig().ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	disc, err := discovery.NewDiscoveryClientForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = disc.ServerResourcesForGroupVersion("serving.knative.dev/v1"); apierrors.IsNotFound(err) {
		t.Skip("Knative Serving is not installed")
	} else if err != nil {
		t.Fatal(err)
	}
}

// functionCR returns the Function CR of the named function, or nil if it has
// none. ok is false when the cluster has no Function CRD: without
// func-operator installed there is no CR to check.
func functionCR(t *testing.T, name string) (cr *v1alpha1.Function, ok bool) {
	t.Helper()
	config, err := k8s.GetClientConfig().ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	disc, err := discovery.NewDiscoveryClientForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = disc.ServerResourcesForGroupVersion(v1alpha1.GroupVersion.String()); apierrors.IsNotFound(err) {
		t.Log("Function CRD not installed, skipping the Function CR check")
		return nil, false
	} else if err != nil {
		t.Fatal(err)
	}

	scheme := k8sruntime.NewScheme()
	if err = v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cl, err := ctrlclient.New(config, ctrlclient.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	cr = &v1alpha1.Function{}
	err = cl.Get(t.Context(), ctrlclient.ObjectKey{Name: name, Namespace: Namespace}, cr)
	if apierrors.IsNotFound(err) {
		return nil, true
	}
	if err != nil {
		t.Fatal(err)
	}
	return cr, true
}

// assertFunctionCR fails the test unless the named function has a Function
// CR pointing at the repository url, revision and dir given.
func assertFunctionCR(t *testing.T, name, url, revision, dir string) {
	t.Helper()
	cr, ok := functionCR(t, name)
	if !ok {
		return
	}
	if cr == nil {
		t.Fatalf("expected function %q to have a Function CR", name)
	}
	r := cr.Spec.Repository
	if r.URL != url || r.Revision != revision || r.Dir != dir {
		t.Fatalf("expected the Function CR of %q to point at %q %q %q, got %q %q %q",
			name, url, revision, dir, r.URL, r.Revision, r.Dir)
	}
}

// assertNoFunctionCR fails the test if the named function has a Function CR.
func assertNoFunctionCR(t *testing.T, name string) {
	t.Helper()
	if cr, _ := functionCR(t, name); cr != nil {
		t.Fatalf("expected function %q to have no Function CR", name)
	}
}

// clean up by deleting the named function (via defers)
func clean(t *testing.T, name, ns string) {
	t.Helper()
	// Log committed CPU before cleanup (this test's pods are still up), so the
	// suite output carries a timeline of cluster load and we can see whether it
	// creeps toward the node's allocatable and triggers "Insufficient cpu".
	logClusterCPU(t)
	if !Clean {
		return
	}
	if err := newCmd(t, "delete", name, "--namespace", ns).Run(); err != nil {
		t.Logf("Error deleting function. %v", err)
	}
}

// logClusterCPU logs the cluster's committed CPU *requests* vs the node's
// allocatable — the figure the scheduler uses for its "Insufficient cpu"
// decision (not actual utilization). Best-effort; never fails a test.
func logClusterCPU(t *testing.T) {
	t.Helper()
	cmd := exec.Command("kubectl", "describe", "node")
	cmd.Env = append(os.Environ(), "KUBECONFIG="+Kubeconfig)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return
	}
	inAlloc := false
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "Allocated resources:") {
			inAlloc = true
			continue
		}
		if inAlloc && strings.HasPrefix(strings.TrimSpace(line), "cpu") {
			t.Logf("[cluster-cpu] %s", strings.TrimSpace(line)) // e.g. "cpu  1500m (75%)  2 (100%)"
			break
		}
	}
	// Break the total down into pod count + the biggest CPU requesters, so we can
	// see WHAT holds the CPU and whether pods/replicas accumulate across the run.
	logTopPodsCPU(t)
}

// logTopPodsCPU logs the number of non-terminal pods (only those count toward
// scheduling) and the top CPU requesters (namespace/name -> millicores). This
// reveals which workloads make up the committed CPU and what grows over a run.
func logTopPodsCPU(t *testing.T) {
	t.Helper()
	cmd := exec.Command("kubectl", "get", "pods", "-A",
		"--field-selector=status.phase!=Succeeded,status.phase!=Failed",
		"-o", `jsonpath={range .items[*]}{.metadata.namespace}/{.metadata.name}{range .spec.containers[*]}{" "}{.resources.requests.cpu}{end}{"\n"}{end}`)
	cmd.Env = append(os.Environ(), "KUBECONFIG="+Kubeconfig)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return
	}
	type pod struct {
		name  string
		milli int
	}
	var pods []pod
	total := 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		sum := 0
		for _, v := range f[1:] {
			sum += parseMilliCPU(v)
		}
		pods = append(pods, pod{f[0], sum})
		total += sum
	}
	sort.Slice(pods, func(i, j int) bool { return pods[i].milli > pods[j].milli })
	t.Logf("[cluster-cpu] %d non-terminal pods, %dm requested (sum)", len(pods), total)
	for i, p := range pods {
		if i >= 10 || p.milli == 0 {
			break
		}
		t.Logf("[cluster-cpu]   %4dm  %s", p.milli, p.name)
	}
}

// parseMilliCPU parses a Kubernetes CPU quantity ("100m", "1", "0.5") to millicores.
func parseMilliCPU(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if strings.HasSuffix(s, "m") {
		n, _ := strconv.Atoi(strings.TrimSuffix(s, "m"))
		return n
	}
	f, _ := strconv.ParseFloat(s, 64)
	return int(f * 1000)
}

// cleanImages removes container images and volumes created for a function during testing.
// This is separate from clean() which handles cluster resources.
func cleanImages(t *testing.T, name string) {
	t.Helper()

	if !CleanImages {
		return
	}

	// Log stats before cleanup
	logImageStats(t, name, "pre-cleanup")

	// Build the image name pattern used by the tests
	imageName := fmt.Sprintf("%s/%s", Registry, name)

	// Track what we cleaned
	var imagesRemoved, volumesRemoved int

	// Try to remove with Docker first
	dockerCmd := exec.Command("docker", "rmi", imageName)
	if output, err := dockerCmd.CombinedOutput(); err != nil {
		// Log but don't fail - image might not exist or Docker might not be available
		if strings.Contains(string(output), "No such image") {
			t.Logf("Docker image %s not found (already cleaned or never created)", imageName)
		} else {
			t.Logf("Docker image cleanup for %s failed: %v", imageName, err)
		}
	} else {
		imagesRemoved++
	}

	// Clean up any pack build cache volumes associated with this function
	// Format: pack-cache-func_{function-name}_latest-*
	volumePattern := fmt.Sprintf("pack-cache-func_%s_", name)

	// List and remove matching Docker volumes
	listCmd := exec.Command("docker", "volume", "ls", "--format", "{{.Name}}")
	if output, err := listCmd.Output(); err == nil {
		volumes := strings.Split(string(output), "\n")
		for _, vol := range volumes {
			vol = strings.TrimSpace(vol)
			if strings.HasPrefix(vol, volumePattern) {
				rmCmd := exec.Command("docker", "volume", "rm", vol)
				if err := rmCmd.Run(); err != nil {
					t.Logf("Failed to remove Docker volume %s: %v", vol, err)
				} else {
					volumesRemoved++
				}
			}
		}
	}

	// Log cleanup summary
	if imagesRemoved > 0 || volumesRemoved > 0 {
		t.Logf("Cleanup complete for %s: removed %d image(s) and %d volume(s)", name, imagesRemoved, volumesRemoved)
	} else {
		t.Logf("No images or volumes to clean for %s", name)
	}

	// Log stats after cleanup (but only if we actually cleaned something)
	if imagesRemoved > 0 {
		logImageStats(t, name, "post-cleanup")
	}
}

// logImageStats logs Docker/Podman storage statistics for debugging disk usage
func logImageStats(t *testing.T, name string, phase string) {
	t.Helper()

	// Get image name for this specific function
	imageName := fmt.Sprintf("%s/%s", Registry, name)

	// Check Docker image size
	dockerSizeCmd := exec.Command("docker", "images", "--format", "{{.Size}}", imageName)
	if output, err := dockerSizeCmd.Output(); err == nil && len(output) > 0 {
		t.Logf("[%s] Docker image %s size: %s", phase, imageName, strings.TrimSpace(string(output)))
	}

	// Log overall Docker storage usage (only once at the beginning to avoid noise)
	if phase == "pre-cleanup" {
		dockerDfCmd := exec.Command("docker", "system", "df", "--format", "{{.Type}}\t{{.Size}}\t{{.Reclaimable}}")
		if output, err := dockerDfCmd.Output(); err == nil {
			t.Logf("[%s] Docker storage usage:\n%s", phase, string(output))
		}
	}
}

// detectPodmanSocket attempts to auto-detect the Podman socket path.
// This replicates the logic from hack/set-podman-host.sh.
// Returns the socket path with unix:// prefix, or empty string if not found.
func detectPodmanSocket() string {
	// Check if podman command is available
	if _, err := exec.LookPath("podman"); err != nil {
		fmt.Fprintf(os.Stderr, "  Warning: podman command not found\n")
		return ""
	}

	// Check if Podman service is running
	if err := exec.Command("podman", "info").Run(); err != nil {
		fmt.Fprintf(os.Stderr, "  Warning: Podman service is not running: %v\n", err)
		return ""
	}

	var socketPath string

	// OS-specific socket detection
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		// On macOS/Windows, try to get the socket from podman machine inspect
		machineName := os.Getenv("PODMAN_MACHINE")
		if machineName == "" {
			machineName = "podman-machine-default"
		}

		// Try podman machine inspect
		inspectCmd := exec.Command("podman", "machine", "inspect", machineName, "--format", "{{.ConnectionInfo.PodmanSocket.Path}}")
		if output, err := inspectCmd.Output(); err == nil {
			socketPath = strings.TrimSpace(string(output))
		}

		// fallback: use podman info
		if socketPath == "" {
			infoCmd := exec.Command("podman", "info", "-f", "{{.Host.RemoteSocket.Path}}")
			if output, err := infoCmd.Output(); err == nil {
				socketPath = strings.TrimSpace(string(output))
			}
		}
	} else {
		// Linux: directly use podman info
		infoCmd := exec.Command("podman", "info", "-f", "{{.Host.RemoteSocket.Path}}")
		output, err := infoCmd.Output()
		if err != nil {
			fmt.Fprintf(os.Stderr, "  Warning: podman info failed: %v\n", err)
			return ""
		}
		socketPath = strings.TrimSpace(string(output))
	}

	if socketPath == "" {
		fmt.Fprintf(os.Stderr, "  Warning: Could not determine Podman socket path\n")
		return ""
	}

	// Check if it already has unix:// prefix
	if strings.HasPrefix(socketPath, "unix://") {
		return socketPath
	}

	// Add unix:// prefix if needed
	return "unix://" + socketPath
}

// getEnvPath converts the value returned from getEnv to an absolute path.
// See getEnv docs for details.
func getEnvPath(env, deprecated, dflt string) (val string) {
	val, _ = getEnv(env, deprecated, dflt)
	if !filepath.IsAbs(val) { // convert to abs
		var err error
		if val, err = filepath.Abs(val); err != nil {
			panic(fmt.Sprintf("error converting path to absolute. %v", err))
		}
	}
	return
}

// getEnvPath converts the value returned from getEnv into a string slice.
func getEnvList(env, deprecated, dflt string) (vals []string) {
	val, _ := getEnv(env, deprecated, dflt)
	return fromCSV(val)
}

// getEnvBool converts the value returned from getEnv into a boolean.
func getEnvBool(env, deprecated string, dfltBool bool) bool {
	dflt := fmt.Sprintf("%t", dfltBool)
	raw, _ := getEnv(env, deprecated, dflt)
	val, err := strconv.ParseBool(raw)
	if err != nil {
		panic(fmt.Sprintf("value for %v %v expected to be boolean. %v", env, deprecated, err))
	}
	return val
}

// getEnv gets the value of the given environment variable, or the default.
// If the optional deprecated environment variable name is passed, it will be used
// as a fallback with a warning about its deprecation status being printed.
// set reports whether either variable carried a value, letting a caller
// distinguish an explicitly set variable from the default filling in.
func getEnv(env, deprecated, dflt string) (val string, set bool) {
	// First check deprecated if provided
	if deprecated != "" {
		if v := os.Getenv(deprecated); v != "" {
			fmt.Fprintf(os.Stderr, "warning:  the env var %v is deprecated and support will be removed in a future release.   please use %v.", deprecated, env)
			val, set = v, true
		}
	}
	// Current env takes precedence
	if v := os.Getenv(env); v != "" {
		val, set = v, true
	}
	// Default
	if val == "" {
		val = dflt
	}
	return
}

// printVersion of func which is being used, taking into account if
// we're running as a plugin.
func printVersion() {
	args := []string{"version", "--verbose"}
	bin := Bin
	if Plugin != "" {
		args = append([]string{Plugin}, args...)
	}
	os.Setenv("GOCOVERDIR", Gocoverdir)
	cmd := exec.Command(bin, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		os.Exit(1)
	}
}

func fromCSV(s string) (result []string) {
	result = []string{}
	ss := strings.Split(s, ",")
	for _, s := range ss {
		result = append(result, strings.TrimSpace(s))
	}
	return
}

func toCSV(ss []string) string {
	return strings.Join(ss, ",")
}

// chooseOpenAddress for use with things like running local functions.
// Always uses the loopback interface; OS-chosen port.
func chooseOpenAddress(t *testing.T) (address string, err error) {
	t.Helper()
	var l net.Listener
	if l, err = net.Listen("tcp", "127.0.0.1:"); err != nil {
		return "", fmt.Errorf("cannot bind tcp: %w", err)
	}
	defer l.Close()
	return l.Addr().String(), nil
}

// parseRunJSON runs the command and extracts the function address from JSON output.
// We scan line-by-line because container builders (s2i/pack) may print build logs
// to stdout before the JSON, so we need to skip those lines to find valid JSON.
func parseRunJSON(t *testing.T, cmd *exec.Cmd) string {
	t.Helper()

	stdoutReader, stdoutWriter := io.Pipe()
	stderr := &bytes.Buffer{}
	cmd.Stdout = stdoutWriter
	cmd.Stderr = stderr

	type runOutput struct {
		Address string `json:"address"`
		Host    string `json:"host"`
		Port    string `json:"port"`
	}

	addressChan := make(chan string, 1)
	errChan := make(chan error, 1)

	// Must spawn reader before starting the command, otherwise we may miss output
	go func() {
		scanner := bufio.NewScanner(stdoutReader)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(strings.TrimSpace(line), "{") {
				var result runOutput
				if err := json.Unmarshal([]byte(line), &result); err == nil && result.Address != "" {
					addressChan <- result.Address
					io.Copy(io.Discard, stdoutReader) // Prevent command from blocking on full pipe
					return
				}
			}
		}
		if err := scanner.Err(); err != nil {
			errChan <- fmt.Errorf("error reading stdout: %w", err)
		} else {
			errChan <- fmt.Errorf("no JSON output found in stdout")
		}
	}()

	// Start the command
	if err := cmd.Start(); err != nil {
		t.Fatalf("failed to start command: %v", err)
	}

	var address string
	select {
	case address = <-addressChan:
		t.Logf("Function running on %s (from JSON output)", address)
	case err := <-errChan:
		t.Fatalf("JSON parsing error: %v\nstderr: %s", err, stderr.String())
	case <-time.After(5 * time.Minute):
		t.Fatalf("timeout waiting for func run JSON output. stderr: %s", stderr.String())
	}

	t.Cleanup(func() { stdoutWriter.Close() })
	return address
}

// functionURL returns the route of the named deployed function as reported
// by `func describe`. Each deployer reports its own: the Knative Service URL,
// the Route host when exposed, or the cluster-local Service URL
// (http://{name}.{namespace}.svc) otherwise. Reach it with httpClient, which
// can dial a cluster-local URL from outside the cluster.
//
// Describe only locates the function; a test still proves the deploy by the
// function's response.
func functionURL(t *testing.T, name string) string {
	t.Helper()
	cmd := newCmd(t, "describe", name, "--namespace", Namespace, "--output=json")
	out := bytes.Buffer{}
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("describe of %q failed, so its route is unknown: %v", name, err)
	}
	var instance fn.Instance
	if err := json.Unmarshal(out.Bytes(), &instance); err != nil {
		t.Fatalf("error unmarshaling describe output of %q: %v\n%s", name, err, out.String())
	}
	if instance.Route == "" {
		t.Fatalf("describe of %q returned no route:\n%s", name, out.String())
	}
	return instance.Route
}

// httpClients needs a mutex if these tests are ever run in parallel.
var httpClients = map[*testing.T]*http.Client{}

// httpClient returns the test's HTTP client for reaching functions. It dials
// normally and falls back to an in-cluster dialer pod when the host does not
// resolve, which is how a cluster-local route is reached from the test
// runner. The pod starts on the first fallback only, so a test whose routes
// all resolve never creates one. One client per test, closed at its end, so
// a dialer that failed to start affects that test only.
func httpClient(t *testing.T) *http.Client {
	t.Helper()
	if c, ok := httpClients[t]; ok {
		return c
	}
	// Start the dialer pod in the suite's namespace, where the functions are,
	// not in the kubeconfig's current one.
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(),
		&clientcmd.ConfigOverrides{Context: clientcmdapi.Context{Namespace: Namespace}})
	rt := fnhttp.NewRoundTripper(fnhttp.WithInClusterDialer(k8s.NewLazyInitInClusterDialer(cc)))
	// Bound each request so one that never gets an answer fails and waitFor
	// can retry. The first fallback request also starts the dialer pod, which
	// gives up after a minute, and a failed start stays failed for the test,
	// so the timeout is not shorter than that minute.
	c := &http.Client{Transport: rt, Timeout: time.Minute}
	httpClients[t] = c
	t.Cleanup(func() {
		delete(httpClients, t)
		if err := rt.Close(); err != nil {
			t.Logf("error closing in-cluster dialer: %v", err)
		}
	})
	return c
}
