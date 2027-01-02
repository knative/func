package buildpacks

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Masterminds/semver"
	pack "github.com/buildpacks/pack/pkg/client"
	"github.com/buildpacks/pack/pkg/logging"
	"github.com/buildpacks/pack/pkg/project/types"
	"github.com/heroku/color"
	"github.com/moby/moby/client"

	"knative.dev/func/pkg/builders"
	"knative.dev/func/pkg/docker"
	fn "knative.dev/func/pkg/functions"
	"knative.dev/func/pkg/scaffolding"
)

// DefaultName when no WithName option is provided to NewBuilder
const DefaultName = builders.Pack

var DefaultBaseBuilder = "ghcr.io/knative/builder-jammy-base:v2"
var DefaultTinyBuilder = "ghcr.io/knative/builder-jammy-tiny:v2"

var (
	DefaultBuilderImages = map[string]string{
		"node":       DefaultBaseBuilder,
		"nodejs":     DefaultBaseBuilder,
		"typescript": DefaultBaseBuilder,
		"go":         DefaultTinyBuilder,
		"python":     DefaultBaseBuilder,
		"quarkus":    DefaultTinyBuilder,
		"rust":       DefaultBaseBuilder,
		"springboot": DefaultBaseBuilder,
	}

	// Ensure that all entries in this list are terminated with a trailing "/"
	// See GHSA-5336-2g3f-9g3m for details
	trustedBuilderImagePrefixes = []string{
		"quay.io/boson/",
		"gcr.io/paketo-buildpacks/",
		"docker.io/paketobuildpacks/",
		"gcr.io/buildpacks/",
		"ghcr.io/knative/",
		"docker.io/heroku/",
	}

	defaultBuildpacks = map[string][]string{}
)

// Builder will build Function using Pack.
type Builder struct {
	name    string
	verbose bool
	// in non-verbose mode contains std[err,out], so it can be printed on error
	outBuff       bytes.Buffer
	logger        logging.Logger
	impl          Impl
	withTimestamp bool
	// caCerts watches the build output for the CA certificates added by the
	// Paketo CA Certificates buildpack, see checkCAApplied.
	caCerts caCertsWatcher
}

// Impl allows for the underlying implementation to be mocked for tests.
type Impl interface {
	Build(context.Context, pack.BuildOptions) error
}

// NewBuilder instantiates a Buildpack-based Builder
func NewBuilder(options ...Option) *Builder {
	b := &Builder{name: DefaultName}
	for _, o := range options {
		o(b)
	}

	// Stream logs to stdout or buffer only for display on error. Either way
	// they are also watched for the CA certificates added during the build.
	// stdout and stderr are watched separately, as a line of one may be
	// written in more than one call with output of the other in between.
	if b.verbose {
		b.logger = logging.NewLogWithWriters(
			io.MultiWriter(color.Stdout(), b.caCerts.stream()),
			io.MultiWriter(color.Stderr(), b.caCerts.stream()),
			logging.WithVerbose())
	} else {
		l := logging.NewSimpleLogger(&b.outBuff)
		b.logger = levelWriterLogger{
			Logger: l,
			info:   io.MultiWriter(l.Writer(), b.caCerts.stream()),
			error:  io.MultiWriter(l.Writer(), b.caCerts.stream()),
		}
	}

	return b
}

type Option func(*Builder)

func WithName(n string) Option {
	return func(b *Builder) {
		b.name = n
	}
}

func WithVerbose(v bool) Option {
	return func(b *Builder) {
		b.verbose = v
	}
}

func WithImpl(i Impl) Option {
	return func(b *Builder) {
		b.impl = i
	}
}

func WithTimestamp(v bool) Option {
	return func(b *Builder) {
		b.withTimestamp = v
	}
}

var DefaultLifecycleImage = "docker.io/buildpacksio/lifecycle:0.21.29"

