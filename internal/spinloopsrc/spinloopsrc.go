// Package spinloopsrc resolves and fetches a Spinloop-family reference — the
// Spinloop file itself or a PRESET — that may name either a local filesystem
// path or an http(s) URL.
//
// It is the one place these references dispatch between local disk and the
// network, so every call site (the Spinloop path itself in readSpinloop, the
// PRESET in serve.go and cloud.go) resolves and fetches a relative reference
// the same way regardless of which kind of source named it.
package spinloopsrc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ErrNotFound wraps a 404 response from a remote fetch, the URL analogue of
// os.IsNotExist for a local path — callers that already tolerate a missing
// local file (a Spinloop or PRESET that may not exist yet, say) can tolerate
// its URL-sourced equivalent the same way, with errors.Is.
var ErrNotFound = errors.New("not found")

// IsURL reports whether ref names a remote resource fetched over HTTP, rather
// than a local filesystem path. Only http:// and https:// are recognized.
func IsURL(ref string) bool {
	return strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://")
}

// Resolve joins ref against base, which may itself be a local path or a URL:
//
//   - ref is already absolute (a URL, or an absolute local path) — returned
//     unchanged, regardless of what base is. This lets a local Spinloop name a
//     PRESET that is itself a URL, and a URL-sourced Spinloop name one that is
//     an absolute local path.
//   - base is a URL — ref resolves against it the way a relative link resolves
//     against a base document: base's own last path segment is dropped.
//   - otherwise — ref resolves as a filesystem path joined against base's own
//     directory, the rule PRESET has always used.
func Resolve(base, ref string) (string, error) {
	if err := ValidateReference(base); err != nil {
		return "", err
	}
	if err := ValidateReference(ref); err != nil {
		return "", err
	}
	if IsURL(ref) || filepath.IsAbs(ref) {
		return ref, nil
	}
	if IsURL(base) {
		baseURL, err := url.Parse(base)
		if err != nil {
			return "", unsafeReference("malformed base URL")
		}
		refURL, err := url.Parse(ref)
		if err != nil {
			return "", unsafeReference("malformed relative reference")
		}
		return baseURL.ResolveReference(refURL).String(), nil
	}
	return filepath.Join(filepath.Dir(base), ref), nil
}

// fetchTimeout bounds a single remote fetch. This is not backing interactive
// tab-completion (unlike internal/discovery's shorter timeout), so it affords
// a slower third-party host serving a static file.
const fetchTimeout = 15 * time.Second

// maxFetchSize caps how much of a response body Fetch reads. Every reference
// this package fetches — a Spinloop, a preset .ini — is a small,
// hand-editable text file, so this is generous headroom, not a tight limit.
const maxFetchSize = 1 << 20 // 1 MiB

var errRedirectRefused = errors.New("redirects are not allowed")

var client = &http.Client{Timeout: fetchTimeout}

// fetchError keeps the underlying error available for errors.Is and timeout
// checks without formatting its text: net/url errors can contain the complete
// request URL, including credentials or a canary in its path.
type fetchError struct {
	origin string
	reason string
	cause  error
}

func (e *fetchError) Error() string {
	return fmt.Sprintf("fetching %s: %s", e.origin, e.reason)
}

func (e *fetchError) Unwrap() error { return e.cause }

// Fetch reads ref's content with the same size bound for local files and HTTP
// responses. A non-2xx status, redirect, timeout, or oversized input is an
// error. All remote diagnostics use only the URL origin.
func Fetch(ref string) ([]byte, error) {
	if err := ValidateReference(ref); err != nil {
		return nil, err
	}
	if !IsURL(ref) {
		return fetchLocal(ref)
	}
	return fetchRemote(ref)
}

// fetchLocal bounds both the stat and read sides of a local source. The stat
// rejects a known oversized file before allocating its contents; the limited
// read also catches a file that grows after the stat.
func fetchLocal(ref string) ([]byte, error) {
	file, err := os.Open(ref)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > maxFetchSize {
		return nil, fmt.Errorf("local source exceeds %d bytes", maxFetchSize)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxFetchSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFetchSize {
		return nil, fmt.Errorf("local source exceeds %d bytes", maxFetchSize)
	}
	return data, nil
}

func fetchRemote(ref string) ([]byte, error) {
	resp, err := remoteClient().Get(ref)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, newFetchError(ref, err, "request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("fetching %s: HTTP %d: %w", diagnosticOrigin(ref), resp.StatusCode, ErrNotFound)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("fetching %s: HTTP %d", diagnosticOrigin(ref), resp.StatusCode)
	}
	if resp.ContentLength > maxFetchSize {
		return nil, fmt.Errorf("fetching %s: response exceeds %d bytes", diagnosticOrigin(ref), maxFetchSize)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchSize+1))
	if err != nil {
		return nil, newFetchError(ref, err, "response read failed")
	}
	if len(data) > maxFetchSize {
		return nil, fmt.Errorf("fetching %s: response exceeds %d bytes", diagnosticOrigin(ref), maxFetchSize)
	}
	return data, nil
}

// remoteClient clones the package client so the redirect policy cannot be
// disabled by a test or another package-level client replacement. The production
// client has the fixed timeout; a shorter test timeout is still honoured.
func remoteClient() *http.Client {
	if client == nil {
		return &http.Client{Timeout: fetchTimeout, CheckRedirect: rejectRedirect}
	}
	cloned := *client
	cloned.CheckRedirect = rejectRedirect
	if cloned.Timeout <= 0 || cloned.Timeout > fetchTimeout {
		cloned.Timeout = fetchTimeout
	}
	return &cloned
}

func rejectRedirect(_ *http.Request, _ []*http.Request) error {
	return errRedirectRefused
}

func newFetchError(ref string, cause error, fallback string) error {
	reason := fallback
	switch {
	case errors.Is(cause, errRedirectRefused):
		reason = "redirects are not allowed"
	case isTimeout(cause):
		reason = "timeout"
	}
	return &fetchError{origin: diagnosticOrigin(ref), reason: reason, cause: cause}
}

func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// diagnosticOrigin deliberately omits the path, query, and fragment. Those
// components can carry credentials even when the authority itself is safe.
func diagnosticOrigin(ref string) string {
	parsed, err := url.Parse(ref)
	if err != nil || parsed.Host == "" {
		return "remote source"
	}
	return parsed.Scheme + "://" + parsed.Host
}
