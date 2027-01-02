package functions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

const (
	defaultRunHost    = "127.0.0.1"
	defaultRunPort    = "8080"
	readinessEndpoint = "/health/readiness"
)

type defaultRunner struct {
	client *Client
	out    io.Writer
	err    io.Writer
}

func newDefaultRunner(client *Client, out, err io.Writer) *defaultRunner {
	return &defaultRunner{
		client: client,
		out:    out,
		err:    err,
	}
}

func (r *defaultRunner) Run(ctx context.Context, f Function, address string, startTimeout time.Duration) (*Job, error) {
	var (
		runFn   func() error
		verbose = r.client.verbose
	)

	// Parse address if provided, otherwise use defaults
	host := defaultRunHost
	port := defaultRunPort
	explicitPort := address != ""

	if address != "" {
		var splitErr error
		host, port, splitErr = net.SplitHostPort(address)
		if splitErr != nil {
			return nil, fmt.Errorf("invalid address format '%s': %w", address, splitErr)
		}
	}

	var err error
	port, err = choosePort(host, port, explicitPort)
	if err != nil {
		return nil, fmt.Errorf("cannot choose port: %w", err)
	}

	// Job contains metadata and references for the running function.
	job, err := NewJob(f, host, port, nil, nil, verbose)
	if err != nil {
		return nil, err
	}

	// Scaffold the function such that it can be run.
	if err = r.client.Scaffold(ctx, f, job.Dir()); err != nil {
		_ = job.Stop()
		return nil, err
	}

	// Runner for the Function's runtime.
	if runFn, err = getRunFunc(ctx, job); err != nil {
		_ = job.Stop()
		return nil, err
	}

	if err = startAndWait(ctx, job, runFn, startTimeout); err != nil {
		return nil, err
	}
	return job, nil
}

// startAndWait runs the scaffolded function asynchronously with runFn and waits
// for it to become available, stopping it rather than leaving it running if it
// does not.
func startAndWait(ctx context.Context, job *Job, runFn func() error, startTimeout time.Duration) error {
	if err := runFn(); err != nil {
		_ = job.Stop()
		return err
	}
	if err := waitFor(ctx, job, startTimeout); err != nil {
		_ = job.Stop()
		return err
	}
	return nil
}

// getRunFunc returns a function which will run the user's Function based on
// the jobs runtime.
func getRunFunc(ctx context.Context, job *Job) (runFn func() error, err error) {
	runtime := job.Function.Runtime
	switch runtime {
	case "":
		err = ErrRuntimeRequired
	case "go":
		runFn = func() error { return runGo(ctx, job) }
	case "python":
		runFn = func() error { return runPython(ctx, job) }
	case "springboot":
		err = ErrRunnerNotImplemented{runtime}
	case "node":
		err = ErrRunnerNotImplemented{runtime}
	case "typescript":
		err = ErrRunnerNotImplemented{runtime}
	case "rust":
		err = ErrRunnerNotImplemented{runtime}
	case "quarkus":
		err = ErrRunnerNotImplemented{runtime}
	default:
		err = ErrRuntimeNotRecognized{runtime}
	}
	return
}

func runGo(ctx context.Context, job *Job) (err error) {
	// TODO:  long-term, the correct architecture is to not read env vars
	// from deep within a package, but rather to expose the setting as a
	// variable and leave interacting with the environment to main.
	// This is a shortcut used by many packages, however, so it will work for
	// now.
	gobin := os.Getenv("FUNC_GO") // Use if provided
	if gobin == "" {
		gobin = "go" // default to looking on PATH
	}

	// BUILD
	// -----
	// TODO: extract the build command code from the OCI Container Builder
	// and have both the runner and OCI Container Builder use the same here.
	if job.verbose {
		fmt.Printf("cd %v && go build -o f.bin\n", job.Dir())
	}

	args := []string{"mod", "tidy"}
	if job.verbose {
		args = append(args, "-v")
	}
	cmd := exec.CommandContext(ctx, gobin, args...)
	cmd.Dir = job.Dir()
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err = cmd.Run()
	if err != nil {
		return
	}

	// Build
	args = []string{"build", "-o", "f.bin"}
	if job.verbose {
		args = append(args, "-v")
	}

	cmd = exec.CommandContext(ctx, gobin, args...)
	cmd.Dir = job.Dir()
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err = cmd.Run()
	if err != nil {
		return
	}

	// Run
	// ---
	bin := filepath.Join(job.Dir(), "f.bin")
	if job.verbose {
		fmt.Printf("cd %v && PORT=%v %v\n", job.Function.Root, job.Port, bin)
	}
	ctx, cancel := context.WithCancel(ctx)
	cmd = exec.CommandContext(ctx, bin)
	cmd.Dir = job.Function.Root
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	cmd.Cancel = func() error {
		if runtime.GOOS == "windows" {
			// Interrupt is not implemented on windows apparently
			return cmd.Process.Kill()
		}
		return cmd.Process.Signal(os.Interrupt)
	}
	// force kill after delay if Interrupt signal did not work to not hang indefinitely
	cmd.WaitDelay = 5 * time.Second

	cmd.Env, err = buildRunnerEnv(job, map[string]string{
		"LISTEN_ADDRESS": net.JoinHostPort(job.Host, job.Port),
		"PWD":            cmd.Dir,
	})
	if err != nil {
		cancel()
		return fmt.Errorf("error building runner environment: %w", err)
	}

	// Running asynchronously allows for the client Run method to return
	// metadata about the running function such as its chosen port.
	runFunctionProcess(job, cmd, cancel)
	return
}

