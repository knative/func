//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// REMOTE TESTS
// Tests related to invoking processes remotely (in-cluster).
// All remote tests presume the cluster has Tekton installed.
// ---------------------------------------------------------------------------

// TestRemote_Deploy ensures that the default action of running a remote
// build succeeds:  uploading local source code to the cluster for build and
// deploy in-cluster.
//
//	func deploy --remote
func TestRemote_Deploy(t *testing.T) {
	name := "func-e2e-test-remote-deploy"
	_ = fromCleanEnv(t, name)

	if err := newCmd(t, "init", "-l=go").Run(); err != nil {
		t.Fatal(err)
	}
	if err := newCmd(t, "deploy", "--remote", "--builder=pack", fmt.Sprintf("--registry=%s", Registry)).Run(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		clean(t, name, Namespace)
	}()

	if !waitFor(t, functionURL(t, name)) {
		t.Fatal("function did not deploy correctly")
	}
}

// fromCleanRemoteEnv is fromCleanEnv for a function whose name its
// repository sets, so every builder's run deploys the same function. It
// deletes one an earlier run left deployed, as when FUNC_E2E_CLEAN is off
// or that run failed before its cleanup: a run must not start on the
// deployment of the run before it. The first run finds nothing to delete;
// that error is expected.
func fromCleanRemoteEnv(t *testing.T, name string) {
	t.Helper()
	_ = fromCleanEnv(t, name)
	_ = newCmd(t, "delete", name, "--namespace", Namespace).Run()
}

// TestRemote_Source ensures a remote build can be triggered which pulls
// source from a remote repository, with no local copy of the function. Its
// management is disabled, so it deploys with no Function CR.
//
//	func deploy --remote --source={url} --registry={} --builder={pack|s2i} --management-disabled
func TestRemote_Source(t *testing.T) {
	name := "func-e2e-test-remote-source"
	for _, builder := range []string{"pack", "s2i"} {
		t.Run(builder, func(t *testing.T) {
			fromCleanRemoteEnv(t, name)

			// Trigger the deploy from an empty directory: the function is read from
			// the repository. A function whose management is disabled deploys as a
			// plain service, with no Function CR for func-operator to act on.
			if err := newCmd(t, "deploy", "--remote",
				"--source", "https://github.com/functions-dev/func-e2e-tests",
				"--registry", Registry,
				"--builder", builder,
				"--management-disabled",
			).Run(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				clean(t, name, Namespace)
			}()

			if !waitFor(t, functionURL(t, name), withContentMatch(name)) {
				t.Fatal("function did not deploy correctly")
			}
			assertNoFunctionCR(t, name)
		})
	}
}

// TestRemote_Ref ensures a remote build can be triggered which pulls
// source from a specific reference (branch/tag) of a remote repository.
// The function's metadata (name, runtime, etc) is read from that reference,
// so no local checkout is involved. The Function CR points at that reference.
//
//	func deploy --remote --source={url} --revision={ref} --registry={} --builder={pack|s2i}
func TestRemote_Ref(t *testing.T) {
	name := "func-e2e-test-remote-ref"
	for _, builder := range []string{"pack", "s2i"} {
		t.Run(builder, func(t *testing.T) {
			fromCleanRemoteEnv(t, name)

			// Trigger the deploy
			if err := newCmd(t, "deploy", "--remote",
				"--source", "https://github.com/functions-dev/func-e2e-tests",
				"--revision", name,
				"--registry", Registry,
				"--builder", builder,
			).Run(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				clean(t, name, Namespace)
			}()

			if !waitFor(t, functionURL(t, name),
				withContentMatch(name)) {
				t.Fatal("function did not deploy correctly")
			}
			assertFunctionCR(t, name, "https://github.com/functions-dev/func-e2e-tests", name, ".")
		})
	}
}

// TestRemote_Dir ensures that remote builds can be instructed to build and
// deploy a function located in a subdirectory of the repository. The
// function's metadata is read from that subdirectory, at which the Function
// CR points. Deleting the function deletes its Function CR.
//
//	func deploy --remote --source-dir={subdir} --source={url} --builder={pack|s2i}
func TestRemote_Dir(t *testing.T) {
	name := "func-e2e-test-remote-dir"
	for _, builder := range []string{"pack", "s2i"} {
		t.Run(builder, func(t *testing.T) {
			fromCleanRemoteEnv(t, name)

			// Trigger the deploy
			if err := newCmd(t, "deploy", "--remote",
				"--source", "https://github.com/functions-dev/func-e2e-tests",
				"--source-dir", name,
				"--registry", Registry,
				"--builder", builder,
			).Run(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				clean(t, name, Namespace)
			}()

			if !waitFor(t, functionURL(t, name),
				withContentMatch(name)) {
				t.Fatal("function did not deploy correctly")
			}
			assertFunctionCR(t, name, "https://github.com/functions-dev/func-e2e-tests", "", name)

			if err := newCmd(t, "delete", name, "--namespace", Namespace).Run(); err != nil {
				t.Fatal(err)
			}
			assertNoFunctionCR(t, name)
		})
	}
}

// TestRemote_Deploy_InClusterRegistry ensures that the in-cluster dialer
// tunneling path works correctly by using the cluster-internal registry URL.
//
//	func deploy --remote --registry=registry.default.svc.cluster.local:5000/func
func TestRemote_Deploy_InClusterRegistry(t *testing.T) {
	name := "func-e2e-test-remote-incluster"
	_ = fromCleanEnv(t, name)

	if err := newCmd(t, "init", "-l=go").Run(); err != nil {
		t.Fatal(err)
	}
	if err := newCmd(t, "deploy", "--remote", "--builder=pack", "--registry=registry.default.svc.cluster.local:5000/func").Run(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		clean(t, name, Namespace)
	}()

	if !waitFor(t, functionURL(t, name)) {
		t.Fatal("function did not deploy correctly")
	}
}

// TestRemote_Update ensures that redeploying via the remote/Tekton path after
// changing the function's source code actually serves the new code. This is the
// remote analogue of TestCore_Update / TestMatrix_Python_Update, which only cover
// the local build+deploy path.
//
//	func deploy --remote --builder=pack
func TestRemote_Update(t *testing.T) {
	name := "func-e2e-test-remote-update"
	root := fromCleanEnv(t, name)

	// create
	if err := newCmd(t, "init", "-l=go").Run(); err != nil {
		t.Fatal(err)
	}

	// initial remote build + deploy
	if err := newCmd(t, "deploy", "--remote", "--builder=pack", fmt.Sprintf("--registry=%s", Registry)).Run(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		clean(t, name, Namespace)
	}()
	url := functionURL(t, name)
	if !waitFor(t, url, withWaitTimeout(5*time.Minute)) {
		t.Fatal("function did not deploy correctly")
	}

	// update: rewrite the handler to return a new response body
	update := `
	package function
	import "fmt"
	import "net/http"
	type Function struct{}
	func New() *Function { return &Function{} }
	func (f *Function) Handle(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, "UPDATED")
	}
	`
	if err := os.WriteFile(filepath.Join(root, "function.go"), []byte(update), 0644); err != nil {
		t.Fatal(err)
	}

	// redeploy via the remote path
	if err := newCmd(t, "deploy", "--remote", "--builder=pack", fmt.Sprintf("--registry=%s", Registry)).Run(); err != nil {
		t.Fatal(err)
	}
	if !waitFor(t, url,
		withContentMatch("UPDATED"),
		withWaitTimeout(5*time.Minute)) {
		t.Fatal("function did not update correctly via remote redeploy")
	}
}
