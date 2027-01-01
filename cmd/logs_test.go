package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"knative.dev/func/pkg/deployers"
	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/k8s"
	"knative.dev/func/pkg/mock"
	. "knative.dev/func/pkg/testing"
)

// TestLogs_CommandStructure ensures the logs command is properly structured
func TestLogs_CommandStructure(t *testing.T) {
	describer := mock.NewDescriber()
	root := NewRootCmd(RootCommandConfig{
		Name:      "func",
		NewClient: NewTestClient(fn.WithDescribers(describer)),
	})

	logsCmd, _, err := root.Find([]string{"logs"})
	if err != nil {
		t.Fatal(err)
	}

	if logsCmd == nil {
		t.Fatal("logs command not found")
	}

	if logsCmd.Use != "logs [name]" {
		t.Errorf("expected Use to be 'logs [name]', got '%s'", logsCmd.Use)
	}

	// Check that required flags exist
	flags := []string{"name", "namespace", "path", "since", "tail", "follow", "container", "verbose"}
	for _, flag := range flags {
		if logsCmd.Flags().Lookup(flag) == nil {
			t.Errorf("expected flag '%s' to exist", flag)
		}
	}
}

// TestLogs_NameAndPath ensures a function is not chosen both by name and by
// path, which can name two different functions.
func TestLogs_NameAndPath(t *testing.T) {
	_ = FromTempDirectory(t)

	gathered := false
	cmd := newTestLogsCmd(deployedDescriber(deployers.Default), func(_ context.Context, _ k8s.PodLogsOptions, _ io.Writer) error {
		gathered = true
		return nil
	}, &bytes.Buffer{}, &bytes.Buffer{})
	cmd.SetArgs([]string{"--name", "myfunc", "--path", "."})

	if err := cmd.Execute(); !errors.Is(err, ErrNameAndPathConflict) {
		t.Errorf("expected ErrNameAndPathConflict, got %v", err)
	}
	if gathered {
		t.Error("expected no logs to be gathered")
	}
}