func runPython(ctx context.Context, job *Job) (err error) {
	if job.verbose {
		fmt.Printf("cd %v\n", job.Dir())
	}

	// Create venv
	if job.verbose {
		fmt.Printf("python -m venv .venv\n")
	}
	cmd := exec.CommandContext(ctx, pythonCmd(), "-m", "venv", ".venv")
	cmd.Dir = job.Dir()
	cmd.Stderr = os.Stderr
	cmd.Stdout = os.Stdout
	if err = cmd.Run(); err != nil {
		return
	}

	venvPython := venvPythonCmd()

	// Upgrade pip
	// Unlikely to be necessary in the majority of cases, and adds a nontrivial
	// latency to the run process, upgrading pip is therefore disabled by
	// default but can be enabled by setting "upgrade-pip" to "true" in the
	// context.  For example, adding a flag --upgrade-pip to the CLI which adds
	// the key to the context used by client.Run.
	if upgrade, ok := ctx.Value("upgrade-pip").(bool); ok && upgrade {
		if job.verbose {
			fmt.Printf("%s -m pip install --upgrade pip\n", venvPython)
		}
		cmd = exec.CommandContext(ctx, venvPython, "-m", "pip", "install", "--upgrade", "pip")
		cmd.Dir = job.Dir()
		cmd.Stderr = os.Stderr
		cmd.Stdout = os.Stdout
		if err = cmd.Run(); err != nil {
			return
		}
	}

	// Install  dependencies
	if job.verbose {
		fmt.Printf("%s -m pip install .\n", venvPython)
	}
	cmd = exec.CommandContext(ctx, venvPython, "-m", "pip", "install", ".")
	cmd.Dir = job.Dir()
	cmd.Stderr = os.Stderr
	cmd.Stdout = os.Stdout
	if err = cmd.Run(); err != nil {
		return
	}

	// Run
	listenAddress := net.JoinHostPort(job.Host, job.Port)
	if job.verbose {
		fmt.Printf("PORT=%v LISTEN_ADDRESS=%v %s ./service/main.py\n", job.Port, listenAddress, venvPython)
	}
	ctx, cancel := context.WithCancel(ctx)
	cmd = exec.CommandContext(ctx, venvPython, "./service/main.py")
	// cmd.Dir = job.Function.Root // handled by the middleware
	cmd.Dir = job.Dir()
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	cmd.Cancel = func() error {
		if runtime.GOOS == "windows" {
			return cmd.Process.Kill()
		}
		return cmd.Process.Signal(os.Interrupt)
	}
	cmd.WaitDelay = 5 * time.Second

	cmd.Env, err = buildRunnerEnv(job, map[string]string{
		"PORT":           job.Port,
		"LISTEN_ADDRESS": listenAddress,
		"PWD":            cmd.Dir,
	})
	if err != nil {
		cancel()
		return fmt.Errorf("error building runner environment: %w", err)
	}

	// Running asynchronously allows for the client Run method to return
	// metadata about the running function such as its chosen port.
	runFunctionProcess(job, cmd, cancel)

	return
}

// runFunctionProcess runs the function process cmd asynchronously, reporting
// its exit on job.Errors, and makes stopping the job stop it: cancel, which
// must cancel cmd's context, interrupts it, and the stop waits for it to exit
// (it is killed after cmd.WaitDelay). Stopping must not rely on the run's
// context being canceled: func exits without canceling it when a run fails.
func runFunctionProcess(job *Job, cmd *exec.Cmd, cancel context.CancelFunc) {
	exited := make(chan struct{})
	go func() {
		err := cmd.Run()
		close(exited)
		if job.Errors != nil {
			job.Errors <- err
		}
	}()
	var stopOnce sync.Once
	job.onStop = func() error {
		stopOnce.Do(func() {
			cancel()
			<-exited
		})
		return nil
	}
}

