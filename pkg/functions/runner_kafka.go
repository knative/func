package functions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Local Kafka delivery
//
// When run.kafka is configured, `func run` starts the Kafka runtime (the same
// program injected as the sidecar on the cluster) as a child process next to
// the function. The runtime consumes records and POSTs each one as a CloudEvent
// to the function's local address, committing the offset only on a 2xx, so a
// function receives records locally the way it does deployed, and needs no
// Kafka code in any language. Its version is the one func requires in go.mod,
// which can be newer than the deployed sidecar's (see
// k8s.DefaultKafkaRuntimeImage). It is started from Client.Run, after the
// runner reports the function ready, so it serves every runner alike: the
// host runner's child process and the container runner's published port.

const (
	// kafkaRuntimeStopTimeout bounds how long a signaled Kafka runtime may take
	// to commit its final offsets and leave its consumer group before it is
	// killed. It aborts a delivery in flight at once (the record is not
	// committed, so it is redelivered), so only a slow broker takes long.
	kafkaRuntimeStopTimeout = 10 * time.Second

	// kafkaRuntimeReadyInterval is how often the runtime's readiness is polled.
	kafkaRuntimeReadyInterval = 500 * time.Millisecond

	// KafkaRuntimeStopOnStdinEOFEnv, set in the Kafka runtime's environment,
	// asks it to stop once its standard input reaches EOF: func's own runtime
	// (the hidden kafka-runtime command) does. Its stdin is a pipe func never
	// writes to, which the OS closes however func exits, so the runtime stops,
	// committing offsets and leaving its consumer group, even when func is
	// killed outright.
	KafkaRuntimeStopOnStdinEOFEnv = "FUNC_KAFKA_RUNTIME_STOP_ON_STDIN_EOF"

	// kafkaRuntimeLogPrefix marks the runtime's output in `func run` logs.
	kafkaRuntimeLogPrefix = "[kafka] "

	// kafkaRuntimeMaxLine caps a buffered, not yet newline-terminated line of
	// runtime output before it is written out regardless.
	kafkaRuntimeMaxLine = 64 * 1024
)

// kafkaConfigured reports whether run.kafka is complete enough to consume. It
// is the same condition under which the cluster deployers inject the sidecar.
func kafkaConfigured(k *KafkaConfig) bool {
	return k != nil && k.Brokers != "" && k.Topic != "" && k.ConsumerGroup != ""
}

