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
	"errors"
	"fmt"
	"io"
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
	if IsURL(ref) || filepath.IsAbs(ref) {
		return ref, nil
	}
	if IsURL(base) {
		baseURL, err := url.Parse(base)
		if err != nil {
			return "", fmt.Errorf("parsing %s: %w", base, err)
		}
		refURL, err := url.Parse(ref)
		if err != nil {
			return "", fmt.Errorf("parsing %s: %w", ref, err)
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

var client = &http.Client{Timeout: fetchTimeout}

var noRedirectClient = &http.Client{
	Timeout: fetchTimeout,
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// Fetch reads ref's content: os.ReadFile for a local path, a bounded HTTP GET
// for a URL. A non-2xx status or an oversized response body is an error.
func Fetch(ref string) ([]byte, error) {
	return fetchWithClient(client, ref)
}

// FetchNoRedirect is the credential-sensitive source boundary used by
// daemon-client. It rejects redirects instead of following them to a URL whose
// credentials or path were not present in the original snapshot. It also
// rejects credential-bearing URL components before constructing a request.
func FetchNoRedirect(ref string) ([]byte, error) {
	if !IsURL(ref) {
		return os.ReadFile(ref)
	}
	u, err := url.Parse(ref)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.RawFragment != "" || strings.Contains(ref, "#") || strings.Contains(ref, "$") {
		return nil, fmt.Errorf("unsafe source URL")
	}
	return fetchWithClient(noRedirectClient, ref)
}

func fetchWithClient(httpClient *http.Client, ref string) ([]byte, error) {
	if !IsURL(ref) {
		return os.ReadFile(ref)
	}

	resp, err := httpClient.Get(ref)
	if err != nil {
		return nil, fmt.Errorf("fetching %s: %w", ref, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("fetching %s: HTTP %d: %w", ref, resp.StatusCode, ErrNotFound)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("fetching %s: HTTP %d", ref, resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchSize+1))
	if err != nil {
		return nil, fmt.Errorf("fetching %s: %w", ref, err)
	}
	if len(data) > maxFetchSize {
		return nil, fmt.Errorf("fetching %s: response exceeds %d bytes", ref, maxFetchSize)
	}
	return data, nil
}
