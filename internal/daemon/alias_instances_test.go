package daemon

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/inference"
	"github.com/spinloop-ai/spinloop/internal/resolver"
)

func credentialAliasSnapshot(name, model, key string) resolver.Snapshot {
	snapshot := aliasSnapshot(name)
	snapshot.Source = ""
	snapshot.Selection.Preset = ""
	snapshot.Environment = nil
	snapshot.DeployConfig = inference.DeployConfig{
		Runner:    "llamacpp",
		ModelID:   model,
		ServeArgs: []string{},
	}
	snapshot.EngineAPIKey = key
	return snapshot
}

func TestAliasStartInstanceCredentialIntegration(t *testing.T) {
	d := multiEngineTestDaemon(t)
	keyArgPaths := make(chan string, 8)
	d.EngineKeyArgs = func(_ *inference.DeployConfig, path string) ([]string, error) {
		keyArgPaths <- path
		return []string{"--api-key-file", path}, nil
	}

	// Legacy global state must not become a fallback for either alias or
	// explicit starts. The alias below uses its own snapshot and key instead.
	if err := d.Push(inference.DeployConfig{
		Runner: "llamacpp", ModelID: "org/stored", ServeArgs: []string{},
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.SetEngineKey("sk-global-stored"); err != nil {
		t.Fatal(err)
	}

	d.ResolveAlias = func(name string) (resolver.Snapshot, error) {
		switch name {
		case "gated":
			return credentialAliasSnapshot(name, "org/gated", "sk-alias-secret"), nil
		case "open":
			return credentialAliasSnapshot(name, "org/open", ""), nil
		default:
			return resolver.Snapshot{}, resolver.ErrAliasNotFound
		}
	}
	srv := httptest.NewServer(d.Handler(""))
	defer srv.Close()
	defer func() { _, _ = d.StopAll() }()

	// A stored deploy config is not an implicit start request.
	before := len(d.ListInstances().Instances)
	code, body := apiRequest(t, srv, http.MethodPost, "/v1/start", "")
	if code != http.StatusBadRequest || !strings.Contains(body["error"].(string), "no stored config fallback") {
		t.Fatalf("empty explicit start with stored config = %d %v", code, body)
	}
	if got := len(d.ListInstances().Instances); got != before {
		t.Fatalf("empty explicit start allocated an instance: %d -> %d", before, got)
	}

	// Start an independent explicit instance first. Alias start must allocate a
	// second instance rather than replacing or reusing it.
	code, body = apiRequest(t, srv, http.MethodPost, "/v1/start", `{"runner":"llamacpp","modelId":"org/other","serveArgs":[]}`)
	if code != http.StatusOK || body["instanceId"] == "" {
		t.Fatalf("other explicit start = %d %v", code, body)
	}
	otherID := body["instanceId"].(string)
	if len(keyArgPaths) != 0 {
		t.Fatal("keyless explicit start consulted the stored key")
	}

	code, body, raw := aliasRouteRequest(t, srv, http.MethodPost, "/v1/aliases/gated/start", "", "{}")
	if code != http.StatusOK || body["instanceId"] == "" || body["state"] != "running" {
		t.Fatalf("gated alias start = %d %s", code, raw)
	}
	aliasID := body["instanceId"].(string)
	if aliasID == otherID {
		t.Fatalf("alias start reused another instance's ID %q", aliasID)
	}
	if strings.Contains(raw, "sk-alias-secret") {
		t.Errorf("alias start response disclosed its key: %s", raw)
	}
	if got := len(d.ListInstances().Instances); got != 2 {
		t.Fatalf("instances after alias start = %d, want 2", got)
	}
	if status, err := d.StatusFor(otherID); err != nil || status.State != string(StateRunning) {
		t.Fatalf("other instance did not survive alias start: %+v, %v", status, err)
	}

	aliasInstance, ok := d.instance(aliasID)
	if !ok {
		t.Fatalf("alias returned unknown instance ID %q", aliasID)
	}
	keyPath := aliasInstance.daemon.engineKeyFile()
	// StartInstance validates the key-file option once before allocation and
	// then uses the new instance's path. The last path is the one passed to the
	// engine; the credential itself never appears in either argument list.
	if len(keyArgPaths) != 2 {
		t.Fatalf("key-file argument calls = %d, want validation plus start", len(keyArgPaths))
	}
	_ = <-keyArgPaths
	if got := <-keyArgPaths; got != keyPath {
		t.Errorf("engine key path = %q, want instance path %q", got, keyPath)
	}
	if keyPath == d.engineKeyFile() {
		t.Error("alias used the daemon-wide stored key path")
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("alias key file mode = %o, want 600", info.Mode().Perm())
	}
	data, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "sk-alias-secret" {
		t.Errorf("alias key file holds %q", data)
	}
	otherInstance, _ := d.instance(otherID)
	if otherInstance.daemon.storedEngineKeyPath() != "" {
		t.Error("other instance inherited the alias key")
	}

	// An alias with no local credential stays ungated even though the legacy
	// global key exists.
	code, body, raw = aliasRouteRequest(t, srv, http.MethodPost, "/v1/aliases/open/start", "", "{}")
	if code != http.StatusOK || body["instanceId"] == "" {
		t.Fatalf("keyless alias start = %d %s", code, raw)
	}
	openID := body["instanceId"].(string)
	openInstance, _ := d.instance(openID)
	if openInstance.daemon.storedEngineKeyPath() != "" {
		t.Error("keyless alias inherited the stored or another instance's key")
	}

	// A later explicit keyless start is also ungated, while the gated alias
	// instance keeps its own file.
	code, body = apiRequest(t, srv, http.MethodPost, "/v1/start", `{"runner":"llamacpp","modelId":"org/later","serveArgs":[]}`)
	if code != http.StatusOK || body["instanceId"] == "" {
		t.Fatalf("later explicit start = %d %v", code, body)
	}
	laterInstance, _ := d.instance(body["instanceId"].(string))
	if laterInstance.daemon.storedEngineKeyPath() != "" {
		t.Error("later explicit start inherited a stored key")
	}
	data, err = os.ReadFile(keyPath)
	if err != nil || string(data) != "sk-alias-secret" {
		t.Errorf("alias key did not remain instance-scoped: %q, %v", data, err)
	}
	if got := len(d.ListInstances().Instances); got != 4 {
		t.Fatalf("instances after all starts = %d, want 4", got)
	}

	// Neither alias derivation nor a later start rewrote the legacy global
	// config or key; they were only seeds for the fallback checks above.
	stored, err := d.StoredConfig()
	if err != nil || stored == nil || stored.ModelID != "org/stored" {
		t.Errorf("stored config changed: %+v, %v", stored, err)
	}
	globalKey, err := os.ReadFile(d.engineKeyFile())
	if err != nil || string(globalKey) != "sk-global-stored" {
		t.Errorf("stored global key changed: %q, %v", globalKey, err)
	}
}
