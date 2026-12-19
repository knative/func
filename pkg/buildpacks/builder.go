package buildpacks

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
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

	// Stream logs to stdout or buffer only for display on error.
	if b.verbose {
		b.logger = logging.NewLogWithWriters(color.Stdout(), color.Stderr(), logging.WithVerbose())
	} else {
		b.logger = logging.NewSimpleLogger(&b.outBuff)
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

	// Reading .funcignore file (user patterns only — pack handles its own
	// build context and needs access to directories like .func/build)
	excludes := fn.ParseFuncIgnore(f.Root)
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
	if f.Local.BuildCAFile != "" {
		var cleanup func()
		if cleanup, err = addCABinding(f, &opts); err != nil {
			return err
		}
		defer cleanup()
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
	}
	return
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
	// caBundleBindingName is the name of the binding directory holding
	// caBundleFile, of type caBundleBindingName. No buildpack reads that
	// type: the bundle is a binding only to be mounted next to the CA.
	caBundleBindingName = "func-build-ca-bundle"
	// caBundleFile is the combined bundle: the root certificates func
	// embeds (templates/certs) followed by the build CA certificates.
	caBundleFile = "ca-certificates.crt"
	// embeddedRootCerts is the path of the embedded root certificates in
	// fn.EmbeddedTemplatesFS, as also added to images by the host builder.
	embeddedRootCerts = "certs/ca-certificates.crt"
)

// caBundleEnvs are the build envs pointed at the combined bundle when a build
// CA file is in use. These clients read only their own CA file and not the
// trust store the Paketo CA Certificates buildpack adds the CA to: Poetry (by
// requests, through certifi; pip honors it too) and git, which is linked
// against GnuTLS in the build image. A value set in the function's build envs
// is kept.
var caBundleEnvs = []string{"REQUESTS_CA_BUNDLE", "GIT_SSL_CAINFO"}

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
// is then also exported to the build.
//
// For the clients which do not read that trust store (see caBundleEnvs), it
// also mounts a combined bundle of the embedded root certificates and the CA
// certificates, and points their build envs at it. The bundle keeps the
// public roots, so a CA of a single private server does not break downloads
// from public hosts, as pointing them at the CA alone would.
//
// The returned cleanup function removes the temporary directory and must be
// called once the build has returned.
func addCABinding(f fn.Function, opts *pack.BuildOptions) (cleanup func(), err error) {
	caPath := f.Local.BuildCAFile
	if !filepath.IsAbs(caPath) {
		caPath = filepath.Join(f.Root, caPath)
	}
	certs, err := readCACerts(caPath)
	if err != nil {
		return nil, err
	}

	roots, err := fs.ReadFile(fn.EmbeddedTemplatesFS, embeddedRootCerts)
	if err != nil {
		return nil, fmt.Errorf("cannot read embedded root certificates: %w", err)
	}

	tmp, err := os.MkdirTemp("", "func-build-ca-")
	if err != nil {
		return nil, fmt.Errorf("cannot create CA binding directory: %w", err)
	}
	cleanup = func() { _ = os.RemoveAll(tmp) }
	defer func() {
		if err != nil {
			cleanup()
		}
	}()
	// The build runs as a different user (cnb), so the bindings must be
	// readable by others. os.MkdirAll and os.WriteFile modes are cut by the
	// umask (to 0700 and 0600 under umask 077), so set the modes explicitly;
	// os.Chmod does not go through the umask.
	mkdir := func(name string) error {
		if err := os.MkdirAll(name, 0755); err != nil {
			return err
		}
		return os.Chmod(name, 0755)
	}
	writeFile := func(name string, data []byte) error {
		if err := os.WriteFile(name, data, 0644); err != nil {
			return err
		}
		return os.Chmod(name, 0644)
	}
	caDir := filepath.Join(tmp, caBindingName)
	bundleDir := filepath.Join(tmp, caBundleBindingName)
	for _, d := range []string{tmp, caDir, bundleDir} {
		if err = mkdir(d); err != nil {
			return nil, fmt.Errorf("cannot create CA binding directory: %w", err)
		}
	}

	if err = writeFile(filepath.Join(caDir, "type"), []byte("ca-certificates")); err != nil {
		return nil, fmt.Errorf("cannot write CA binding type: %w", err)
	}
	bundle := bytes.TrimRight(roots, "\n")
	bundle = append(bundle, '\n')
	for i, c := range certs {
		name := filepath.Join(caDir, fmt.Sprintf("ca-%d.pem", i))
		data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
		if err = writeFile(name, data); err != nil {
			return nil, fmt.Errorf("cannot write CA certificate: %w", err)
		}
		bundle = append(bundle, data...)
	}
	if err = writeFile(filepath.Join(bundleDir, "type"), []byte(caBundleBindingName)); err != nil {
		return nil, fmt.Errorf("cannot write CA bundle binding type: %w", err)
	}
	if err = writeFile(filepath.Join(bundleDir, caBundleFile), bundle); err != nil {
		return nil, fmt.Errorf("cannot write CA bundle: %w", err)
	}

	root := opts.Env[serviceBindingRootEnv]
	if root == "" {
		root = defaultServiceBindingRoot
		opts.Env[serviceBindingRootEnv] = root
	}
	bundlePath := path.Join(root, caBundleBindingName, caBundleFile)
	for _, env := range caBundleEnvs {
		if _, ok := opts.Env[env]; !ok {
			opts.Env[env] = bundlePath
		}
	}
	// Copy so neither f.Build.Mounts nor a caller's slice is modified.
	// On Linux, "z" relabels the directories for SELinux, without which the
	// build container cannot read them under Podman (or Docker with SELinux
	// enabled) on Fedora/RHEL. It is a no-op without SELinux, and safe here
	// because the directories are our own temporary ones, never a user path.
	opts.ContainerConfig.Volumes = append(slices.Clone(opts.ContainerConfig.Volumes),
		fmt.Sprintf("%s:%s:%s", caDir, path.Join(root, caBindingName), caBindingMountMode),
		fmt.Sprintf("%s:%s:%s", bundleDir, path.Join(root, caBundleBindingName), caBindingMountMode))
	return cleanup, nil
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
