//go:build !windows && !darwin

package functions

import "net"

// listenAllInterfaces listens on the port on every interface, failing if it is
// in use on any of them.
func listenAllInterfaces(port string) (net.Listener, error) {
	return net.Listen("tcp", ":"+port)
}
