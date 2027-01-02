package functions_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	fn "knative.dev/func/pkg/functions"
	. "knative.dev/func/pkg/testing"
)

// RepositoriesTestRepo is the general-purpose example repository for most
// test.  Others do eist with specific test requirements that are mutually
// exclusive, such as manifest differences, and are specified inline to their
// requisite test.
const RepositoriesTestRepo = "repository.git"

// TestRepositories_List ensures the base case of listing
// repositories without error in the default scenario of builtin only.
func TestRepositories_List(t *testing.T) {
	root, rm := Mktemp(t)
	defer rm()

	client := fn.New(fn.WithRepositoriesPath(root)) // Explicitly empty

	rr, err := client.Repositories().List()
	if err != nil {
		t.Fatal(err)
	}
	// Assert contains only the default repo
	if len(rr) != 1 && rr[0] != fn.DefaultRepositoryName {
		t.Fatalf("Expected repository list '[%v]', got %v", fn.DefaultRepositoryName, rr)
	}
}

// TestRepositories_GetInvalid ensures that attempting to get an invalid repo
// results in error.
func TestRepositories_GetInvalid(t *testing.T) {
	client := fn.New(fn.WithRepositoriesPath("testdata/repositories"))

	// invalid should error
	_, err := client.Repositories().Get("invalid")
	if err == nil {
		t.Fatal("did not receive expected error getting invalid repository")
	}
}

// TestRepositories_Get ensures a repository can be accessed by name.
func TestRepositories_Get(t *testing.T) {
	skipIfNoGit(t) // see docs
	client := fn.New(fn.WithRepositoriesPath("testdata/repositories"))

	// valid should not error
	repo, err := client.Repositories().Get("customTemplateRepo")
	if err != nil {
		t.Fatal(err)
	}

	// valid should have expected name
	if repo.Name != "customTemplateRepo" {
		t.Fatalf("Expected 'customTemplateRepo', got: %v", repo.Name)
	}
}

// TestRepositories_All ensures repos are returned from
// .All accessor.  Tests both builtin and builtin+extensible cases.
func TestRepositories_All(t *testing.T) {
	skipIfNoGit(t) // see docs
	uri := ServeRepo(RepositoriesTestRepo, t)
	root, rm := Mktemp(t)
	defer rm()

	client := fn.New(fn.WithRepositoriesPath(root))

	// Assert initially only the default is included
	rr, err := client.Repositories().All()
	if err != nil {
		t.Fatal(err)
	}
	if len(rr) != 1 && rr[0].Name != fn.DefaultRepositoryName {
		t.Fatalf("Expected initial repo list to be only the default.  Got %v", rr)
	}

	// Add one
	_, err = client.Repositories().Add("", uri)
	if err != nil {
		t.Fatal(err)
	}

	// Get full list
	repositories, err := client.Repositories().All()
	if err != nil {
		t.Fatal(err)
	}

	// Assert it now includes both builtin and extended
	if len(repositories) != 2 ||
		repositories[0].Name != fn.DefaultRepositoryName ||
		repositories[1].Name != "repository" {
		t.Fatal("Repositories list does not pass shallow repository membership check")
	}
}

// TestRepositories_Add checks basic adding of a repository by URI.
func TestRepositories_Add(t *testing.T) {
	skipIfNoGit(t)                            // see docs
	uri := ServeRepo(RepositoriesTestRepo, t) // ./testdata/$RepositoriesTestRepo.git
	root, rm := Mktemp(t)                     // create and cd to a temp dir, returning path.
	defer rm()

	// Instantiate the client using the current temp directory as the
	// repositories' root location.
	client := fn.New(fn.WithRepositoriesPath(root))

	// Add the repository, explicitly specifying a name.  See other tests for
	// defaulting from repository names and manifest-defined name.
	if _, err := client.Repositories().Add("example", uri); err != nil {
		t.Fatal(err)
	}

	// Confirm the list now contains the name
	rr, err := client.Repositories().List()
	if err != nil {
		t.Fatal(err)
	}
	expected := []string{"default", "example"}
	if diff := cmp.Diff(expected, rr); diff != "" {
		t.Error("Repositories differed (-want, +got):", diff)
	}

	// assert a file exists at the location as well indicating it was added to
	// the filesystem, not just the list.
	if _, err := os.Stat(filepath.Join("example", "README.md")); os.IsNotExist(err) {
		t.Fatalf("Repository does not appear on disk as expected: %v", err)
	}
}