// Build the Function at path.
func (b *Builder) Build(ctx context.Context, f fn.Function, platforms []fn.Platform) (err error) {
	// Builder image from the function if defined, default otherwise.
	image, err := BuilderImage(f, b.name)
	if err != nil {
		return
	}

	// Validate Platforms
	if len(platforms) == 1 {
		platform := strings.ToLower(platforms[0].OS + "/" + platforms[0].Architecture)
		if image, err = docker.GetPlatformImage(image, platform); err != nil {
			return fmt.Errorf("cannot get platform image reference for %q: %w", platform, err)
		}
	} else if len(platforms) > 1 {
		return errors.New("the pack builder currently only supports specifying a single target platform")
	}

	buildpacks := f.Build.Buildpacks
	if len(buildpacks) == 0 {
		buildpacks = defaultBuildpacks[f.Runtime]
	}

	// Pack needs .func/build, so only add .env from the default exclusions.
	excludes := append(fn.ParseFuncIgnore(f.Root), ".env")
	// Pack build options
	opts := pack.BuildOptions{
		GroupID:        -1,
		UserID:         -1,
		AppPath:        f.Root,
		Image:          f.Build.Image,
		LifecycleImage: DefaultLifecycleImage,
		Builder:        image,
		Buildpacks:     buildpacks,
		ProjectDescriptor: types.Descriptor{
			Build: types.Build{
				Exclude: excludes,
			},
		},
		ContainerConfig: struct {
			Network string
			Volumes []string
		}{Network: "", Volumes: nil},
	}
	if len(platforms) == 1 {
		opts.Platform = strings.ToLower(platforms[0].OS + "/" + platforms[0].Architecture)
	}
	if b.withTimestamp {
		now := time.Now()
		opts.CreationTime = &now
	}
	if opts.Env, err = fn.Interpolate(f.Build.BuildEnvs); err != nil {
		return err
	}
	if runtime.GOOS == "linux" {
		opts.ContainerConfig.Network = "host"
	}

	if _, ok := opts.Env["BPE_DEFAULT_LISTEN_ADDRESS"]; !ok {
		opts.Env["BPE_DEFAULT_LISTEN_ADDRESS"] = "[::]:8080"
	}

	// set scaffolding path to buildpacks builder
	if f.Runtime == "go" {
		opts.Env["BP_GO_WORKDIR"] = path.Join(fn.RunDataDir, fn.BuildDir)
	}

	// Set image labels via BP_IMAGE_LABELS
	var imageLabels []string

	middlewareVersion, err := scaffolding.MiddlewareVersion(f.Root, f.Runtime, f.Invoke, fn.EmbeddedTemplatesFS)
	if err != nil {
		return fmt.Errorf("cannot get middleware version: %w", err)
	}
	if middlewareVersion != "" {
		imageLabels = append(imageLabels, fmt.Sprintf("%s=%s", fn.MiddlewareVersionLabelKey, middlewareVersion))
	}

	commit, err := fn.GitCommit(f.Root)
	if err != nil {
		return fmt.Errorf("cannot get git commit: %w", err)
	}
	if commit != "" {
		imageLabels = append(imageLabels, fmt.Sprintf("%s=%s", fn.CommitLabelKey, commit))
	}

	if len(imageLabels) > 0 {
		opts.Env["BP_IMAGE_LABELS"] = strings.Join(imageLabels, " ")
	}

	var bindings = make([]string, 0, len(f.Build.Mounts))
	for _, m := range f.Build.Mounts {
		bindings = append(bindings, fmt.Sprintf("%s:%s", m.Source, m.Destination))
	}
	opts.ContainerConfig.Volumes = bindings

	// Trust a custom CA during the build via a Paketo ca-certificates binding.
	// wantCerts is the number of certificates the build must report as added.
	var wantCerts int
	if f.Local.BuildCAFile != "" {
		var cleanup func()
		if wantCerts, cleanup, err = addCABinding(f, &opts); err != nil {
			return err
		}
		defer cleanup()
		b.caCerts.reset()
	}

	// only trust our known builders
	opts.TrustBuilder = TrustBuilder

	// LEGACY PYTHON: old parliament functions build from their own Procfile +
	// requirements.txt; point pip at the cloudevents<2 constraint.
	// Make the source readable by the run user regardless of the umask it was
	// created under (pack keeps the host's modes on Linux and macOS).
	pre := []types.Buildpack{
		{
			ID: "knative.dev/func/source-modes",
			Script: types.Script{
				API:    "0.10",
				Inline: sourceModesScript(),
				Shell:  "/bin/sh",
			},
		},
	}
	if f.Runtime == "python" && f.IsLegacyParliament() {
		legacyPackEnv(opts.Env)
	} else if f.Runtime == "python" {
		// Python scaffolding via inline pre-buildpack.
		// Injects a script that rearranges user code into fn/ and copies
		// scaffolding from .func/build/ to the workspace root.
		pre = append(pre, types.Buildpack{
			ID: "knative.dev/func/python-scaffolding",
			Script: types.Script{
				API:    "0.10",
				Inline: pythonScaffoldScript(),
				Shell:  "/bin/bash",
			},
		})
		// The Procfile written by the pre-buildpack is only
		// available during the build phase, but the procfile
		// buildpack needs to detect it earlier. Setting this
		// env var makes it detect from environment instead.
		opts.Env["BP_PROCFILE_DEFAULT_PROCESS"] = "python -m service.main"
	}
	opts.ProjectDescriptor.Build.Pre = types.GroupAddition{Buildpacks: pre}

	var impl = b.impl
	// Instantiate the pack build client implementation
	// (and update build opts as necessary)
	if impl == nil {
		var (
			cli        docker.DockerClient
			dockerHost string
		)

		cli, dockerHost, err = docker.NewClient(client.DefaultDockerHost)
		if err != nil {
			return fmt.Errorf("cannot create docker client: %w", err)
		}
		defer cli.Close()
		opts.DockerHost = dockerHost

		if ok, _ := isPodmanV43(ctx, cli); ok {
			return fmt.Errorf("podman 4.3 is not supported, use podman 4.2 or 4.4")
		}

		// Client with a logger which is enabled if in Verbose mode and a dockerClient that supports SSH docker daemon connection.
		if impl, err = pack.NewClient(pack.WithLogger(b.logger), pack.WithDockerClient(cli)); err != nil {
			return fmt.Errorf("cannot create pack client: %w", err)
		}
	}

	// Perform the build
	if err = impl.Build(ctx, opts); err != nil {
		if ctx.Err() != nil {
			return // SIGINT
		} else if b.verbose {
			err = fmt.Errorf("failed to build the function: %w", err)
			fmt.Fprintln(color.Stderr(), "")
			_, _ = io.Copy(color.Stderr(), &b.outBuff)
			fmt.Fprintln(color.Stderr(), "")
		}
		return
	}

	if wantCerts > 0 {
		err = checkCAApplied(b.caCerts.added(), wantCerts)
	}
	return
}

