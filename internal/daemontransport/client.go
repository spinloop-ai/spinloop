// Package daemontransport provides the HTTP transport used by local clients
// that reach a daemon over a Unix domain socket.
package daemontransport

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/spinloop-ai/spinloop/internal/daemon"
)

// LogicalBaseURL is the HTTP URL used when the actual transport is a Unix
// socket. It is not a TCP endpoint.
const LogicalBaseURL = "http://localhost"

// NewUnixClient builds an HTTP client that dials socketPath over UDS. Every
// client, including one with a bearer token, must pass the owner-only
// filesystem check so credentials cannot be sent to an impostor socket. The
// caller remains responsible for setting the Authorization header explicitly.
func NewUnixClient(socketPath string, timeout time.Duration) (*http.Client, error) {
	if !daemon.UnixSocketSupported() {
		return nil, fmt.Errorf("Unix domain sockets are unsupported on this platform")
	}
	if err := daemon.ValidateSocketPath(socketPath); err != nil {
		return nil, err
	}
	if err := daemon.CheckSocketOwnerOnly(socketPath); err != nil {
		return nil, err
	}
	if timeout <= 0 {
		return nil, fmt.Errorf("Unix socket client timeout must be positive")
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
		},
		// A nil Proxy deliberately disables HTTP_PROXY/HTTPS_PROXY/NO_PROXY.
		Proxy: nil,
	}
	client := &http.Client{Transport: transport, Timeout: timeout}
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return client, nil
}
