package daemon

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/inference"
	"github.com/spinloop-ai/spinloop/internal/resolver"
	"github.com/spinloop-ai/spinloop/internal/spinloop"
)

func aliasRouteRequest(t *testing.T, srv *httptest.Server, method, path, token, body string) (int, map[string]any, string) {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decoding response %q: %v", raw, err)
	}
	return resp.StatusCode, decoded, string(raw)
}

func aliasSnapshot(name string) resolver.Snapshot {
	return resolver.Snapshot{
		Alias:      name,
		Source:     "https://user:canary-source@example.com/Spinloop",
		SourceKind: resolver.SourceRemote,
		Selection: spinloop.Selection{
			Provider: "llamacpp",
			Preset:   "canary-preset",
		},
		Environment: map[string]string{"CANARY": "canary-environment"},
		DeployConfig: inference.DeployConfig{
			Runner:          "llamacpp",
			ModelID:         "org/model",
			ServedModelName: "friendly",
			ContextSize:     32768,
			ServeArgs:       []string{"--api-key", "canary-serve-arg"},
		},
	}
}

func TestAliasMetadataRouteAuthenticatesAndAllowListsResponse(t *testing.T) {
	d := multiEngineTestDaemon(t)
	calls := 0
	d.ResolveAlias = func(name string) (resolver.Snapshot, error) {
		calls++
		return aliasSnapshot(name), nil
	}
	srv := httptest.NewServer(d.Handler("sekrit"))
	defer srv.Close()

	for _, token := range []string{"", "wrong"} {
		code, _, _ := aliasRouteRequest(t, srv, http.MethodGet, "/v1/aliases/friendly", token, "")
		if code != http.StatusUnauthorized {
			t.Fatalf("metadata token %q = %d, want 401", token, code)
		}
	}
	if calls != 0 {
		t.Fatalf("resolver calls after unauthenticated requests = %d, want zero", calls)
	}

	code, body, raw := aliasRouteRequest(t, srv, http.MethodGet, "/v1/aliases/friendly", "sekrit", "")
	if code != http.StatusOK {
		t.Fatalf("metadata = %d %s", code, raw)
	}
	wantFields := map[string]bool{
		"alias": true, "sourceKind": true, "provider": true, "model": true,
		"servedName": true, "contextSize": true,
	}
	if len(body) != len(wantFields) {
		t.Fatalf("metadata fields = %v, want exactly %v", body, wantFields)
	}
	for field := range body {
		if !wantFields[field] {
			t.Errorf("metadata exposed unexpected field %q", field)
		}
	}
	if body["alias"] != "friendly" || body["sourceKind"] != "remote" || body["provider"] != "llamacpp" || body["model"] != "org/model" {
		t.Fatalf("metadata identity = %v", body)
	}
	for _, secret := range []string{"canary-source", "canary-preset", "canary-environment", "canary-serve-arg"} {
		if strings.Contains(raw, secret) {
			t.Errorf("metadata disclosed %q: %s", secret, raw)
		}
	}
	if got := d.ListInstances().Instances; len(got) != 0 {
		t.Fatalf("metadata started instances: %+v", got)
	}
}

func TestAliasRoutesAcceptRegistryColonNames(t *testing.T) {
	d := multiEngineTestDaemon(t)
	var resolved []string
	d.ResolveAlias = func(name string) (resolver.Snapshot, error) {
		resolved = append(resolved, name)
		return aliasSnapshot(name), nil
	}
	srv := httptest.NewServer(d.Handler("sekrit"))
	defer srv.Close()

	for _, name := range []string{"foo:bar", "mailto:user@example.com"} {
		code, body, raw := aliasRouteRequest(t, srv, http.MethodGet, "/v1/aliases/"+name, "sekrit", "")
		if code != http.StatusOK || body["alias"] != name {
			t.Errorf("alias %q = %d %s, want 200 with the registered name", name, code, raw)
		}
	}
	if len(resolved) != 2 || resolved[0] != "foo:bar" || resolved[1] != "mailto:user@example.com" {
		t.Fatalf("resolved aliases = %v, want both colon-containing names", resolved)
	}
}