// startKafkaRuntime starts the Kafka runtime for a function whose run.kafka is
// configured, delivering to the function running as job, with the given
// command (see WithKafkaRuntime), and waits for it to become ready: at most
// timeout for the function to answer and the runtime to become ready
// together. The runtime is ready once its consumer has joined the group, so an
// unreachable broker or bad credentials fail here rather than leaving a run
// that silently receives nothing. A topic that does not exist does not, where
// the broker creates topics automatically (Kafka's default): the consumer
// joins with the topic the broker has just created. Joining does not mean
// partitions were assigned: a consumer the group has no partition left for
// (another func run of the function, or a deployed replica, holding them all)
// is ready too, and receives nothing.
//
// Once started, the runtime is stopped with the job (before the function, so it
// stops consuming first), and an unexpected exit is reported on job.Errors like
// the function's own. When run.kafka is not configured this does nothing; when
// there is no command to start the runtime with, it warns and does nothing.
// run.kafka is expected to be valid (ValidateKafka): Client.Run validates it
// before starting the function.
func startKafkaRuntime(ctx context.Context, job *Job, timeout time.Duration, command []string) error {
	k := job.Function.Run.Kafka
	if !kafkaConfigured(k) {
		return nil
	}
	config, warnings, err := kafkaRuntimeEnv(resolveKafkaTLSPaths(k, job.Function.Root))
	if err != nil {
		return err
	}

	if len(command) == 0 {
		fmt.Fprintf(os.Stderr, "Warning: run.kafka is configured, but no Kafka runtime is set up for this run, so the function will not receive records from topic %q.\n", k.Topic)
		return nil
	}
	for _, w := range warnings {
		fmt.Fprintf(os.Stderr, "Warning: %s\n", w)
	}

	// A container runner reports the function started once its published port
	// accepts connections, which the container engine's port proxy does before
	// the function listens. The runtime only dials the target before
	// consuming, so wait until the function itself answers HTTP: a delivery
	// failing on every attempt of a finite run.kafka.delivery.retry is dropped.
	// This wait, and the one for the runtime below, end at once with the
	// function's error if the function exits meanwhile (a container crashing
	// as it starts, say), rather than at the start timeout.
	start := time.Now()
	deadline := start.Add(timeout)
	if err := waitForFunctionHTTP(ctx, job, timeout); err != nil {
		return err
	}
	functionTook := time.Since(start)

	// The runtime serves its health endpoints on a free loopback port of its
	// own, so it never collides with the function's.
	port, err := freeLoopbackPort()
	if err != nil {
		return fmt.Errorf("choosing a port for the Kafka runtime: %w", err)
	}
	listen := net.JoinHostPort(defaultRunHost, port)
	target := kafkaFunctionTarget(job.Host, job.Port)

	env := append(withoutKafkaRuntimeEnv(os.Environ()),
		"FUNCTION_TARGET="+target,
		"LISTEN_ADDRESS="+listen)
	env = append(env, config...)

	if job.verbose {
		fmt.Printf("Starting Kafka runtime %v: topic %q, group %q, brokers %v, delivering to %v (health %v)\n",
			strings.Join(command, " "), k.Topic, k.ConsumerGroup, k.Brokers, target, listen)
	}
	// A local run joins the consumer group a deployed function consumes as, by
	// default: say so before joining, as joining already moves partitions
	// from the group's other members to this run.
	fmt.Fprintf(os.Stderr, "Joining consumer group %q on Kafka topic %q: a function deployed with the same group shares its partitions and offsets with this run.\n", k.ConsumerGroup, k.Topic)
	rt, err := startKafkaRuntimeProcess(ctx, command, env)
	if err != nil {
		return err
	}
	if err = rt.waitReady(ctx, "http://"+listen+readinessEndpoint, time.Until(deadline), job.Errors, job.verbose); err != nil {
		rt.stop()
		if errors.Is(err, errKafkaRuntimeNotReady) {
			return kafkaRuntimeNotReadyError(timeout, functionTook)
		}
		return err
	}

	// Stop the runtime with the job, ahead of the function.
	stopFunction := job.onStop
	job.onStop = func() error {
		rt.stop()
		if stopFunction == nil {
			return nil
		}
		return stopFunction()
	}
	go rt.reportExit(ctx, job.Errors)
	return nil
}

// waitForFunctionHTTP waits up to timeout for the function running as job to
// answer an HTTP request on its readiness endpoint with anything but 503
// Service Unavailable, which a function answers while it is not ready yet. Any
// other response will do, 404 included: it shows the function itself accepted
// the connection, and functions of every language answer it (see
// k8s.SetHealthEndpoints for the path). It fails at once if the function exits
// meanwhile (reported on job.Errors).
func waitForFunctionHTTP(ctx context.Context, job *Job, timeout time.Duration) error {
	path := job.Function.Deploy.HealthEndpoints.Readiness
	if path == "" {
		path = readinessEndpoint
	}
	uri := strings.TrimSuffix(kafkaFunctionTarget(job.Host, job.Port), "/") + path
	deadlineCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client := newFunctionProbeClient()
	defer client.CloseIdleConnections()
	// The first attempt is made however little of the timeout is left, so a
	// function that is up is never reported as not answering.
	reqCtx := ctx
	notReady := false // the function answered 503
	for {
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, uri, nil)
		if err != nil {
			return fmt.Errorf("checking the function at %v: %w", uri, err)
		}
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusServiceUnavailable {
				return nil
			}
			notReady = true
		}
		reqCtx = deadlineCtx
		select {
		case err := <-job.Errors:
			return functionExitedError(ctx, err)
		case <-deadlineCtx.Done():
			if !errors.Is(deadlineCtx.Err(), context.DeadlineExceeded) {
				return ErrContextCanceled
			}
			if notReady {
				return fmt.Errorf("the function answered 503 (not ready) at %v and did not become ready within the start timeout, so the Kafka runtime was not started", uri)
			}
			return fmt.Errorf("the function did not answer at %v within the start timeout, so the Kafka runtime was not started", uri)
		case <-time.After(kafkaRuntimeReadyInterval):
		}
	}
}

