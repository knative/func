package main

import (
	"os"
	"path/filepath"
	"testing"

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