// ErrBuildCANotApplied is returned when a build with a CA file
// (f.Local.BuildCAFile) completes without its certificates having been added
// to the build's truststore. The build would otherwise succeed silently, for
// example with a warm cache which needs no network access, leaving the CA
// untrusted for any later build that does.
var ErrBuildCANotApplied = errors.New("the build CA file was not applied")

// caCertsAddedRe matches the line the Paketo CA Certificates buildpack logs
// once it has added the bound certificates to the build's truststore.
// See https://github.com/paketo-buildpacks/ca-certificates/blob/main/cacerts/trusted_ca_certs.go
var caCertsAddedRe = regexp.MustCompile(`Added (\d+) additional CA certificate\(s\) to system truststore`)

// checkCAApplied returns ErrBuildCANotApplied unless the build reported at
// least want CA certificates as added. More are fine: other ca-certificates
// bindings, for example under a user-defined SERVICE_BINDING_ROOT, are added
// along with ours.
func checkCAApplied(got, want int) error {
	if got >= want {
		return nil
	}
	return fmt.Errorf("%w: the build added %d of the %d certificate(s) in it to the truststore. "+
		"Make sure the builder image includes the Paketo CA Certificates buildpack "+
		"(paketo-buildpacks/ca-certificates) for this runtime, and that the build can read the CA binding. "+
		"Run with -v to see the build log", ErrBuildCANotApplied, got, want)
}

// caCertsWatcher sums the CA certificates the Paketo CA Certificates
// buildpack reports as added in the build output. Each output stream is
// written to its own writer from stream, which splits it into lines, as a line
// may be written in more than one call. It is safe for concurrent use, as pack
// writes stdout and stderr separately.
type caCertsWatcher struct {
	mu      sync.Mutex
	streams []*caCertsStream
	count   int
}