// TestRepositories_AddDefaultName ensures that repository name is optional,
// by default being set to the name of the repoisotory from the URI.
func TestRepositories_AddDeafultName(t *testing.T) {
	skipIfNoGit(t) // see docs
	// The test repository is the "base case" repo, which is a manifestless
	// repo meant to exemplify the simplest use case:  a repo with no metadata
	// that simply contains templates, grouped by runtime.  It therefore does
	// not have a manifest and the default name will therefore be the repo name
	uri := ServeRepo(RepositoriesTestRepo, t) // ./testdata/$RepositoriesTestRepo.git
	root, rm := Mktemp(t)
	defer rm()

	client := fn.New(fn.WithRepositoriesPath(root))

	name, err := client.Repositories().Add("", uri)
	if err != nil {
		t.Fatal(err)
	}

	// The name returned should be the repo name
	if name != "repository" {
		t.Fatalf("expected returned name '%v', got '%v'", RepositoriesTestRepo, name)
	}

	// The list of repositories should contain $RepositoriesTestRepo
	rr, err := client.Repositories().List()
	if err != nil {
		t.Fatal(err)
	}
	expected := []string{"default", "repository"}
	if diff := cmp.Diff(expected, rr); diff != "" {
		t.Error("Repositories differed (-want, +got):", diff)
	}
}

// TestRepositories_AddWithManifest ensures that a repository with
// a manifest wherein a default name is specified, is used as the name for the
// added repository when a name is not explicitly specified.
func TestRepositories_AddWithManifest(t *testing.T) {
	skipIfNoGit(t) // see docs
	// repository-b is meant to exemplify the use case of a repository which
	// defines a custom language pack and makes full use of the manifest.yaml.
	// The manifest.yaml is included which specifies things like custom templates
	// location and (appropos to this test) a default name/
	uri := ServeRepo("repository-a.git", t) // ./testdata/repository-a.git
	root, rm := Mktemp(t)
	defer rm()

	client := fn.New(fn.WithRepositoriesPath(root))

	name, err := client.Repositories().Add("", uri)
	if err != nil {
		t.Fatal(err)
	}

	// The name returned should be that defined in repository-b/manifest.yaml
	expectedName := "defaultName"
	if name != expectedName {
		t.Fatalf("expected returned name '%v', got '%v'", expectedName, name)
	}

	// The list should include the name
	rr, err := client.Repositories().List()
	if err != nil {
		t.Fatal(err)
	}
	expected := []string{"default", expectedName}
	if diff := cmp.Diff(expected, rr); diff != "" {
		t.Error("Repositories differed (-want, +got):", diff)
	}
}

// TestRepositories_AddExistingErrors ensures that adding a repository that
// already exists yields an error.
func TestRepositories_AddExistingErrors(t *testing.T) {
	skipIfNoGit(t) // see docs
	uri := ServeRepo(RepositoriesTestRepo, t)
	root, rm := Mktemp(t) // create and cd to a temp dir, returning path.
	defer rm()

	// Instantiate the client using the current temp directory as the
	// repositories' root location.
	client := fn.New(fn.WithRepositoriesPath(root))

	// Add twice.
	name := "example"
	if _, err := client.Repositories().Add(name, uri); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Repositories().Add(name, uri); err == nil {
		t.Fatalf("did not receive expected error adding an existing repository")
	}

	// assert repo named correctly
	rr, err := client.Repositories().List()
	if err != nil {
		t.Fatal(err)
	}
	if len(rr) != 2 || rr[1] != name {
		t.Fatalf("Expected '[%v]', got %v", name, rr)
	}

	// assert repo files exist
	if _, err := os.Stat(filepath.Join(name, "README.md")); os.IsNotExist(err) {
		t.Fatalf("Repository does not appear on disk as expected: %v", err)
	}
}

