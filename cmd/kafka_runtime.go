package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
	"knative.dev/func-adapter-kafka/kafka"

	fn "knative.dev/func/pkg/functions"
)

const (
	// kafkaRuntimeCmdName is the hidden command that runs the Kafka runtime.
	kafkaRuntimeCmdName = "kafka-runtime"

	// kafkaRuntimeBinaryEnv names a Kafka runtime executable (an fkafka-runtime
	// build of knative.dev/func-adapter-kafka) for `func run` to start instead
	// of the runtime built into func, for example to try a local build of it.
	kafkaRuntimeBinaryEnv = "FUNC_KAFKA_RUNTIME_BINARY"

	// Defaults of the fkafka-runtime command, for a runtime started by hand.
	// `func run` always sets both.
	kafkaRuntimeDefaultTarget = "http://127.0.0.1:8080/"
	kafkaRuntimeDefaultListen = "[::]:8081"
)

// NewKafkaRuntimeCmd returns the hidden command running the Kafka runtime
// (knative.dev/func-adapter-kafka) built into func. `func run` starts it as a
// child process next to a function consuming from run.kafka: the local
// counterpart of the sidecar injected on the cluster, which runs the same
// program from the version of the module func requires. Like the sidecar, it is
// configured by environment variables only, and handles SIGINT and SIGTERM
// itself.
func NewKafkaRuntimeCmd() *cobra.Command {
	return &cobra.Command{
		Use:    kafkaRuntimeCmdName,
		Short:  "Run the Kafka runtime for a function consuming from Kafka (started by func run)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runKafkaRuntime()
		},
	}
}

// runKafkaRuntime runs the Kafka runtime as its own fkafka-runtime command does
// until it is stopped by a signal or fails.
func runKafkaRuntime() error {
	if os.Getenv("LISTEN_ADDRESS") == "" {
		if err := os.Setenv("LISTEN_ADDRESS", kafkaRuntimeDefaultListen); err != nil {
			return err
		}
	}
	target := strings.TrimSpace(os.Getenv("FUNCTION_TARGET"))
	if target == "" {
		target = kafkaRuntimeDefaultTarget
	}
	svc, err := kafka.New(target)
	if err != nil {
		return err
	}
	// The runtime stops on SIGINT and SIGTERM by itself, so it is not tied to
	// the command's context, which the first signal cancels. Leave those
	// signals to the runtime alone: func's main (and kn's) exits on a second
	// one, and Ctrl-C delivers two, one from the terminal and one from func run
	// stopping the runtime, which would cut its shutdown short (the final
	// offset commit and leaving the consumer group).
	signal.Reset(os.Interrupt, syscall.SIGTERM)

	ctx := context.Background()
	if os.Getenv(fn.KafkaRuntimeStopOnStdinEOFEnv) != "" {
		// func run holds the other end of stdin, which closes however func run
		// exits, even killed outright: stop then rather than keep consuming
		// unseen. Its output pipes are gone by then too, and writing to them
		// must not kill the runtime (SIGPIPE) before it has committed its
		// offsets and left its consumer group.
		signal.Ignore(syscall.SIGPIPE)
		ctx = canceledOnEOF(os.Stdin)
	}
	return svc.Start(ctx)
}

// canceledOnEOF returns a context canceled once reading r ends, at EOF or on
// an error.
func canceledOnEOF(r io.Reader) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_, _ = io.Copy(io.Discard, r)
		cancel()
	}()
	return ctx
}

// kafkaRuntimeCommand returns the command line `func run` starts the Kafka
// runtime with: this executable running the hidden command of root, unless
// FUNC_KAFKA_RUNTIME_BINARY names an executable to run instead. root's Use is
// its full invocation, "func" or, inlined into kn, "kn func", whose words after
// the executable lead to the hidden command (cobra's command path keeps only
// the first word of a root's Use).
func kafkaRuntimeCommand(root *cobra.Command) ([]string, error) {
	if bin := os.Getenv(kafkaRuntimeBinaryEnv); bin != "" {
		return []string{bin}, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locating the func executable to run the Kafka runtime: %w", err)
	}
	command := []string{exe}
	if words := strings.Fields(root.Use); len(words) > 1 {
		command = append(command, words[1:]...)
	}
	return append(command, kafkaRuntimeCmdName), nil
}