// caCertsStream is the writer of one output stream of a caCertsWatcher.
type caCertsStream struct {
	w    *caCertsWatcher
	line []byte
}

// stream returns a new writer for one output stream.
func (w *caCertsWatcher) stream() io.Writer {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := &caCertsStream{w: w}
	w.streams = append(w.streams, s)
	return s
}

func (s *caCertsStream) Write(p []byte) (int, error) {
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	s.line = append(s.line, p...)
	for {
		i := bytes.IndexByte(s.line, '\n')
		if i < 0 {
			break
		}
		s.w.match(s.line[:i])
		s.line = s.line[i+1:]
	}
	return len(p), nil
}

// added returns the number of CA certificates reported as added since the
// last reset, including an unterminated last line of each stream.
func (w *caCertsWatcher) added() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range w.streams {
		if len(s.line) > 0 {
			w.match(s.line)
			s.line = nil
		}
	}
	return w.count
}

// reset clears the watcher for a new build.
func (w *caCertsWatcher) reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range w.streams {
		s.line = nil
	}
	w.count = 0
}

func (w *caCertsWatcher) match(line []byte) {
	if m := caCertsAddedRe.FindSubmatch(line); m != nil {
		if n, err := strconv.Atoi(string(m[1])); err == nil {
			w.count += n
		}
	}
}

// levelWriterLogger is a pack logger whose info and error output, as pack
// gets it with logging.GetWriterForLevel to write the build output, go to
// their own writers. pack's simple logger has one writer for both.
type levelWriterLogger struct {
	logging.Logger
	info, error io.Writer
}

// WriterForLevel returns the writer for the level, as
// logging.GetWriterForLevel calls it.
func (l levelWriterLogger) WriterForLevel(level logging.Level) io.Writer {
	if level == logging.ErrorLevel {
		return l.error
	}
	return l.info
}

const (
	// serviceBindingRootEnv is the environment variable buildpacks read to
	// locate service bindings.
	serviceBindingRootEnv = "SERVICE_BINDING_ROOT"
	// defaultServiceBindingRoot is the CNB platform default binding root.
	defaultServiceBindingRoot = "/platform/bindings"
	// caBindingName is the name of the binding directory holding the CA
	// certificates given with f.Local.BuildCAFile.
	caBindingName = "func-build-ca"
)

// caBindingMountMode mounts the CA binding read-only, and on Linux also
// relabeled for SELinux (see addCABinding). pack checks the mode itself
// before the build starts, and outside Linux it accepts only "ro" and "rw":
// on macOS its own parser, on Windows Docker's LCOW parser.
var caBindingMountMode = func() string {
	if runtime.GOOS == "linux" {
		return "ro,z"
	}
	return "ro"
}()