// TestRepositories_Rename ensures renaming a repository succeeds.
func TestRepositories_Rename(t *testing.T) {
	skipIfNoGit(t) // see docs
	uri := ServeRepo(RepositoriesTestRepo, t)
	root, rm := Mktemp(t) // create and cd to a temp dir, returning path.
	defer rm()

	// Instantiate the client using the current temp directory as the
	// repositories' root location.
	client := fn.New(fn.WithRepositoriesPath(root))

	// Add and Rename
	if _, err := client.Repositories().Add("foo", uri); err != nil {
		t.Fatal(err)
	}
	if err := client.Repositories().Rename("foo", "bar"); err != nil {
		t.Fatal(err)
	}

	// assert repo named correctly
	rr, err := client.Repositories().List()
	if err != nil {
		t.Fatal(err)
	}
	if len(rr) != 2 || rr[1] != "bar" {
		t.Fatalf("Expected '[bar]', got %v", rr)
	}

	// assert repo files exist
	if _, err := os.Stat(filepath.Join("bar", "README.md")); os.IsNotExist(err) {
		t.Fatalf("Repository does not appear on disk as expected: %v", err)
	}
}

// TestRepositories_Remove ensures that removing a repository by name
// removes it from the list and FS.
func TestRepositories_Remove(t *testing.T) {
	skipIfNoGit(t)                            // see docs
	uri := ServeRepo(RepositoriesTestRepo, t) // ./testdata/repository.git
	root, rm := Mktemp(t)                     // create and cd to a temp dir
	defer rm()

	// Instantiate the client using the current temp directory as the
	// repositories' root location.
	client := fn.New(fn.WithRepositoriesPath(root))

	// Add and Remove
	name := "example"
	if _, err := client.Repositories().Add(name, uri); err != nil {
		t.Fatal(err)
	}
	if err := client.Repositories().Remove(name); err != nil {
		t.Fatal(err)
	}

	// assert repo not in list
	rr, err := client.Repositories().List()
	if err != nil {
		t.Fatal(err)
	}
	if len(rr) != 1 {
		t.Fatalf("Expected repo list of len 1.  Got %v", rr)
	}

	// assert repo not on filesystem
	if _, err := os.Stat(name); !os.IsNotExist(err) {
		t.Fatalf("Repo %v still exists on filesystem.", name)
	}
}

// TestRepositories_URL ensures that a repository populates its URL member
// from the git repository's origin url (if it is a git repo and exists)
func TestRepositories_URL(t *testing.T) {
	skipIfNoGit(t) // see docs
	uri := ServeRepo(RepositoriesTestRepo, t)
	root, rm := Mktemp(t)
	defer rm()

	client := fn.New(fn.WithRepositoriesPath(root))

	// Add the test repo
	_, err := client.Repositories().Add("newrepo", uri)
	if err != nil {
		t.Fatal(err)
	}

	// Get the newly added repo
	r, err := client.Repositories().Get("newrepo")
	if err != nil {
		t.Fatal(err)
	}

	// Assert it includes the correct URL, including the refspec fragment
	if r.URL() != uri+"#master" {
		t.Fatalf("expected repository URL '%v#master', got '%v'", uri, r.URL())
	}
}

// TestRepositories_Missing ensures that a missing repositores directory
// does not cause an error unless it was explicitly set (zero value indicates
// no repos should be loaded from os).
// This may change in an upcoming release where the repositories directory
// will be created at the config path if it does not exist, but this requires
// first moving the defaulting path logic from CLI into the client lib.
func TestRepositories_Missing(t *testing.T) {
	// Client with no repositories path defined.
	client := fn.New()

	// Get all repositories
	_, err := client.Repositories().All()
	if err != nil {
		t.Fatal(err)
	}
}

// skipIfNoGit skips the test if there is no 'git' available in PATH.
//
// The 'go-git' dependency only has partial support for file:// paths.
// see: https://github.com/go-git/go-git/blob/master/COMPATIBILITY.md
// Therefore the "git" binary is used as a fallback.
//
// These file:// paths we rely on for cloning repositories from the
// inbuilt repositories.  Therefore, it is not a "pure-go" implementation
// of git.  This results in there being a hard dependency on the "git"
// program, which this library uses as a fallback.
// TODO: We can either 1) reimplement this functionality ourselves
// by capturing file:// paths and just copying the files (we don't need
// the git repository; just the files), 2) find a library which
// does actually implmement this part of git without relying on "git",
// 3) submit a patch upstream which implements this functionality.
// 4) At least submit a patch upstream allowing the path of the git bin
// to be specified when no PATH.
// Temporary workaround: Detect when this test is being run alongside
// the integration/e2e tests (which clear the environment), and skip.
func skipIfNoGit(t *testing.T) {
	// integration and e2e tests clear their environment in order to
	// obtain isolation.  If there is no 'git' available; skip the test.
	// Note that our libraries accept an environmental override for these
	// binaries (FUNC_E2E_GIT for example).  There is no such setting for
	// the go-git dependency.
	_, err := exec.LookPath("git")
	if err != nil {
		t.Skip("No 'git' found in path. Skipping test.")
	}
}