// buildRunnerEnv constructs the environment for a host-run subprocess.
// It starts with the parent process environment (os.Environ), layers on the
// provided extras (e.g. PORT, LISTEN_ADDRESS, PWD), and then applies any
// environment variables defined in func.yaml or passed via -e flags.
func buildRunnerEnv(job *Job, extras map[string]string) ([]string, error) {
	env := os.Environ()

	for k, v := range extras {
		env = append(env, k+"="+v)
	}

	// Interpolate and append env vars from func.yaml / -e flags.
	funcEnvs, err := Interpolate(job.Function.Run.Envs)
	if err != nil {
		return nil, fmt.Errorf("error interpolating environment variables: %w", err)
	}
	for k, v := range funcEnvs {
		env = append(env, k+"="+v)
	}

	return env, nil
}

func waitFor(ctx context.Context, job *Job, timeout time.Duration) error {
	var (
		uri      = fmt.Sprintf("http://%s%s", net.JoinHostPort(job.Host, job.Port), readinessEndpoint)
		interval = 500 * time.Millisecond
	)

	if job.verbose {
		fmt.Printf("Waiting for %v\n", uri)
	}

	var cancel context.CancelFunc
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	defer cancel()

	contextErr := func() error {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return ErrRunTimeout{timeout}
		}
		return ErrContextCanceled
	}

	procExitErr := func(procErr error) error {
		if ctx.Err() != nil {
			return contextErr()
		}
		if procErr != nil {
			return fmt.Errorf("function exited before becoming ready: %w", procErr)
		}
		return errors.New("function exited before becoming ready")
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case procErr := <-job.Errors:
			return procExitErr(procErr)
		case <-ctx.Done():
			return contextErr()
		default:
		}

		ok, err := isReady(ctx, uri, timeout, job.verbose)
		if ok || err != nil {
			return err
		}

		select {
		case procErr := <-job.Errors:
			return procExitErr(procErr)
		case <-ctx.Done():
			return contextErr()
		case <-ticker.C:
			continue
		}
	}
}

// isReady returns true if the uri could be reached and returned an HTTP 200.
// False is returned if a nonfatal error was encountered (which will have been
// printed to stderr), and an error is returned when an error is encountered
// that is unlikely to be due to startup (malformed requests).
func isReady(ctx context.Context, uri string, timeout time.Duration, verbose bool) (ok bool, err error) {
	req, err := http.NewRequestWithContext(ctx, "GET", uri, nil)
	if err != nil {
		return false, fmt.Errorf("error creating readiness check context. %w", err)
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		if err, ok := err.(net.Error); ok && err.Timeout() {
			return false, ErrRunTimeout{timeout}
		}
		if verbose {
			fmt.Fprintf(os.Stderr, "endpoint not available. %v\n", err)
		}
		return false, nil // nonfatal.  May still be starting up.
	}
	defer res.Body.Close()

	if res.StatusCode != 200 {
		if verbose {
			fmt.Fprintf(os.Stderr, "endpoint returned HTTP %v:\n", res.StatusCode)
			dump, _ := httputil.DumpResponse(res, true)
			fmt.Println(string(dump))
		}
		return false, nil // nonfatal.  May still be starting up
	}

	return true, nil
}

// choosePort returns an unused port on the given interface (host).
// If explicitPort is true and the preferred port cannot be bound, an error is returned.
// If explicitPort is false (default port), it falls back to an OS-chosen port if the preferred port is unavailable.
// Note this is not fool-proof because of a race with any other processes
// looking for a port at the same time.  If that is important, we can implement
// a check-lock-check via the filesystem.
// Also note that TCP is presumed.
func choosePort(iface, preferredPort string, explicitPort bool) (string, error) {
	var (
		port = preferredPort
		l    net.Listener
		err  error
	)

	// Try preferred port
	if l, err = net.Listen("tcp", net.JoinHostPort(iface, port)); err == nil {
		l.Close()
		return port, nil
	}

	// If user explicitly provided a port and it's unavailable, return typed error
	if explicitPort {
		return "", &ErrPortUnavailableError{
			Port: port,
			Err:  err,
		}
	}

	// For default ports, fall back to OS-chosen port
	if l, err = net.Listen("tcp", net.JoinHostPort(iface, "")); err != nil {
		return "", fmt.Errorf("cannot bind tcp: %w", err)
	}
	l.Close() // begins aforementioned race
	if _, port, err = net.SplitHostPort(l.Addr().String()); err != nil {
		return "", fmt.Errorf("cannot parse port: %w", err)
	}
	return port, nil
}

func pythonCmd() string {
	_, err := exec.LookPath("python")
	if err != nil {
		return "python3"
	}
	return "python"
}

// venvPythonCmd returns the interpreter of the .venv virtual environment,
// relative to the job directory.
func venvPythonCmd() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(".venv", "Scripts", "python.exe")
	}
	return filepath.Join(".venv", "bin", "python")
}