func TestAliasRoutesRejectUnknownMalformedAndFailedResolutionWithoutAllocation(t *testing.T) {
	d := multiEngineTestDaemon(t)
	calls := 0
	d.ResolveAlias = func(name string) (resolver.Snapshot, error) {
		calls++
		if name == "missing" {
			return resolver.Snapshot{}, fmt.Errorf("%w %q", resolver.ErrAliasNotFound, name)
		}
		if name == "broken" {
			return resolver.Snapshot{}, fmt.Errorf("reading https://user:canary-source@example.com/Spinloop")
		}
		if name == "invalid-deployment" {
			snapshot := aliasSnapshot(name)
			snapshot.DeployConfig.Runner = "vllm"
			return snapshot, nil
		}
		return aliasSnapshot(name), nil
	}
	srv := httptest.NewServer(d.Handler("sekrit"))
	defer srv.Close()

	authCode, _, authRaw := aliasRouteRequest(t, srv, http.MethodPost, "/v1/aliases/friendly/start", "", "{}")
	if authCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated alias start = %d %s, want 401", authCode, authRaw)
	}
	if calls != 0 {
		t.Fatalf("unauthenticated alias start reached resolver %d times", calls)
	}

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		path := "/v1/aliases/missing"
		if method == http.MethodPost {
			path += "/start"
		}
		code, body, raw := aliasRouteRequest(t, srv, method, path, "sekrit", "")
		if code != http.StatusNotFound || !strings.Contains(body["error"].(string), "register it with `spinloop alias`") {
			t.Fatalf("unknown alias %s = %d %s", method, code, raw)
		}
	}
	if got := d.ListInstances().Instances; len(got) != 0 {
		t.Fatalf("unknown aliases allocated instances: %+v", got)
	}

	before := calls
	for _, name := range []string{"-invalid", "https:Spinloop"} {
		code, _, raw := aliasRouteRequest(t, srv, http.MethodGet, "/v1/aliases/"+name, "sekrit", "")
		if code != http.StatusBadRequest {
			t.Errorf("invalid alias %q = %d %s, want 400", name, code, raw)
		}
	}
	for _, path := range []string{
		"/v1/aliases/nested/Spinloop",
		"/v1/aliases/https://user:canary-path@example.com/Spinloop",
		"/v1/aliases/./Spinloop",
		"/v1/aliases/../Spinloop",
		"/v1/aliases/%2E%2E/Spinloop",
	} {
		code, _, raw := aliasRouteRequest(t, srv, http.MethodGet, path, "sekrit", "")
		if code != http.StatusBadRequest || strings.Contains(raw, "canary-path") {
			t.Errorf("path-shaped alias %q = %d %s, want sanitised 400", path, code, raw)
		}
	}
	queryCode, _, queryRaw := aliasRouteRequest(t, srv, http.MethodGet, "/v1/aliases/friendly?token=canary-query", "sekrit", "")
	if queryCode != http.StatusBadRequest || strings.Contains(queryRaw, "canary-query") {
		t.Fatalf("alias query = %d %s, want sanitised 400", queryCode, queryRaw)
	}
	if calls != before {
		t.Fatalf("invalid aliases or queries reached resolver: calls %d -> %d", before, calls)
	}

	malformed := []string{
		"{not json",
		`{"runner":"llamacpp","modelId":"org/model"}`,
		`{"engineApiKey":"canary-request-key"}`,
		"null",
		"[]",
		"{} {}",
	}
	for _, requestBody := range malformed {
		before := calls
		code, _, raw := aliasRouteRequest(t, srv, http.MethodPost, "/v1/aliases/friendly/start", "sekrit", requestBody)
		if code != http.StatusBadRequest {
			t.Errorf("malformed body %q = %d %s, want 400", requestBody, code, raw)
		}
		if calls != before {
			t.Errorf("malformed body %q reached resolver", requestBody)
		}
		if strings.Contains(raw, "canary-request-key") || strings.Contains(raw, requestBody) {
			t.Errorf("malformed response echoed request content: %s", raw)
		}
	}

	code, _, raw := aliasRouteRequest(t, srv, http.MethodPost, "/v1/aliases/broken/start", "sekrit", "")
	if code != http.StatusBadRequest || strings.Contains(raw, "canary-source") {
		t.Fatalf("failed resolution = %d %s, want sanitised 400", code, raw)
	}
	code, _, _ = aliasRouteRequest(t, srv, http.MethodPost, "/v1/aliases/invalid-deployment/start", "sekrit", "")
	if code != http.StatusBadRequest {
		t.Fatalf("invalid derived deployment = %d, want 400", code)
	}
	if got := d.ListInstances().Instances; len(got) != 0 {
		t.Fatalf("failed alias starts allocated instances: %+v", got)
	}
}