// TestRepositories_PathTraversalRejected ensures Add, Rename, and Remove reject
// directory traversal, path separators, empty names, and reserved names so
// operations cannot escape the configured repositories root.
func TestRepositories_PathTraversalRejected(t *testing.T) {
	parent := t.TempDir()
	reposRoot := filepath.Join(parent, "repos")
	outsideDir := filepath.Join(parent, "outside")
	if err := os.MkdirAll(reposRoot, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(outsideDir, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("keep"), 0644); err != nil {
		t.Fatal(err)
	}

	// Create a valid repo directory inside reposRoot for Rename tests.
	if err := os.MkdirAll(filepath.Join(reposRoot, "validrepo"), 0755); err != nil {
		t.Fatal(err)
	}

	client := fn.New(fn.WithRepositoriesPath(reposRoot))

	invalidNames := []string{
		".",
		"..",
		"../outside",
		"..\\outside",
		"a/b",
		"a\\b",
		" ",
		"default",
	}

	for _, name := range invalidNames {
		t.Run("Remove/"+name, func(t *testing.T) {
			err := client.Repositories().Remove(name)
			if err == nil {
				t.Fatalf("expected error removing %q, got nil", name)
			}
			if _, statErr := os.Stat(sentinel); statErr != nil {
				t.Fatalf("sentinel outside repositories root was affected: %v", statErr)
			}
			if _, statErr := os.Stat(reposRoot); statErr != nil {
				t.Fatalf("repositories root was affected: %v", statErr)
			}
		})

		t.Run("RenameFrom/"+name, func(t *testing.T) {
			if err := client.Repositories().Rename(name, "target"); err == nil {
				t.Fatalf("expected error renaming from %q, got nil", name)
			}
		})

		t.Run("RenameTo/"+name, func(t *testing.T) {
			if err := client.Repositories().Rename("validrepo", name); err == nil {
				t.Fatalf("expected error renaming to %q, got nil", name)
			}
		})

		t.Run("Add/"+name, func(t *testing.T) {
			_, err := client.Repositories().Add(name, "file://"+filepath.ToSlash(reposRoot))
			if err == nil {
				t.Fatalf("expected error adding %q, got nil", name)
			}
		})
	}
}

// TestRepositories_AddManifestTraversalRejected ensures a repository whose
// manifest.yaml declares a traversal or reserved name cannot write outside the
// repositories root.
func TestRepositories_AddManifestTraversalRejected(t *testing.T) {
	parent := t.TempDir()
	reposRoot := filepath.Join(parent, "repos")
	srcRepo := filepath.Join(parent, "malicious-src")
	if err := os.MkdirAll(reposRoot, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(srcRepo, 0755); err != nil {
		t.Fatal(err)
	}

	client := fn.New(fn.WithRepositoriesPath(reposRoot))
	uri := "file://" + filepath.ToSlash(srcRepo)

	for _, manifestName := range []string{"../escaped", "..", ".", "sub/dir", "default"} {
		manifest := "name: " + manifestName + "\n"
		if err := os.WriteFile(filepath.Join(srcRepo, "manifest.yaml"), []byte(manifest), 0644); err != nil {
			t.Fatal(err)
		}

		_, err := client.Repositories().Add("", uri)
		if err == nil {
			t.Fatalf("expected error for manifest name %q, got nil", manifestName)
		}
		if !strings.Contains(err.Error(), "invalid repository name") && !strings.Contains(err.Error(), "reserved") {
			t.Fatalf("unexpected error for manifest name %q: %v", manifestName, err)
		}
	}

	if _, err := os.Stat(filepath.Join(parent, "escaped")); !os.IsNotExist(err) {
		t.Fatalf("traversal target directory should not exist outside repositories root")
	}
}
