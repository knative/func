package functions

import (
	"context"
	"net"
	"syscall"
)

// listenAllInterfaces listens on the port on every interface, failing if it is
// in use on any of them. Go sets SO_REUSEADDR on listeners, with which macOS
// allows a wildcard bind alongside a listener on a specific address such as
// 127.0.0.1, so it is cleared before binding.
func listenAllInterfaces(port string) (net.Listener, error) {
	lc := net.ListenConfig{
		Control: func(_, _ string, c syscall.RawConn) error {
			var optErr error
			if err := c.Control(func(fd uintptr) {
				optErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 0)
			}); err != nil {
				return err
			}
			return optErr
		},
	}
	return lc.Listen(context.Background(), "tcp", ":"+port)
}
