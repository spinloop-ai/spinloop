package daemon

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/resolver"
)

func TestAliasListRouteReturnsSortedSafeMetadata(t *testing.T) {
	d := multiEngineTestDaemon(t)
	d.ListAliases = func() ([]string, error) { return []string{"zeta", "alpha"}, nil }
	d.ResolveAlias = func(name string) (resolver.Snapshot, error) {
		return aliasSnapshot(name), nil
	}
	srv := httptest.NewServer(d.Handler("sekrit"))
	defer srv.Close()

	code, body, raw := aliasRouteRequest(t, srv, http.MethodGet, "/v1/aliases", "sekrit", "")
	if code != http.StatusOK {
		t.Fatalf("alias list = %d %s", code, raw)
	}
	aliases, ok := body["aliases"].([]any)
	if !ok || len(aliases) != 2 {
		t.Fatalf("alias list body = %v", body)
	}
	first := aliases[0].(map[string]any)
	second := aliases[1].(map[string]any)
	if first["alias"] != "alpha" || second["alias"] != "zeta" {
		t.Errorf("alias order = %v, %v", first["alias"], second["alias"])
	}
	if first["status"] != AliasStatusOK || second["status"] != AliasStatusOK {
		t.Errorf("resolved alias statuses = %v, %v", first["status"], second["status"])
	}
	for _, secret := range []string{"canary-source", "canary-preset", "canary-environment", "canary-serve-arg"} {
		if strings.Contains(raw, secret) {
			t.Errorf("alias list disclosed %q: %s", secret, raw)
		}
	}
}

func TestAliasListRouteEmptyRegistry(t *testing.T) {
	d := multiEngineTestDaemon(t)
	d.ListAliases = func() ([]string, error) { return []string{}, nil }
	d.ResolveAlias = func(string) (resolver.Snapshot, error) {
		t.Fatal("resolver called for an empty registry")
		return resolver.Snapshot{}, nil
	}
	srv := httptest.NewServer(d.Handler("sekrit"))
	defer srv.Close()
	code, body, raw := aliasRouteRequest(t, srv, http.MethodGet, "/v1/aliases", "sekrit", "")
	if code != http.StatusOK || !strings.Contains(raw, `"aliases":[]`) {
		t.Fatalf("empty alias list = %d %s", code, raw)
	}
	if aliases, ok := body["aliases"].([]any); !ok || len(aliases) != 0 {
		t.Errorf("empty aliases = %v", body["aliases"])
	}
}

func TestAliasListRouteRegistryReadFailureIsSanitised(t *testing.T) {
	d := multiEngineTestDaemon(t)
	d.ListAliases = func() ([]string, error) { return nil, fmt.Errorf("canary-registry-path") }
	srv := httptest.NewServer(d.Handler("sekrit"))
	defer srv.Close()
	code, _, raw := aliasRouteRequest(t, srv, http.MethodGet, "/v1/aliases", "sekrit", "")
	if code != http.StatusInternalServerError {
		t.Fatalf("registry failure status = %d, body %s", code, raw)
	}
	if strings.Contains(raw, "canary") || strings.Contains(raw, "aliases") {
		t.Errorf("registry failure disclosed data or a partial list: %s", raw)
	}
}

func TestAliasListRouteMarksFailedAliasesMissing(t *testing.T) {
	d := multiEngineTestDaemon(t)
	d.ListAliases = func() ([]string, error) { return []string{"zeta", "broken", "alpha"}, nil }
	d.ResolveAlias = func(name string) (resolver.Snapshot, error) {
		if name == "broken" {
			return resolver.Snapshot{}, fmt.Errorf("canary-source")
		}
		return aliasSnapshot(name), nil
	}
	srv := httptest.NewServer(d.Handler("sekrit"))
	defer srv.Close()
	code, body, raw := aliasRouteRequest(t, srv, http.MethodGet, "/v1/aliases", "sekrit", "")
	if code != http.StatusOK {
		t.Fatalf("alias list with a failed alias = %d %s", code, raw)
	}
	aliases, ok := body["aliases"].([]any)
	if !ok || len(aliases) != 3 {
		t.Fatalf("alias list body = %v", body)
	}
	first := aliases[0].(map[string]any)
	missing := aliases[1].(map[string]any)
	last := aliases[2].(map[string]any)
	if first["alias"] != "alpha" || missing["alias"] != "broken" || last["alias"] != "zeta" {
		t.Fatalf("alias order = %v, %v, %v", first["alias"], missing["alias"], last["alias"])
	}
	if missing["status"] != AliasStatusMissing || len(missing) != 2 {
		t.Errorf("missing alias entry = %v, want only alias and status", missing)
	}
	if first["status"] != AliasStatusOK || last["status"] != AliasStatusOK {
		t.Errorf("resolved alias statuses = %v, %v", first["status"], last["status"])
	}
	if strings.Contains(raw, "canary") {
		t.Errorf("missing alias disclosed resolver data: %s", raw)
	}
}

func TestAliasListRouteAuthenticatesAndRejectsQuery(t *testing.T) {
	d := multiEngineTestDaemon(t)
	calls := 0
	d.ListAliases = func() ([]string, error) {
		calls++
		return []string{"friendly"}, nil
	}
	d.ResolveAlias = func(name string) (resolver.Snapshot, error) {
		return aliasSnapshot(name), nil
	}
	srv := httptest.NewServer(d.Handler("sekrit"))
	defer srv.Close()

	code, _, _ := aliasRouteRequest(t, srv, http.MethodGet, "/v1/aliases", "", "")
	if code != http.StatusUnauthorized || calls != 0 {
		t.Fatalf("unauthenticated list = %d, calls %d", code, calls)
	}
	code, _, raw := aliasRouteRequest(t, srv, http.MethodGet, "/v1/aliases?token=canary-query", "sekrit", "")
	if code != http.StatusBadRequest || strings.Contains(raw, "canary-query") || calls != 0 {
		t.Fatalf("list query = %d %s, calls %d", code, raw, calls)
	}
}

func TestAliasListRouteRefusesRemotePlaintext(t *testing.T) {
	d := multiEngineTestDaemon(t)
	calls := 0
	d.ListAliases = func() ([]string, error) {
		calls++
		return nil, nil
	}
	req := httptest.NewRequest(http.MethodGet, "http://example.com/v1/aliases", nil)
	req.RemoteAddr = "192.0.2.10:1234"
	req.Header.Set("Authorization", "Bearer sekrit")
	rec := httptest.NewRecorder()
	d.Handler("sekrit").ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "requires TLS") || calls != 0 {
		t.Fatalf("remote plaintext list = %d %s, calls %d", rec.Code, rec.Body.String(), calls)
	}

	req = httptest.NewRequest(http.MethodGet, "https://example.com/v1/aliases", nil)
	req.RemoteAddr = "192.0.2.10:1234"
	req.TLS = &tls.ConnectionState{}
	req.Header.Set("Authorization", "Bearer sekrit")
	rec = httptest.NewRecorder()
	d.Handler("sekrit").ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || calls != 1 {
		t.Fatalf("TLS list = %d %s, calls %d", rec.Code, rec.Body.String(), calls)
	}
}
