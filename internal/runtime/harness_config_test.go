package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readGeneratedHarnessConfig(t *testing.T, project string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(project, "app", "strands", "spinloop.config.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestWriteScaffoldWritesDeployConfig(t *testing.T) {
	project := t.TempDir()
	opts := testRuntimeOptions(project)
	if err := WriteScaffold(project, opts); err != nil {
		t.Fatal(err)
	}
	body := readGeneratedHarnessConfig(t, project)
	var document map[string]any
	if err := json.Unmarshal([]byte(body), &document); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{
		"x-spinloop-managed":      harnessConfigManaged,
		"scaffoldContractVersion": float64(ScaffoldContractVersion),
		"runtimeName":             opts.Name,
		"packageName":             "strands",
		"model":                   opts.Model,
		"gatewayUrl":              opts.GatewayURL,
		"gatewaySecretArn":        opts.GatewaySecretArn,
		"factoryApiUrl":           opts.FactoryAPIURL,
		"factoryApiSecretArn":     opts.FactoryAPISecretArn,
	} {
		if document[key] != want {
			t.Errorf("config %s = %#v, want %#v", key, document[key], want)
		}
	}
	if document["configSha256"] == "" || !validHarnessConfig(body) {
		t.Error("generated config does not carry a valid integrity digest")
	}
	if strings.Contains(body, "the-gateway-token") {
		t.Error("credential value appeared in generated config")
	}
}

func TestWriteScaffoldRefusesHandWrittenConfig(t *testing.T) {
	project := t.TempDir()
	dir := filepath.Join(project, "app", "strands")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "spinloop.config.json")
	body := []byte("{\"name\":\"hand-written\"}\n")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteScaffold(project, testRuntimeOptions(project)); err == nil || !strings.Contains(err.Error(), "not a spinloop-generated file") {
		t.Fatalf("hand-written config error = %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(body) {
		t.Fatalf("hand-written config was changed: %q, %v", after, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "src", "agent.ts")); !os.IsNotExist(err) {
		t.Fatalf("scaffold was partially written after config refusal: %v", err)
	}
}

func TestWriteScaffoldConfigIntegrity(t *testing.T) {
	project := t.TempDir()
	opts := testRuntimeOptions(project)
	if err := WriteScaffold(project, opts); err != nil {
		t.Fatal(err)
	}
	opts.Instructions = "Updated deployment prompt."
	if err := WriteScaffold(project, opts); err != nil {
		t.Fatalf("refreshing pristine config: %v", err)
	}
	body := readGeneratedHarnessConfig(t, project)
	if !strings.Contains(body, "Updated deployment prompt.") {
		t.Fatal("deployment prompt was not refreshed in config")
	}
	modified := strings.Replace(body, "Updated deployment prompt.", "Local edit", 1)
	path := filepath.Join(project, "app", "strands", "spinloop.config.json")
	if err := os.WriteFile(path, []byte(modified), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteScaffold(project, opts); err == nil || !strings.Contains(err.Error(), "modified generated file") {
		t.Fatalf("modified config error = %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != modified {
		t.Fatalf("modified config was changed: %q, %v", after, err)
	}
}