// newFunctionProbeClient returns the HTTP client waitForFunctionHTTP probes the
// function with. It never uses a proxy: the function runs on this host, but a
// proxy set in the environment applies to a non-loopback --address, and the
// proxy's error response would be taken for the function answering. The
// runtime's own deliveries use no proxy either.
func newFunctionProbeClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &http.Client{Timeout: 2 * time.Second, Transport: transport}
}

// kafkaRuntimeEnv returns the runtime's configuration environment for
// run.kafka: the variables KafkaConnectionEnvs and KafkaDeliveryEnvs give, the
// same the cluster deployers set on the sidecar. TLS files are read by the
// runtime, which runs on this host, so their paths are host paths whichever
// runner runs the function (see resolveKafkaTLSPaths). SASL credentials are
// used as given: an inline value, or a cluster {{ secret:... }} or
// {{ configMap:... }} reference, which has no local meaning, so the runtime
// would authenticate with the reference text itself; a warning naming the
// field is returned for each, to be shown to the user. A {{ env:NAME }} value
// is resolved from the local environment and errors if NAME is unset.
func kafkaRuntimeEnv(k *KafkaConfig) (env, warnings []string, err error) {
	for _, e := range append(KafkaConnectionEnvs(k), KafkaDeliveryEnvs(k)...) {
		if e.Field != "" && strings.HasPrefix(e.Value, "{{") {
			if matches := KafkaSASLEnvRefPattern.FindStringSubmatch(e.Value); matches != nil {
				value, ok := os.LookupEnv(matches[1])
				if !ok {
					return nil, nil, fmt.Errorf("%s references local environment variable %q, which is not set", e.Field, matches[1])
				}
				e.Value = value
			} else {
				warnings = append(warnings, fmt.Sprintf("%s is the cluster reference %s, which func run cannot resolve locally; the Kafka runtime will receive it verbatim and authentication will fail", e.Field, e.Value))
			}
		}
		env = append(env, e.Name+"="+e.Value)
	}
	return env, warnings, nil
}

// resolveKafkaTLSPaths returns k with its relative TLS file paths joined to the
// function's directory (root), so they name the same files however func is
// started: the runtime runs in func's working directory, which differs from
// the function's with `func run --path`. k itself is not modified.
func resolveKafkaTLSPaths(k *KafkaConfig, root string) *KafkaConfig {
	if k.TLS == nil {
		return k
	}
	resolved, tls := *k, *k.TLS
	for _, path := range []*string{&tls.CACert, &tls.ClientCert, &tls.ClientKey} {
		if *path != "" && !filepath.IsAbs(*path) {
			*path = filepath.Join(root, *path)
		}
	}
	resolved.TLS = &tls
	return &resolved
}

// withoutKafkaRuntimeEnv returns environ without the variables that configure
// the Kafka runtime, so it is configured by run.kafka alone, as the sidecar is,
// and not by whatever happens to be set in the user's shell. The runtime reads
// KAFKA_*, FUNCTION_* and LISTEN_ADDRESS; all of them are dropped, so a
// variable a later runtime version adds under these prefixes is dropped too.
func withoutKafkaRuntimeEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, e := range environ {
		name, _, _ := strings.Cut(e, "=")
		name = strings.ToUpper(name) // names are case-insensitive on Windows
		if strings.HasPrefix(name, "KAFKA_") ||
			strings.HasPrefix(name, "FUNCTION_") ||
			name == "LISTEN_ADDRESS" {
			continue
		}
		out = append(out, e)
	}
	return out
}

