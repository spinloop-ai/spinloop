package resolver

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/spinloopsrc"
)

func newResolverPreflightServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte("PROVIDER llamacpp\nMODEL org/test\n"))
	}))
	t.Cleanup(server.Close)
	return server, &requests
}

func resolverUnsafeRefs(host, canary string) []string {
	return []string{
		"http://user:" + canary + "@" + host + "/Spinloop",
		"http://" + host + "/Spinloop?token=" + canary,
		"http://" + host + "/Spinloop#" + canary,
		"//user:" + canary + "@" + host + "/Spinloop",
		"user:" + canary + "@" + host + "/Spinloop",
		"http%3A%2F%2Fuser%3A" + canary + "%40" + host + "%2FSpinloop",
		"http:%2F%2Fuser:" + canary + "@" + host + "/Spinloop",
		"file:///tmp/" + canary,
		"http://" + host + "/$CANARY_SECRET",
	}
}

func assertResolverPreflightFailure(t *testing.T, err error, requests *atomic.Int32, canary, ref string) {
	t.Helper()
	if err == nil {
		t.Fatal("resolution accepted an unsafe reference")
	}
	if !errors.Is(err, spinloopsrc.ErrUnsafeReference) {
		t.Fatalf("resolution error = %v, want ErrUnsafeReference", err)
	}
	if strings.Contains(err.Error(), canary) || strings.Contains(err.Error(), ref) {
		t.Fatalf("resolution error disclosed the reference: %q", err)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("network requests = %d, want zero", got)
	}
}

func TestResolveAliasRejectsUnsafeSourceBeforeNetwork(t *testing.T) {
	const canary = "canary-secret-in-source"
	server, requests := newResolverPreflightServer(t)
	host := strings.TrimPrefix(server.URL, "http://")
	for _, ref := range resolverUnsafeRefs(host, canary) {
		t.Run(ref, func(t *testing.T) {
			requests.Store(0)
			registerResolverAlias(t, t.TempDir(), "remote", ref)
			_, err := ResolveAlias("remote")
			assertResolverPreflightFailure(t, err, requests, canary, ref)
		})
	}
}

func TestResolveAliasRemotePresetErrorDoesNotEchoPath(t *testing.T) {
	const canary = "canary-secret-in-remote-path"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, canary, http.StatusBadGateway)
	}))
	defer server.Close()

	source := filepath.Join(t.TempDir(), "Spinloop")
	writeResolverFile(t, source, "PROVIDER llamacpp\nPRESET "+server.URL+"/"+canary+"\n")
	registerResolverAlias(t, t.TempDir(), "remote-preset-error", source)
	_, err := ResolveAlias("remote-preset-error")
	if err == nil {
		t.Fatal("expected the remote preset fetch to fail")
	}
	if strings.Contains(err.Error(), canary) {
		t.Fatalf("resolution error disclosed the remote path or response: %q", err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("network requests = %d, want one for a valid reference", got)
	}
}

func TestResolveAliasRejectsUnsafePresetBeforeNetwork(t *testing.T) {
	const canary = "canary-secret-in-preset"
	server, requests := newResolverPreflightServer(t)
	host := strings.TrimPrefix(server.URL, "http://")
	for _, ref := range resolverUnsafeRefs(host, canary) {
		t.Run(ref, func(t *testing.T) {
			requests.Store(0)
			// A literal # is Spinloop comment syntax; use its encoded form here
			// so the reference reaches the URL preflight rather than the comment
			// parser. The source-level test covers the literal form directly.
			presetRef := strings.Replace(ref, "#"+canary, "%23"+canary, 1)
			source := filepath.Join(t.TempDir(), "Spinloop")
			writeResolverFile(t, source, "PROVIDER llamacpp\nPRESET "+presetRef+"\n")
			// Register the local source, not the preset reference, as the alias
			// target. The preset is the reference that must be preflighted.
			configDir := t.TempDir()
			registerResolverAlias(t, configDir, "remote-preset", source)
			_, err := ResolveAlias("remote-preset")
			assertResolverPreflightFailure(t, err, requests, canary, presetRef)
		})
	}
}
