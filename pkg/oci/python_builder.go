package oci

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	slashpath "path"
	"path/filepath"
	"regexp"
	"runtime"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	fn "knative.dev/func/pkg/functions"
)

// pythonBaseRepo holds the python base images. It is the AWS mirror of the
// Docker official images, so builds do not pull from docker.io and are not
// subject to its rate limits. See issue #2720.
const pythonBaseRepo = "public.ecr.aws/docker/library/python"

var defaultPythonBase = pythonBaseRepo + ":3.13-slim"

type pythonBuilder struct{}

func (b pythonBuilder) Base(customBase string) string {
	if customBase != "" {
		return customBase
	}
	cmd := exec.Command(pythonCmd(), "-V")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return defaultPythonBase
	}
	re := regexp.MustCompile(`Python (\d+\.\d+)\.\d+`)
	subMatches := re.FindSubmatch(out)
	if len(subMatches) != 2 {
		return defaultPythonBase
	}
	return fmt.Sprintf("%s:%s-slim", pythonBaseRepo, subMatches[1])
}

// Configure gives the python builder a chance to mutate the final
// ConfigFile that will be used when building the template.
func (b pythonBuilder) Configure(_ buildJob, _ v1.Platform, cf v1.ConfigFile) (v1.ConfigFile, error) {
	// The image path mirrors buildJob.buildDir with Linux separators.
	var (
		svcPath       = slashpath.Join("/func", fn.RunDataDir, fn.BuildDir)
		pythonPathEnv = fmt.Sprintf("PYTHONPATH=%v/lib", svcPath)
		mainPath      = fmt.Sprintf("%v/service/main.py", svcPath)
		listenAddrEnv = "LISTEN_ADDRESS=[::]:8080"
	)

	cf.Config.Env = append(cf.Config.Env, pythonPathEnv, listenAddrEnv)
	cf.Config.Cmd = []string{"python", mainPath}
	return cf, nil
}

func (b pythonBuilder) WriteShared(job buildJob) (layers []imageLayer, err error) {
	var desc v1.Descriptor
	var layer v1.Layer

	// Create venv
	if job.verbose {
		fmt.Printf("python -m venv .venv\n")
	}
	cmd := exec.CommandContext(job.ctx, pythonCmd(), "-m", "venv", ".venv")
	cmd.Dir = job.buildDir()
	cmd.Stderr = os.Stderr
	cmd.Stdout = os.Stdout
	if err = cmd.Run(); err != nil {
		return
	}

	venvPython := venvPythonCmd()

	// Upgrade pip
	if job.verbose {
		fmt.Printf("%s -m pip install --upgrade pip\n", venvPython)
	}
	cmd = exec.CommandContext(job.ctx, venvPython, "-m", "pip", "install", "--upgrade", "pip")
	cmd.Dir = job.buildDir()
	cmd.Stderr = os.Stderr
	cmd.Stdout = os.Stdout
	if err = cmd.Run(); err != nil {
		return
	}

	// Install Dependencies of the current project into ./lib
	// In the scaffolding directory.
	if job.verbose {
		fmt.Printf("%s -m pip install . --target lib\n", venvPython)
	}
	cmd = exec.CommandContext(job.ctx, venvPython, "-m", "pip", "install", ".", "--target", "lib")
	cmd.Dir = job.buildDir()
	cmd.Stderr = os.Stderr
	cmd.Stdout = os.Stdout
	if err = cmd.Run(); err != nil {
		return
	}

	// Tar up the now-final build directory
	source := job.buildDir()
	target := filepath.Join(job.buildDir(), "lib.tar.gz")
	if err = newPythonLibTarball(job, source, target); err != nil {
		return
	}

	// Layer
	if layer, err = tarball.LayerFromFile(target); err != nil {
		return
	}

	// Descriptor
	if desc, err = newDescriptor(layer); err != nil {
		return
	}

	// Blob
	blob := filepath.Join(job.blobsDir(), desc.Digest.Hex)
	if job.verbose {
		fmt.Printf("mv %v %v\n", rel(job.buildDir(), target), rel(job.buildDir(), blob))
	}
	if err = os.Rename(target, blob); err != nil {
		return
	}

	return []imageLayer{{Descriptor: desc, Layer: layer}}, nil
}

func newPythonLibTarball(job buildJob, root, target string) error {
	// Create a tarball of the "build directory"
	// when extracted, it's root will be /func
	// all files within should have path prefix .func/build

	targetFile, err := os.Create(target) // final .tar.gz
	if err != nil {
		return err
	}
	defer targetFile.Close()

	gw := gzip.NewWriter(targetFile)
	defer gw.Close()

	tw := tar.NewWriter(gw)
	defer tw.Close()

	return filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// TODO:
		// This is not ideal because we have to explicitly ignore the
		// oci and venv directories from being tarred and the tar from itself.
		// In hindsight, it would have been better to have the "build"
		// directory contain two sub-directories:
		// ./dist  -  the scaffolding, libraries and link to the source code.
		// ./container  -  the final OCI container.
		if path == job.ociDir() {
			return filepath.SkipDir
		}
		if path == filepath.Join(root, ".venv") {
			return filepath.SkipDir
		}
		if path == target {
			return nil
		}

		lnk := "" // if link, this will be used as the target
		if info.Mode()&fs.ModeSymlink != 0 {
			if lnk, err = validatedLinkTarget(job.function.Root, path); err != nil {
				return err
			}
		}

		// The image is Linux, so the link target needs forward slashes.
		header, err := tar.FileInfoHeader(info, filepath.ToSlash(lnk))
		if err != nil {
			return err
		}

		// The relative path from the function's root to the file
		relPath, err := filepath.Rel(job.function.Root, path)
		if err != nil {
			return err
		}
		header.Name = slashpath.Join("/func/", filepath.ToSlash(relPath))
		header.Uid = DefaultUid
		header.Gid = DefaultGid
		// Normalize permissions so the image works on platforms that run
		// containers with an arbitrary UID (e.g. OpenShift's restricted SCC).
		// The on-disk mode is not portable: e.g. the build directory is created
		// with 0774 which, under the default umask 022, becomes 0754 - stripping
		// the traverse bit for group/other and making /func/.func/build/... only
		// accessible to UID DefaultUid. Directories and executables get 0755,
		// regular files 0644, so any UID (in group 0 or otherwise) can read them.
		if info.IsDir() || info.Mode()&0o111 != 0 {
			header.Mode = (header.Mode & ^int64(fs.ModePerm)) | 0o755
		} else {
			header.Mode = (header.Mode & ^int64(fs.ModePerm)) | 0o644
		}
		if err := tw.WriteHeader(header); err != nil {
			return err
		}
		if !info.Mode().IsRegular() { //nothing more to do for non-regular
			return nil
		}

		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()

		_, err = io.Copy(tw, file)
		return err
	})
}

func (b pythonBuilder) WritePlatform(ctx buildJob, p v1.Platform) (layers []imageLayer, err error) {
	return []imageLayer{}, nil
}

func pythonCmd() string {
	_, err := exec.LookPath("python")
	if err != nil {
		return "python3"
	}
	return "python"
}

// venvPythonCmd returns the interpreter of the .venv virtual environment,
// relative to the build directory.
func venvPythonCmd() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(".venv", "Scripts", "python.exe")
	}
	return filepath.Join(".venv", "bin", "python")
}
