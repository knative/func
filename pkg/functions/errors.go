package functions

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrEnvironmentNotFound       = errors.New("environment not found")
	ErrFunctionNotFound          = errors.New("function not found")
	ErrInvalidExpose             = errors.New("invalid expose value")
	ErrMismatchedName            = errors.New("name passed the function source")
	ErrNameRequired              = errors.New("name required")
	ErrNamespaceRequired         = errors.New("namespace required")
	ErrNotBuilt                  = errors.New("not built")
	ErrNotRunning                = errors.New("function not running")
	ErrNotDeployed               = errors.New("function not deployed")
	ErrRepositoriesNotDefined    = errors.New("custom template repositories location not specified")
	ErrRepositoryNotFound        = errors.New("repository not found")
	ErrRootRequired              = errors.New("function root path is required")
	ErrRuntimeNotFound           = errors.New("language runtime not found")
	ErrRuntimeRequired           = errors.New("language runtime required")
	ErrTemplateMissingRepository = errors.New("template name missing repository prefix")
	ErrTemplateNotFound          = errors.New("template not found")
	ErrTemplatesNotFound         = errors.New("templates path (runtimes) not found")
	ErrContextCanceled           = errors.New("the operation was canceled")

	// TODO: change the wording of this error to not be CLI-specific;
	// eg "registry required".  Then catch the error in the CLI and add the
	// cli-specific usage hints there
	ErrRegistryRequired = errors.New("registry required")

	// ErrPlatformNotSupported is returned when a platform is specified for a builder that doesn't support it
	ErrPlatformNotSupported = errors.New("platform not supported by builder")

	// ErrConflictingImageAndRegistry is returned when both --image and --registry flags are explicitly provided
	ErrConflictingImageAndRegistry = errors.New("both --image and --registry flags provided")

	// ErrMismatchedCredentials is returned when --username or --password is provided without the other
	ErrMismatchedCredentials = errors.New("--username and --password must be provided together")

	// ErrConflictingCredentials is returned when --token is provided together with --username or --password
	ErrConflictingCredentials = errors.New("--token cannot be combined with --username or --password")

	// ErrInvalidDomain is returned when a domain name doesn't meet DNS subdomain requirements
	ErrInvalidDomain = errors.New("invalid domain")

	// ErrInvalidKubeconfig is returned when the kubeconfig file path is invalid or inaccessible
	ErrInvalidKubeconfig = errors.New("invalid kubeconfig")

	// ErrClusterNotAccessible is returned when cluster connection fails (network, auth, etc)
	ErrClusterNotAccessible = errors.New("cluster not accessible")

	// ErrInvalidNamespace is returned when a namespace name doesn't meet Kubernetes naming requirements
	ErrInvalidNamespace = errors.New("invalid namespace")

	// ErrInvalidRegistry is returned when a registry format is invalid
	ErrInvalidRegistry = errors.New("invalid registry")

	// ErrNotHandled is returned when a handler (describer, remover, ...) was not responsible for the function
	ErrNotHandled = errors.New("describer does not handle this function")
)

// ErrNotInitialized indicates that a function is uninitialized
type ErrNotInitialized struct {
	Path string
}

func NewErrNotInitialized(path string) error {
	return &ErrNotInitialized{Path: path}
}

func (e ErrNotInitialized) Error() string {
	if e.Path == "" {
		return "function is not initialized"
	}
	return fmt.Sprintf("'%s' does not contain an initialized function", e.Path)
}

// ErrRuntimeNotRecognized indicates a runtime which is not in the set of
// those known.
type ErrRuntimeNotRecognized struct {
	Runtime string
}

func (e ErrRuntimeNotRecognized) Error() string {
	return fmt.Sprintf("the %q runtime is not recognized", e.Runtime)
}

// ErrRunnerNotImplemented indicates the feature is not available for the
// requested runtime.
type ErrRunnerNotImplemented struct {
	Runtime string
}

func (e ErrRunnerNotImplemented) Error() string {
	return fmt.Sprintf("the %q runtime may only be run containerized.", e.Runtime)
}

type ErrRunTimeout struct {
	Timeout time.Duration
}

func (e ErrRunTimeout) Error() string {
	return fmt.Sprintf("timed out waiting for function to be ready for %s", e.Timeout)
}

type ErrEnvNotExist struct {
	Name string
}

func (e ErrEnvNotExist) Error() string {
	return fmt.Sprintf("environment variable %q does not exist", e.Name)
}

// ErrPortUnavailableError indicates that a port cannot be bound
type ErrPortUnavailableError struct {
	Port string
	Err  error
}

func (e *ErrPortUnavailableError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("port %s is not available: %v", e.Port, e.Err)
	}
	return fmt.Sprintf("port %s is not available", e.Port)
}

func (e *ErrPortUnavailableError) Unwrap() error {
	return e.Err
}

// IsPermissionDenied checks if the underlying error is a permission error
func (e *ErrPortUnavailableError) IsPermissionDenied() bool {
	if e.Err == nil {
		return false
	}
	errStr := strings.ToLower(e.Err.Error())
	return strings.Contains(errStr, "permission denied") ||
		strings.Contains(errStr, "access denied") ||
		strings.Contains(errStr, "operation not permitted")
}
