package functions

import (
	"context"
	"net"
	"syscall"
)

// soExclusiveAddrUse is SO_EXCLUSIVEADDRUSE from winsock2.h, which the syscall
// package does not define.
const soExclusiveAddrUse = ^syscall.SO_REUSEADDR

// listenAllInterfaces listens on the port on every interface, failing if it is
// in use on any of them. Windows otherwise allows a wildcard bind alongside a
// listener on a specific address such as 127.0.0.1, so exclusive use of the
// port is requested.
func listenAllInterfaces(port string) (net.Listener, error) {
	lc := net.ListenConfig{
		Control: func(_, _ string, c syscall.RawConn) error {
			var optErr error
			if err := c.Control(func(fd uintptr) {
				optErr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, soExclusiveAddrUse, 1)
			}); err != nil {
				return err
			}
			return optErr
		},
	}
	return lc.Listen(context.Background(), "tcp", ":"+port)
}
