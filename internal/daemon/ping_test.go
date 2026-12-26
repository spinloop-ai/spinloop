package daemon

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/resolver"
)

func TestPingRouteReturnsLivenessWithoutAliasResolution(t *testing.T) {
	d := multiEngineTestDaemon(t)
	d.Version = "1.68.0"
	d.ListAliases = func() ([]string, error) {
		t.Fatal("ping called the alias registry")
		return nil, nil
	}
	d.ResolveAlias = func(string) (resolver.Snapshot, error) {
		t.Fatal("ping resolved an alias")
		return resolver.Snapshot{}, nil
	}
	srv := httptest.NewServer(d.Handler("sekrit"))
	defer srv.Close()

	code, body, raw := aliasRouteRequest(t, srv, http.MethodGet, "/v1/ping", "sekrit", "")
	if code != http.StatusOK || body["status"] != "ok" || body["version"] != "1.68.0" {
		t.Fatalf("ping = %d %s, want 200 with status ok and version 1.68.0", code, raw)
	}
	if strings.Contains(raw, "canary") {
		t.Fatalf("ping disclosed sensitive data: %s", raw)
	}
}

func TestPingRouteRequiresAuthentication(t *testing.T) {
	d := multiEngineTestDaemon(t)
	calls := 0
	d.ListAliases = func() ([]string, error) {
		calls++
		return nil, nil
	}
	srv := httptest.NewServer(d.Handler("sekrit"))
	defer srv.Close()

	for _, token := range []string{"", "wrong"} {
		code, _, _ := aliasRouteRequest(t, srv, http.MethodGet, "/v1/ping", token, "")
		if code != http.StatusUnauthorized {
			t.Errorf("ping with token %q = %d, want 401", token, code)
		}
	}
	if calls != 0 {
		t.Fatalf("unauthenticated ping called alias registry %d times", calls)
	}
}