// TestLogs_SuggestFor ensures the command has proper suggestions
func TestLogs_SuggestFor(t *testing.T) {
	describer := mock.NewDescriber()
	root := NewRootCmd(RootCommandConfig{
		Name:      "func",
		NewClient: NewTestClient(fn.WithDescribers(describer)),
	})

	logsCmd, _, err := root.Find([]string{"logs"})
	if err != nil {
		t.Fatal(err)
	}

	expectedSuggestions := []string{"log", "tail"}
	for _, suggestion := range expectedSuggestions {
		found := false
		for _, s := range logsCmd.SuggestFor {
			if s == suggestion {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected suggestion '%s' not found", suggestion)
		}
	}
}

// deployedDescriber returns a describer which reports a function deployed with
// the given deployer.
func deployedDescriber(deployer string) *mock.Describer {
	describer := mock.NewDescriber()
	describer.DescribeFn = func(_ context.Context, name, _ string) (fn.Instance, error) {
		return fn.Instance{
			Name:      name,
			Namespace: "default",
			// That of the latest revision, as the Knative describer reports it.
			Image:    "example.com/myfunc@sha256:" + strings.Repeat("a", 64),
			Deployer: deployer,
		}, nil
	}
	return describer
}

// int64Ptr returns a pointer to the given value.
func int64Ptr(i int64) *int64 { return &i }

// newTestLogsCmd returns a logs command which finds functions with the given
// describer and reads their logs with gather, rather than from a cluster.
func newTestLogsCmd(describer *mock.Describer, gather logGatherer, out, errOut io.Writer) *cobra.Command {
	cmd := newLogsCmd(NewTestClient(fn.WithDescribers(describer)), gather)
	cmd.SetOut(out)
	cmd.SetErr(errOut)
	return cmd
}

// recordingDescriber returns a mock describer which reports a function deployed
// with the given deployer, in the namespace it is asked to look in, and which
// records the name and namespace it is asked about.  The command works these
// out from its flags only when it runs, so they are written through the given
// pointers during Execute, for the test to read afterwards.
func recordingDescriber(deployer string, name, namespace *string) *mock.Describer {
	describer := mock.NewDescriber()
	describer.DescribeFn = func(_ context.Context, n, ns string) (fn.Instance, error) {
		*name, *namespace = n, ns
		return fn.Instance{Name: n, Namespace: ns, Deployer: deployer}, nil
	}
	return describer
}

// initFunction writes a function named myfunc to root.
func initFunction(t *testing.T, root string) fn.Function {
	t.Helper()
	f, err := fn.New().Init(fn.Function{Name: "myfunc", Runtime: "go", Registry: TestRegistry, Root: root})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// TestLogs_DefaultSnapshot ensures that, absent --follow, logs are written and
// the command completes without gathering logs in follow mode and without
// writing interactive chrome to stdout.
func TestLogs_DefaultSnapshot(t *testing.T) {
	_ = FromTempDirectory(t)

	var opts k8s.PodLogsOptions
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	cmd := newTestLogsCmd(deployedDescriber(deployers.Default), func(ctx context.Context, o k8s.PodLogsOptions, out io.Writer) error {
		opts = o
		if o.Follow { // would block indefinitely in the real implementation
			<-ctx.Done()
			return ctx.Err()
		}
		_, err := out.Write([]byte("log line\n"))
		return err
	}, stdout, stderr)
	cmd.SetArgs([]string{"--name", "myfunc"})

	errCh := make(chan error, 1)
	go func() { errCh <- cmd.Execute() }()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("'logs' did not complete without --follow")
	}

	if opts.Follow {
		t.Error("expected logs to be gathered in snapshot mode")
	}
	if stdout.String() != "log line\n" {
		t.Errorf("expected stdout to contain log content only, got %q", stdout.String())
	}
	if stderr.String() != "" {
		t.Errorf("expected no output on stderr, got %q", stderr.String())
	}
}

// TestLogs_Follow ensures that --follow gathers logs in follow mode until the
// context is cancelled, and that the interactive banner is written to stderr.
func TestLogs_Follow(t *testing.T) {
	_ = FromTempDirectory(t)

	var opts k8s.PodLogsOptions
	started := make(chan struct{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	cmd := newTestLogsCmd(deployedDescriber(deployers.Default), func(ctx context.Context, o k8s.PodLogsOptions, out io.Writer) error {
		opts = o
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}, stdout, stderr)
	cmd.SetArgs([]string{"--name", "myfunc", "--follow"})

	errCh := make(chan error, 1)
	go func() { errCh <- cmd.ExecuteContext(ctx) }()

	select {
	case <-started:
	case err := <-errCh:
		t.Fatalf("'logs --follow' returned before streaming: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("'logs --follow' did not begin streaming")
	}

	cancel()

	select {
	case err := <-errCh:
		if err != nil { // a cancelled stream is not an error
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("'logs --follow' did not stop when cancelled")
	}

	if !opts.Follow {
		t.Error("expected logs to be gathered in follow mode")
	}
	if !strings.Contains(stderr.String(), "Press Ctrl+C to stop.") {
		t.Errorf("expected the interactive banner on stderr, got %q", stderr.String())
	}
}

// TestLogs_Window ensures --since and --tail are passed through, and that the
// window defaults do not truncate a snapshot: a default window would hide the
// logs of a function idle for longer than it, and would silently cut --tail
// short.  Following keeps its historical minute of context instead.
func TestLogs_Window(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantTail   *int64
		wantWindow time.Duration // zero means all available logs
	}{
		{name: "snapshot defaults to all logs", args: []string{}},
		{name: "snapshot honors since", args: []string{"--since", "5m"}, wantWindow: 5 * time.Minute},
		{name: "snapshot tail is not truncated", args: []string{"--tail", "20"}, wantTail: int64Ptr(20)},
		{name: "since and tail combine", args: []string{"--since", "5m", "--tail", "20"}, wantTail: int64Ptr(20), wantWindow: 5 * time.Minute},
		{name: "follow defaults to the last minute", args: []string{"-f"}, wantWindow: time.Minute},
		{name: "follow with tail is not truncated", args: []string{"-f", "--tail", "20"}, wantTail: int64Ptr(20)},
		{name: "follow honors since", args: []string{"-f", "--since", "5m"}, wantWindow: 5 * time.Minute},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_ = FromTempDirectory(t)

			var opts k8s.PodLogsOptions
			cmd := newTestLogsCmd(deployedDescriber(deployers.Default), func(_ context.Context, o k8s.PodLogsOptions, _ io.Writer) error {
				opts = o
				return nil
			}, &bytes.Buffer{}, &bytes.Buffer{})
			cmd.SetArgs(append([]string{"--name", "myfunc"}, tt.args...))
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}

			if tt.wantTail == nil && opts.TailLines != nil {
				t.Errorf("expected unlimited lines, got %v", *opts.TailLines)
			}
			if tt.wantTail != nil && (opts.TailLines == nil || *opts.TailLines != *tt.wantTail) {
				t.Errorf("expected tail %v, got %v", *tt.wantTail, opts.TailLines)
			}
			if tt.wantWindow == 0 {
				if opts.Since != nil {
					t.Errorf("expected all available logs, got those since %v", *opts.Since)
				}
				return
			}
			if opts.Since == nil {
				t.Fatalf("expected logs since ~%v ago, got all available logs", tt.wantWindow)
			}
			if window := time.Since(*opts.Since); window < tt.wantWindow || window > tt.wantWindow+time.Minute {
				t.Errorf("expected logs since ~%v ago, got %v", tt.wantWindow, window)
			}
		})
	}
}

// TestLogs_NoPods ensures that a function with no pods to read logs from - the
// normal state of a Knative service which has scaled to zero - is reported on
// stderr rather than being indistinguishable from a function logging nothing.
func TestLogs_NoPods(t *testing.T) {
	_ = FromTempDirectory(t)

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	cmd := newTestLogsCmd(deployedDescriber(deployers.Default), func(_ context.Context, _ k8s.PodLogsOptions, _ io.Writer) error {
		return k8s.ErrNoMatchingPods
	}, stdout, stderr)
	cmd.SetArgs([]string{"--name", "myfunc"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("an idle function is not a failure: %v", err)
	}
	if stdout.Len() != 0 {
		t.Errorf("expected no output on stdout, got %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "scaled to zero") {
		t.Errorf("expected the absence of pods to be explained, got %q", stderr.String())
	}
}

// TestLogs_PartialLogs ensures that logs gathered from some pods are kept, and
// the command still succeeds, when another pod's logs could not be read.
func TestLogs_PartialLogs(t *testing.T) {
	_ = FromTempDirectory(t)

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	cmd := newTestLogsCmd(deployedDescriber(deployers.Default), func(_ context.Context, _ k8s.PodLogsOptions, out io.Writer) error {
		_, _ = out.Write([]byte("log line\n"))
		return &k8s.PartialLogsError{Err: errors.New("pod is terminating")}
	}, stdout, stderr)
	cmd.SetArgs([]string{"--name", "myfunc"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("expected partially gathered logs to succeed: %v", err)
	}
	if stdout.String() != "log line\n" {
		t.Errorf("expected the gathered logs to be kept, got %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "pod is terminating") {
		t.Errorf("expected a warning on stderr, got %q", stderr.String())
	}
}

// TestLogs_Failure ensures a hard failure to gather logs is a non-zero exit.
func TestLogs_Failure(t *testing.T) {
	_ = FromTempDirectory(t)

	cmd := newTestLogsCmd(deployedDescriber(deployers.Default), func(_ context.Context, _ k8s.PodLogsOptions, _ io.Writer) error {
		return errors.New("forbidden")
	}, &bytes.Buffer{}, &bytes.Buffer{})
	cmd.SetArgs([]string{"--name", "myfunc"})

	if err := cmd.Execute(); err == nil {
		t.Error("expected a failure to gather logs to be an error")
	}
}

// TestLogs_ImageNotFiltered ensures the logs of all of a function's pods are
// gathered.  The image of the described instance is that of the latest
// revision, so filtering on it would drop the logs of the pods actually
// serving traffic during a rollout.
func TestLogs_ImageNotFiltered(t *testing.T) {
	_ = FromTempDirectory(t)

	var opts k8s.PodLogsOptions
	cmd := newTestLogsCmd(deployedDescriber(deployers.Default), func(_ context.Context, o k8s.PodLogsOptions, _ io.Writer) error {
		opts = o
		return nil
	}, &bytes.Buffer{}, &bytes.Buffer{})
	cmd.SetArgs([]string{"--name", "myfunc"})

	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if opts.Image != "" {
		t.Errorf("expected pods to not be filtered by image, got %q", opts.Image)
	}
}

// TestLogs_FollowEnv ensures following can be enabled by environment, which is
// how a user for whom the previous always-follow default was the right one can
// restore it.
func TestLogs_FollowEnv(t *testing.T) {
	_ = FromTempDirectory(t)
	t.Setenv("FUNC_FOLLOW", "true")

	var opts k8s.PodLogsOptions
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cmd := newTestLogsCmd(deployedDescriber(deployers.Default), func(ctx context.Context, o k8s.PodLogsOptions, _ io.Writer) error {
		opts = o
		cancel()
		return ctx.Err()
	}, &bytes.Buffer{}, &bytes.Buffer{})
	cmd.SetArgs([]string{"--name", "myfunc"})

	if err := cmd.ExecuteContext(ctx); err != nil {
		t.Fatal(err)
	}
	if !opts.Follow {
		t.Error("expected FUNC_FOLLOW to enable following")
	}
}

// TestLogs_Deployers ensures the logs of the function's own container are
// gathered from the pods of the function, whichever deployer created them.
// Knative labels the pods of a service with its name; the raw deployer, and the
// keda deployer which deploys through it, label them with the function's name.
func TestLogs_Deployers(t *testing.T) {
	knativePods := "serving.knative.dev/service=myfunc"
	functionPods := "boson.dev/function=true,function.knative.dev/name=myfunc"
	wantSelectors := map[string]string{
		deployers.Knative:    knativePods,
		deployers.Kubernetes: functionPods,
		deployers.Keda:       functionPods,
	}

	for _, deployer := range []string{deployers.Knative, deployers.Kubernetes, deployers.Keda} {
		want := wantSelectors[deployer]
		t.Run(deployer, func(t *testing.T) {
			_ = FromTempDirectory(t)

			var opts k8s.PodLogsOptions
			stdout := &bytes.Buffer{}
			cmd := newTestLogsCmd(deployedDescriber(deployer), func(_ context.Context, o k8s.PodLogsOptions, out io.Writer) error {
				opts = o
				_, err := out.Write([]byte("log line\n"))
				return err
			}, stdout, &bytes.Buffer{})
			cmd.SetArgs([]string{"--name", "myfunc"})

			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if opts.LabelSelector != want {
				t.Errorf("expected selector %q, got %q", want, opts.LabelSelector)
			}
			if opts.Namespace != "default" {
				t.Errorf("expected namespace %q, got %q", "default", opts.Namespace)
			}
			if opts.Container != "user-container" {
				t.Errorf("expected the logs of user-container, got those of %q", opts.Container)
			}
			if stdout.String() != "log line\n" {
				t.Errorf("expected the gathered logs on stdout, got %q", stdout.String())
			}
		})
	}
}

// TestLogs_Sidecar ensures --container gathers the logs of a sidecar rather
// than those of the function, such as those of the Kafka runtime which runs
// beside a function consuming from Kafka.
func TestLogs_Sidecar(t *testing.T) {
	_ = FromTempDirectory(t)

	var opts k8s.PodLogsOptions
	cmd := newTestLogsCmd(deployedDescriber(deployers.Keda), func(_ context.Context, o k8s.PodLogsOptions, _ io.Writer) error {
		opts = o
		return nil
	}, &bytes.Buffer{}, &bytes.Buffer{})
	cmd.SetArgs([]string{"--name", "myfunc", "--container", "kafka-runtime"})

	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if opts.Container != "kafka-runtime" {
		t.Errorf("expected the logs of kafka-runtime, got those of %q", opts.Container)
	}
	want := "boson.dev/function=true,function.knative.dev/name=myfunc"
	if opts.LabelSelector != want {
		t.Errorf("expected selector %q, got %q", want, opts.LabelSelector)
	}
}

// TestLogs_ContainerEnv ensures the container can be chosen by environment,
// and that --container overrides it, as the MCP logs tool relies on.
func TestLogs_ContainerEnv(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "env", args: []string{"--name", "myfunc"}, want: "kafka-runtime"},
		{name: "flag over env", args: []string{"--name", "myfunc", "--container", "user-container"}, want: "user-container"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_ = FromTempDirectory(t)
			t.Setenv("FUNC_CONTAINER", "kafka-runtime")

			var opts k8s.PodLogsOptions
			cmd := newTestLogsCmd(deployedDescriber(deployers.Keda), func(_ context.Context, o k8s.PodLogsOptions, _ io.Writer) error {
				opts = o
				return nil
			}, &bytes.Buffer{}, &bytes.Buffer{})
			cmd.SetArgs(tt.args)

			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if opts.Container != tt.want {
				t.Errorf("expected container %q, got %q", tt.want, opts.Container)
			}
		})
	}
}

// TestLogs_UnknownDeployer ensures the logs of a function deployed by a
// deployer the command does not know, or none, are refused rather than
// gathered with a selector which matches none of its pods.
func TestLogs_UnknownDeployer(t *testing.T) {
	tests := []struct {
		deployer string
		want     string
	}{
		{deployer: "unknown", want: `does not support the "unknown" deployer`},
		{deployer: "", want: `cannot tell which deployer deployed "myfunc"`},
	}

	for _, tt := range tests {
		t.Run(tt.deployer, func(t *testing.T) {
			_ = FromTempDirectory(t)

			gathered := false
			cmd := newTestLogsCmd(deployedDescriber(tt.deployer), func(_ context.Context, _ k8s.PodLogsOptions, _ io.Writer) error {
				gathered = true
				return nil
			}, &bytes.Buffer{}, &bytes.Buffer{})
			cmd.SetArgs([]string{"--name", "myfunc"})

			if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("expected the error to say %q, got %v", tt.want, err)
			}
			if gathered {
				t.Error("expected no logs to be gathered")
			}
		})
	}
}

// TestLogs_Namespace ensures a function given by --name is looked for, and its
// logs gathered, in the namespace given by --namespace.
func TestLogs_Namespace(t *testing.T) {
	_ = FromTempDirectory(t)

	var name, namespace string
	var opts k8s.PodLogsOptions
	cmd := newTestLogsCmd(recordingDescriber(deployers.Default, &name, &namespace), func(_ context.Context, o k8s.PodLogsOptions, _ io.Writer) error {
		opts = o
		return nil
	}, &bytes.Buffer{}, &bytes.Buffer{})
	cmd.SetArgs([]string{"--name", "myfunc", "--namespace", "other"})

	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if name != "myfunc" || namespace != "other" {
		t.Errorf("expected myfunc to be looked for in other, got %q in %q", name, namespace)
	}
	if opts.Namespace != "other" {
		t.Errorf("expected the logs of pods in other, got those in %q", opts.Namespace)
	}
}

// TestLogs_NameArgument ensures a function named by an argument is chosen over
// both the function in the current directory and $FUNC_NAME.
func TestLogs_NameArgument(t *testing.T) {
	_ = initFunction(t, FromTempDirectory(t))
	t.Setenv("FUNC_NAME", "fromenv")

	var name, namespace string
	var opts k8s.PodLogsOptions
	cmd := newTestLogsCmd(recordingDescriber(deployers.Knative, &name, &namespace), func(_ context.Context, o k8s.PodLogsOptions, _ io.Writer) error {
		opts = o
		return nil
	}, &bytes.Buffer{}, &bytes.Buffer{})
	cmd.SetArgs([]string{"other", "--namespace", "ns"})

	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if name != "other" || namespace != "ns" {
		t.Errorf("expected other to be looked for in ns, got %q in %q", name, namespace)
	}
	if want := "serving.knative.dev/service=other"; opts.LabelSelector != want {
		t.Errorf("expected selector %q, got %q", want, opts.LabelSelector)
	}
}

// TestLogs_InvalidNameArgument ensures arguments which do not name exactly one
// function are refused, rather than falling back to the function in the
// current directory.
func TestLogs_InvalidNameArgument(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"two names", []string{"one", "two"}, "accepts at most 1 arg(s)"},
		{"argument and --name", []string{"one", "--name", "two"}, "both as an argument and with --name"},
		{"argument and --path", []string{"one", "--path", "."}, ErrNameAndPathConflict.Error()},
		{"empty", []string{""}, "Function name ''"},
		{"invalid", []string{"Not_Valid"}, "Function name 'Not_Valid'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_ = initFunction(t, FromTempDirectory(t))

			describer := mock.NewDescriber()
			cmd := newTestLogsCmd(describer, func(_ context.Context, _ k8s.PodLogsOptions, _ io.Writer) error {
				return nil
			}, &bytes.Buffer{}, &bytes.Buffer{})
			cmd.SetArgs(tt.args)

			if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("expected error containing %q, got %v", tt.wantErr, err)
			}
			if describer.DescribeInvoked {
				t.Error("expected the cluster not to be asked")
			}
		})
	}
}