func TestAliasStartUsesSnapshotArgvBuilder(t *testing.T) {
	d := multiEngineTestDaemon(t)
	d.ResolveAlias = func(name string) (resolver.Snapshot, error) {
		return aliasSnapshot(name), nil
	}
	engine := stubEngine(t, `trap 'exit 0' TERM
while true; do sleep 0.05; done`)
	d.BuildArgv = func(*inference.DeployConfig) ([]string, error) {
		return nil, fmt.Errorf("deploy config builder must not rebuild an alias")
	}
	var got resolver.Snapshot
	d.BuildAliasArgv = func(snapshot resolver.Snapshot) ([]string, error) {
		got = snapshot
		return []string{engine}, nil
	}
	srv := httptest.NewServer(d.Handler("sekrit"))
	defer srv.Close()
	defer func() { _, _ = d.StopAll() }()

	code, _, raw := aliasRouteRequest(t, srv, http.MethodPost, "/v1/aliases/friendly/start", "sekrit", "")
	if code != http.StatusOK {
		t.Fatalf("alias start = %d %s", code, raw)
	}
	if got.Alias != "friendly" {
		t.Errorf("snapshot alias = %q, want friendly", got.Alias)
	}
}

func TestAliasStartRouteReturnsAllowListedInitialStatus(t *testing.T) {
	d := multiEngineTestDaemon(t)
	d.ResolveAlias = func(name string) (resolver.Snapshot, error) {
		snapshot := aliasSnapshot(name)
		snapshot.Source = ""
		snapshot.Selection.Preset = ""
		snapshot.Environment = nil
		snapshot.DeployConfig.ServeArgs = []string{}
		return snapshot, nil
	}
	srv := httptest.NewServer(d.Handler("sekrit"))
	defer srv.Close()
	defer func() { _, _ = d.StopAll() }()

	code, body, raw := aliasRouteRequest(t, srv, http.MethodPost, "/v1/aliases/friendly/start", "sekrit", "{}")
	if code != http.StatusOK || body["instanceId"] == "" || body["state"] != "running" {
		t.Fatalf("alias start = %d %s", code, raw)
	}
	wantFields := map[string]bool{
		"instanceId": true, "state": true, "runner": true, "model": true,
		"servedName": true, "contextSize": true,
	}
	if len(body) != len(wantFields) {
		t.Fatalf("alias start fields = %v, want exactly %v", body, wantFields)
	}
	for field := range body {
		if !wantFields[field] {
			t.Errorf("alias start exposed unexpected field %q", field)
		}
	}
	for _, secret := range []string{"canary-source", "canary-preset", "canary-environment", "canary-serve-arg"} {
		if strings.Contains(raw, secret) {
			t.Errorf("alias start disclosed %q: %s", secret, raw)
		}
	}
	if got := d.ListInstances().Instances; len(got) != 1 {
		t.Fatalf("alias start instances = %+v, want one", got)
	}
}

func TestAliasRoutesRefuseRemotePlaintextBeforeResolution(t *testing.T) {
	d := multiEngineTestDaemon(t)
	calls := 0
	d.ResolveAlias = func(name string) (resolver.Snapshot, error) {
		calls++
		return aliasSnapshot(name), nil
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		path := "/v1/aliases/friendly"
		if method == http.MethodPost {
			path += "/start"
		}
		req := httptest.NewRequest(method, "http://example.com"+path, nil)
		req.RemoteAddr = "192.0.2.10:1234"
		req.Header.Set("Authorization", "Bearer sekrit")
		rec := httptest.NewRecorder()
		d.Handler("sekrit").ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "requires TLS") {
			t.Errorf("remote plaintext %s = %d %s, want sanitised TLS refusal", method, rec.Code, rec.Body.String())
		}
	}
	if calls != 0 {
		t.Fatalf("remote plaintext reached resolver %d times", calls)
	}

	// A TLS request from the same remote address passes the transport gate;
	// authentication and alias resolution remain separately enforced.
	req := httptest.NewRequest(http.MethodGet, "https://example.com/v1/aliases/friendly", nil)
	req.RemoteAddr = "192.0.2.10:1234"
	req.TLS = &tls.ConnectionState{}
	req.Header.Set("Authorization", "Bearer sekrit")
	rec := httptest.NewRecorder()
	d.Handler("sekrit").ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || calls != 1 {
		t.Fatalf("TLS alias request = %d, resolver calls %d; want 200 and one", rec.Code, calls)
	}

	unauthenticated := httptest.NewRequest(http.MethodGet, "https://example.com/v1/aliases/friendly", nil)
	unauthenticated.RemoteAddr = "192.0.2.10:1234"
	unauthenticated.TLS = &tls.ConnectionState{}
	rec = httptest.NewRecorder()
	d.Handler("").ServeHTTP(rec, unauthenticated)
	if rec.Code != http.StatusUnauthorized || calls != 1 {
		t.Fatalf("remote TLS without a configured token = %d, resolver calls %d; want 401 and no new call", rec.Code, calls)
	}
}