// kafkaFunctionTarget returns the URL the runtime delivers to: the function's
// address as reported by the runner, with an unspecified (all-interfaces)
// host replaced by loopback, which is where the runtime reaches it.
func kafkaFunctionTarget(host, port string) string {
	switch ip := net.ParseIP(host); {
	case host == "":
		host = defaultRunHost
	case ip != nil && ip.IsUnspecified() && ip.To4() != nil:
		host = defaultRunHost
	case ip != nil && ip.IsUnspecified():
		host = "::1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/"
}

// freeLoopbackPort returns a port the OS reports free on the loopback
// interface. As with choosePort, another process could take it before the
// runtime binds it.
func freeLoopbackPort() (string, error) {
	l, err := net.Listen("tcp", net.JoinHostPort(defaultRunHost, "0"))
	if err != nil {
		return "", err
	}
	defer l.Close()
	_, port, err := net.SplitHostPort(l.Addr().String())
	return port, err
}

// kafkaRuntimeProcess is a running Kafka runtime.
type kafkaRuntimeProcess struct {
	cancel   context.CancelFunc
	done     chan struct{} // closed once the process has exited
	err      error         // the process' exit error, set before done is closed
	stopping chan struct{} // closed when stop begins: an exit is then expected
	stopOnce sync.Once
}

// startKafkaRuntimeProcess starts the runtime with the given command line and
// environment, its output prefixed into func's own, and its stdin a pipe this
// process holds (see KafkaRuntimeStopOnStdinEOFEnv). Canceling ctx stops it.
func startKafkaRuntimeProcess(ctx context.Context, command []string, env []string) (*kafkaRuntimeProcess, error) {
	ctx, cancel := context.WithCancel(ctx)
	stdout := newLinePrefixWriter(os.Stdout, kafkaRuntimeLogPrefix)
	stderr := newLinePrefixWriter(os.Stderr, kafkaRuntimeLogPrefix)

	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Env = append(env, KafkaRuntimeStopOnStdinEOFEnv+"=true")
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("starting the Kafka runtime: %w", err)
	}
	cmd.Cancel = func() error {
		// Closing its stdin stops func's own runtime, on every platform. An
		// interrupt stops any other (FUNC_KAFKA_RUNTIME_BINARY), except on
		// Windows, which cannot send one: WaitDelay then kills it.
		_ = stdin.Close()
		if runtime.GOOS == "windows" {
			return nil
		}
		return cmd.Process.Signal(os.Interrupt)
	}
	cmd.WaitDelay = kafkaRuntimeStopTimeout

	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("starting the Kafka runtime: %w", err)
	}
	p := &kafkaRuntimeProcess{
		cancel:   cancel,
		done:     make(chan struct{}),
		stopping: make(chan struct{}),
	}
	go func() {
		p.err = cmd.Wait()
		_ = stdout.Flush()
		_ = stderr.Flush()
		close(p.done)
	}()
	return p, nil
}

// errKafkaRuntimeNotReady is returned by waitReady when its timeout elapses.
var errKafkaRuntimeNotReady = errors.New("the Kafka runtime did not become ready")

// kafkaRuntimeNotReadyError is the error for a runtime that did not become
// ready within the start timeout, which the function and the runtime share.
// When the function took a noticeable part of it to answer (a slow container
// start, say), it says how much, as the runtime then had only the rest.
func kafkaRuntimeNotReadyError(timeout, functionTook time.Duration) error {
	share := ""
	if functionTook >= time.Second {
		share = fmt.Sprintf(", %v of which the function took to answer", functionTook.Round(100*time.Millisecond))
	}
	return fmt.Errorf("the Kafka runtime did not become ready within the %v start timeout%s: check that run.kafka.brokers is reachable, the topic exists and the credentials are valid", timeout, share)
}

// functionExitedError is the error for a function that exited while the Kafka
// runtime was being started, err being what its runner reported on the job's
// error channel. Interrupting the run (ctx) interrupts the function too, so it
// may have exited because of the cancellation rather than on its own.
func functionExitedError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return ErrContextCanceled
	}
	if err == nil {
		return errors.New("the function exited before the Kafka runtime was ready (exit status 0)")
	}
	return fmt.Errorf("the function exited before the Kafka runtime was ready (%w)", err)
}