// TestLogs_Path ensures the function in a directory is looked for by its name
// where it was last deployed, and that its pods are chosen by the deployer the
// cluster reports.
func TestLogs_Path(t *testing.T) {
	f := initFunction(t, FromTempDirectory(t))
	f.Deploy.Namespace = "deployed"
	if err := f.Write(); err != nil {
		t.Fatal(err)
	}

	var name, namespace string
	var opts k8s.PodLogsOptions
	cmd := newTestLogsCmd(recordingDescriber(deployers.Kubernetes, &name, &namespace), func(_ context.Context, o k8s.PodLogsOptions, _ io.Writer) error {
		opts = o
		return nil
	}, &bytes.Buffer{}, &bytes.Buffer{})
	cmd.SetArgs([]string{})

	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if name != "myfunc" || namespace != "deployed" {
		t.Errorf("expected myfunc to be looked for in deployed, got %q in %q", name, namespace)
	}
	if opts.Namespace != "deployed" {
		t.Errorf("expected the logs of pods in deployed, got those in %q", opts.Namespace)
	}
	if want := "boson.dev/function=true,function.knative.dev/name=myfunc"; opts.LabelSelector != want {
		t.Errorf("expected selector %q, got %q", want, opts.LabelSelector)
	}
}

// TestLogs_NamespaceWithoutName ensures --namespace without --name is refused,
// as describe and delete refuse it: the function in a directory is looked for
// where it was last deployed, whatever --namespace says.
func TestLogs_NamespaceWithoutName(t *testing.T) {
	_ = initFunction(t, FromTempDirectory(t))

	describer := mock.NewDescriber()
	gathered := false
	cmd := newTestLogsCmd(describer, func(_ context.Context, _ k8s.PodLogsOptions, _ io.Writer) error {
		gathered = true
		return nil
	}, &bytes.Buffer{}, &bytes.Buffer{})
	cmd.SetArgs([]string{"--namespace", "other"})

	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "must also specify a name") {
		t.Errorf("expected --namespace without --name to be refused, got %v", err)
	}
	if describer.DescribeInvoked || gathered {
		t.Error("expected the cluster not to be asked")
	}
}

