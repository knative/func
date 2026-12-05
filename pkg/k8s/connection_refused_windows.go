package k8s

import (
	"errors"
	"syscall"

	"golang.org/x/sys/windows"
)

// isConnectionRefused reports whether err is a refused connection. Windows
// reports it as WSAECONNREFUSED, which does not match syscall.ECONNREFUSED.
func isConnectionRefused(err error) bool {
	return errors.Is(err, windows.WSAECONNREFUSED) || errors.Is(err, syscall.ECONNREFUSED)
}
