package daemon

import (
	"context"
	"net"
	"net/http"
)

type unixTransportKey struct{}
type shutdownContextKey struct{}

// WithShutdown marks a request that arrived while the daemon is shutting down.
// The daemon handler uses the marker to reject it through the normal JSON and
// logging middleware rather than bypassing those guarantees in the CLI.
func WithShutdown(ctx context.Context) context.Context {
	return context.WithValue(ctx, shutdownContextKey{}, true)
}

// ShutdownRequested reports whether the request was marked during shutdown.
func ShutdownRequested(r *http.Request) bool {
	marked, _ := r.Context().Value(shutdownContextKey{}).(bool)
	return marked
}

// UnixConnContext marks a connection accepted by a listener that has already
// passed the owner-only socket checks. It matches http.Server.ConnContext.
func UnixConnContext(ctx context.Context, _ net.Conn) context.Context {
	return context.WithValue(ctx, unixTransportKey{}, true)
}

func requestFromUnix(r *http.Request) bool {
	marked, _ := r.Context().Value(unixTransportKey{}).(bool)
	return marked
}

// requestLocal identifies transports that are local to the daemon host. UDS
// locality comes from the connection marker, never from RemoteAddr text.
func requestLocal(r *http.Request) bool {
	if requestFromUnix(r) {
		return true
	}
	return requestLoopback(r)
}

func requestRemote(r *http.Request) string {
	if requestFromUnix(r) {
		return "unix"
	}
	return r.RemoteAddr
}