// TestLogs_NotInitialized ensures a directory which holds no function is
// reported as such, without asking the cluster about it.
func TestLogs_NotInitialized(t *testing.T) {
	_ = FromTempDirectory(t)

	describer := mock.NewDescriber()
	gathered := false
	cmd := newTestLogsCmd(describer, func(_ context.Context, _ k8s.PodLogsOptions, _ io.Writer) error {
		gathered = true
		return nil
	}, &bytes.Buffer{}, &bytes.Buffer{})
	cmd.SetArgs([]string{})

	var notInitialized *ErrNotInitialized
	if err := cmd.Execute(); !errors.As(err, &notInitialized) {
		t.Errorf("expected ErrNotInitialized, got %v", err)
	}
	if describer.DescribeInvoked {
		t.Error("expected the cluster not to be asked about the function")
	}
	if gathered {
		t.Error("expected no logs to be gathered")
	}
}

// TestLogs_DescribeFailure ensures a function the cluster cannot describe,
// such as one which is not deployed, is an error, and that no logs are
// gathered.
func TestLogs_DescribeFailure(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "by name", args: []string{"--name", "myfunc"}},
		{name: "by path", args: []string{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := initFunction(t, FromTempDirectory(t))
			f.Deploy.Namespace = "default" // deployed, but missing from the cluster
			if err := f.Write(); err != nil {
				t.Fatal(err)
			}

			describer := mock.NewDescriber()
			describer.DescribeFn = func(context.Context, string, string) (fn.Instance, error) {
				return fn.Instance{}, errors.New("not found")
			}
			gathered := false
			cmd := newTestLogsCmd(describer, func(_ context.Context, _ k8s.PodLogsOptions, _ io.Writer) error {
				gathered = true
				return nil
			}, &bytes.Buffer{}, &bytes.Buffer{})
			cmd.SetArgs(tt.args)

			if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "not found") {
				t.Errorf("expected the describe error, got %v", err)
			}
			if gathered {
				t.Error("expected no logs to be gathered")
			}
			if !describer.DescribeInvoked {
				t.Error("expected the describer to be invoked")
			}
		})
	}
}

