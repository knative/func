//go:build !windows

package k8s

import (
	"errors"
	"syscall"
)

// isConnectionRefused reports whether err is a refused connection.
func isConnectionRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED)
}
