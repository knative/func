package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/buildpacks/pack/builder"
	"github.com/buildpacks/pack/pkg/dist"
	"gotest.tools/v3/assert"
)

// Paketo's package.toml has its own [buildpack] table since
// java-native-image v14.14.2. Appending a second one stopped every builder
// update with "Key 'buildpack' has already been defined".
func TestReadPackageConfig(t *testing.T) {
	const rest = `
[[dependencies]]
uri = 'docker://docker.io/paketobuildpacks/ca-certificates:3.14.8'

[[dependencies]]
uri = 'docker://docker.io/paketobuildpacks/maven:6.20.10'

[[targets]]
os = 'linux'
arch = 'amd64'
`
	for name, src := range map[string]string{
		"without [buildpack]": rest,
		"with [buildpack]":    "[buildpack]\nuri = 'build/buildpack.tgz'\n" + rest,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			packageDir := filepath.Join(dir, "out")
			assert.NilError(t, os.Mkdir(packageDir, 0755))
			packageToml := filepath.Join(dir, "package.toml")
			assert.NilError(t, os.WriteFile(packageToml, []byte(src), 0644))

			cfg, err := readPackageConfig(packageToml, packageDir)
			assert.NilError(t, err)
			assert.Equal(t, cfg.Buildpack.URI, packageDir)
			assert.Equal(t, cfg.Platform.OS, "linux")
			assert.Equal(t, len(cfg.Dependencies), 2)
			assert.Equal(t, len(cfg.Targets), 1)
		})
	}
}

// TestAddRustBuildpack ensures the Rust group runs the Paketo CA Certificates
// buildpack, optional and at a pinned version, ahead of the Rust buildpack,
// and that both are added to the builder.
func TestAddRustBuildpack(t *testing.T) {
	var cfg builder.Config
	cfg.Order = dist.Order{{Group: []dist.ModuleRef{{ModuleInfo: dist.ModuleInfo{ID: "paketo-buildpacks/go"}}}}}

	addRustBuildpack(&cfg)

	assert.Equal(t, len(cfg.Order), 2)
	assert.Equal(t, cfg.Order[1].Group[0].ID, "paketo-buildpacks/go") // existing groups are kept, after Rust
	rust := cfg.Order[0].Group
	assert.Equal(t, len(rust), 2)
	assert.Equal(t, rust[0].ID, "paketo-buildpacks/ca-certificates")
	assert.Equal(t, rust[0].Version, rustCACertificatesVersion)
	assert.Assert(t, rust[0].Optional)
	assert.Equal(t, rust[1].ID, "paketo-community/rust")
	assert.Assert(t, !rust[1].Optional)

	uris := map[string]string{}
	for _, bp := range cfg.Buildpacks {
		uris[bp.ID+"@"+bp.Version] = bp.URI
	}
	assert.Equal(t, uris["paketo-buildpacks/ca-certificates@"+rustCACertificatesVersion],
		"docker://docker.io/paketobuildpacks/ca-certificates:"+rustCACertificatesVersion)
	assert.Equal(t, uris["paketo-community/rust@0.65.0"], "docker://docker.io/paketocommunity/rust:0.65.0")
}