// TestLogs_Undeployed ensures logs for a function which was never deployed
// report it as not deployed, without asking the describers.
func TestLogs_Undeployed(t *testing.T) {
	_ = initFunction(t, FromTempDirectory(t))

	describer := mock.NewDescriber()
	gathered := false
	cmd := newTestLogsCmd(describer, func(_ context.Context, _ k8s.PodLogsOptions, _ io.Writer) error {
		gathered = true
		return nil
	}, &bytes.Buffer{}, &bytes.Buffer{})
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	if !errors.Is(err, fn.ErrNotDeployed) {
		t.Fatalf("expected ErrNotDeployed, got %v", err)
	}
	if strings.Contains(err.Error(), "or not found") {
		t.Errorf("expected a plain not deployed error, got %v", err)
	}
	if describer.DescribeInvoked || gathered {
		t.Error("expected no describe and no logs for an undeployed function")
	}
}

// TestLogs_InvalidSince ensures a --since which is not a duration is refused
// before any logs are gathered.
func TestLogs_InvalidSince(t *testing.T) {
	_ = FromTempDirectory(t)

	gathered := false
	cmd := newTestLogsCmd(deployedDescriber(deployers.Default), func(_ context.Context, _ k8s.PodLogsOptions, _ io.Writer) error {
		gathered = true
		return nil
	}, &bytes.Buffer{}, &bytes.Buffer{})
	cmd.SetArgs([]string{"--name", "myfunc", "--since", "5 minutes"})

	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--since") {
		t.Errorf("expected the duration to be refused, got %v", err)
	}
	if gathered {
		t.Error("expected no logs to be gathered")
	}
}
