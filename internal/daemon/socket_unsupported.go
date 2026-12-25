//go:build !darwin && !dragonfly && !freebsd && !illumos && !linux && !netbsd && !openbsd

package daemon

import (
	"fmt"
	"net"
)

// UnixSocketSupported reports whether this platform provides filesystem Unix
// sockets for listeners and clients.
func UnixSocketSupported() bool { return false }

// ListenUnix reports the platform limitation rather than silently opening TCP.
func ListenUnix(path, _ string) (net.Listener, error) {
	return nil, fmt.Errorf("Unix domain sockets are unsupported on this platform; use --api-addr or --loopback")
}

// CheckSocketOwnerOnly reports the same platform limitation to clients.
func CheckSocketOwnerOnly(path string) error {
	return fmt.Errorf("Unix domain sockets are unsupported on this platform")
}

// AcquireDaemonLock is a no-op on platforms without UDS, where the existing
// TCP daemon behaviour is unchanged.
func AcquireDaemonLock(_ string) (func(), error) {
	return func() {}, nil
}