// addCABinding makes the CA certificates in f.Local.BuildCAFile trusted during the
// build. It writes a service binding of type "ca-certificates", as read by the
// Paketo CA Certificates buildpack, into a temporary directory with one PEM
// certificate per file, and mounts it read-only under the service binding
// root. A relative f.Local.BuildCAFile is resolved against f.Root. The binding root
// is the SERVICE_BINDING_ROOT build env when set, else the CNB default, which
// is then also exported to the build. It returns the number of certificates
// bound, and a cleanup function which removes the temporary directory and
// must be called once the build has returned.
func addCABinding(f fn.Function, opts *pack.BuildOptions) (n int, cleanup func(), err error) {
	caPath := f.Local.BuildCAFile
	if !filepath.IsAbs(caPath) {
		caPath = filepath.Join(f.Root, caPath)
	}
	certs, err := readCACerts(caPath)
	if err != nil {
		return 0, nil, err
	}

	dir, err := os.MkdirTemp("", "func-build-ca-")
	if err != nil {
		return 0, nil, fmt.Errorf("cannot create CA binding directory: %w", err)
	}
	cleanup = func() { _ = os.RemoveAll(dir) }
	defer func() {
		if err != nil {
			cleanup()
		}
	}()
	// The build runs as a different user (cnb), so the binding must be
	// readable by others. MkdirTemp creates 0700, and os.WriteFile's mode is
	// cut by the umask (to 0600 under umask 077), so set both modes
	// explicitly; os.Chmod does not go through the umask.
	if err = os.Chmod(dir, 0755); err != nil {
		return 0, nil, fmt.Errorf("cannot set CA binding directory permissions: %w", err)
	}
	writeFile := func(name string, data []byte) error {
		if err := os.WriteFile(name, data, 0644); err != nil {
			return err
		}
		return os.Chmod(name, 0644)
	}
	if err = writeFile(filepath.Join(dir, "type"), []byte("ca-certificates")); err != nil {
		return 0, nil, fmt.Errorf("cannot write CA binding type: %w", err)
	}
	for i, c := range certs {
		name := filepath.Join(dir, fmt.Sprintf("ca-%d.pem", i))
		data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
		if err = writeFile(name, data); err != nil {
			return 0, nil, fmt.Errorf("cannot write CA certificate: %w", err)
		}
	}

	root := opts.Env[serviceBindingRootEnv]
	if root == "" {
		root = defaultServiceBindingRoot
		opts.Env[serviceBindingRootEnv] = root
	}
	// Copy so neither f.Build.Mounts nor a caller's slice is modified.
	// On Linux, "z" relabels the directory for SELinux, without which the
	// build container cannot read it under Podman (or Docker with SELinux
	// enabled) on Fedora/RHEL. It is a no-op without SELinux, and safe here
	// because the directory is our own temporary one, never a user path.
	opts.ContainerConfig.Volumes = append(slices.Clone(opts.ContainerConfig.Volumes),
		fmt.Sprintf("%s:%s:%s", dir, path.Join(root, caBindingName), caBindingMountMode))
	return len(certs), cleanup, nil
}

// readCACerts returns every certificate in the PEM file at path. It fails if
// a certificate block cannot be parsed or the file holds none.
func readCACerts(path string) ([]*x509.Certificate, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read build CA file: %w", err)
	}
	var certs []*x509.Certificate
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("invalid certificate in build CA file %q: %w", path, err)
		}
		certs = append(certs, c)
	}
	if len(certs) == 0 {
		return nil, fmt.Errorf("no PEM certificates found in build CA file %q", path)
	}
	return certs, nil
}

func isPodmanV43(ctx context.Context, cli docker.DockerClient) (b bool, err error) {
	version, err := cli.ServerVersion(ctx, client.ServerVersionOptions{})
	if err != nil {
		return
	}

	for _, component := range version.Components {
		if component.Name == "Podman Engine" {
			v := semver.MustParse(version.Version)
			if v.Major() == 4 && v.Minor() == 3 {
				return true, nil
			}
			break
		}
	}
	return
}

// TrustBuilder determines whether the builder image should be trusted
// based on a set of trusted builder image registry prefixes.
func TrustBuilder(b string) bool {
	if isLocalhost(b) {
		return true
	}
	for _, v := range trustedBuilderImagePrefixes {
		// Ensure that all entries in this list are terminated with a trailing "/"
		if !strings.HasSuffix(v, "/") {
			v = v + "/"
		}
		if strings.HasPrefix(b, v) {
			return true
		}
	}
	return false
}

func isLocalhost(img string) bool {
	// Parsing logic is broken for localhost in go-containerregistry.
	// See: https://github.com/google/go-containerregistry/issues/2048
	// So I went for regex.
	localhostRE := regexp.MustCompile(`^(localhost|127\.0\.0\.1|\[::1\])(:\d+)?/.+$`)
	return localhostRE.MatchString(img)
}

// Builder Image chooses the correct builder image or defaults.
func BuilderImage(f fn.Function, builderName string) (string, error) {
	return builders.Image(f, builderName, DefaultBuilderImages)
}

// Errors

type ErrRuntimeRequired struct{}

func (e ErrRuntimeRequired) Error() string {
	return "Pack requires the Function define a language runtime"
}

type ErrRuntimeNotSupported struct {
	Runtime string
}

func (e ErrRuntimeNotSupported) Error() string {
	return fmt.Sprintf("Pack builder has no default builder image for the '%v' language runtime.  Please provide one.", e.Runtime)
}