// waitReady polls the runtime's readiness endpoint at uri until it reports
// ready, the runtime exits, the function exits (an error received on
// functionErrs, the job's), timeout elapses (errKafkaRuntimeNotReady) or ctx
// is canceled.
func (p *kafkaRuntimeProcess) waitReady(ctx context.Context, uri string, timeout time.Duration, functionErrs <-chan error, verbose bool) error {
	if verbose {
		fmt.Printf("Waiting for %v\n", uri)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		ok, err := isReady(ctx, uri, timeout, verbose)
		if ok {
			return nil
		}
		if err != nil && ctx.Err() == nil {
			return err
		}
		select {
		case <-p.done:
			// Interrupting the run interrupts the runtime too, so it may have
			// exited because of the cancellation rather than on its own.
			if errors.Is(ctx.Err(), context.Canceled) {
				return ErrContextCanceled
			}
			return fmt.Errorf("the Kafka runtime exited before becoming ready (%v); see its %q output above", exitDescription(p.err), strings.TrimSpace(kafkaRuntimeLogPrefix))
		case err := <-functionErrs:
			return functionExitedError(ctx, err)
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return errKafkaRuntimeNotReady
			}
			return ErrContextCanceled
		case <-time.After(kafkaRuntimeReadyInterval):
		}
	}
}

// reportExit reports on errs an exit of the runtime which was neither
// requested by stop nor caused by canceling the run (ctx).
func (p *kafkaRuntimeProcess) reportExit(ctx context.Context, errs chan<- error) {
	select {
	case <-p.done:
	case <-p.stopping:
		return
	}
	select {
	case <-p.stopping:
		return
	default:
	}
	if ctx.Err() != nil {
		return
	}
	select {
	case errs <- fmt.Errorf("the Kafka runtime exited unexpectedly (%v)", exitDescription(p.err)):
	case <-p.stopping:
	}
}

// stop stops the runtime, waiting for it to exit. It is safe to call more than
// once.
func (p *kafkaRuntimeProcess) stop() {
	p.stopOnce.Do(func() {
		close(p.stopping)
		p.cancel()
	})
	<-p.done
}

// exitDescription describes a process exit error from exec.Cmd.Wait.
func exitDescription(err error) string {
	if err == nil {
		return "exit status 0"
	}
	return err.Error()
}

// linePrefixWriter writes each complete line written to it to w as a single
// write, prefixed, so lines from concurrent writers to the same w do not
// interleave mid-line. An incomplete trailing line is held until it is
// completed, it reaches kafkaRuntimeMaxLine, or Flush is called.
type linePrefixWriter struct {
	mu     sync.Mutex
	w      io.Writer
	prefix string
	line   []byte
}

func newLinePrefixWriter(w io.Writer, prefix string) *linePrefixWriter {
	return &linePrefixWriter{w: w, prefix: prefix}
}

func (p *linePrefixWriter) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(b)
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			p.line = append(p.line, b...)
			if len(p.line) >= kafkaRuntimeMaxLine {
				if err := p.writeLine(); err != nil {
					return 0, err
				}
			}
			break
		}
		p.line = append(p.line, b[:i+1]...)
		if err := p.writeLine(); err != nil {
			return 0, err
		}
		b = b[i+1:]
	}
	return n, nil
}

// Flush writes any buffered incomplete line, newline-terminated.
func (p *linePrefixWriter) Flush() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.line) == 0 {
		return nil
	}
	return p.writeLine()
}

// writeLine writes the buffered line, prefixed and newline-terminated, and
// empties the buffer.
func (p *linePrefixWriter) writeLine() error {
	out := make([]byte, 0, len(p.prefix)+len(p.line)+1)
	out = append(out, p.prefix...)
	out = append(out, p.line...)
	if len(out) == 0 || out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	p.line = p.line[:0]
	_, err := p.w.Write(out)
	return err
}
