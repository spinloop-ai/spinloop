package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/factorycontext"
)

func TestLoadHostedContextAbsentAndExplicitMissing(t *testing.T) {
	clearHostedEnvironment(t)
	dir := writeHostedEnvironmentFiles(t, DispatchFargate)
	configPath := filepath.Join(dir, "factory.yaml")
	itemsPath := filepath.Join(dir, "work.yaml")
	registry, resolver, err := loadHostedContext(configPath, itemsPath)
	if err != nil {
		t.Fatal(err)
	}
	if registry.Exists || len(registry.Items()) != 0 || resolver == nil {
		t.Fatalf("absent hosted context = %#v, resolver %T", registry, resolver)
	}
	t.Setenv(HostedContextPathEnv, filepath.Join(dir, "missing-context.yaml"))
	if _, _, err := loadHostedContext(configPath, itemsPath); err == nil || !strings.Contains(err.Error(), "missing-context.yaml") {
		t.Fatalf("explicit missing context error = %v", err)
	}
}

func TestLoadHostedContextOverrideUsesFactoryAssetDirectory(t *testing.T) {
	clearHostedEnvironment(t)
	dir := writeHostedEnvironmentFiles(t, DispatchFargate)
	configPath := filepath.Join(dir, "factory.yaml")
	itemsPath := filepath.Join(dir, "work.yaml")
	asset := filepath.Join(dir, ContextAssetsDirectory, "repo")
	if err := os.MkdirAll(asset, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(asset, "README.md"), []byte("context\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	contentHash, err := hashContextDirectory(asset)
	if err != nil {
		t.Fatal(err)
	}
	manifest := NewContextManifest([]ContextItem{{
		ID: "repo", Kind: ContextRepoKind, Source: "owner/repo", Repository: "https://github.com/owner/repo.git",
		Commit: strings.Repeat("a", 40), Destination: ".spinloop/context/repo", ContentHash: contentHash,
	}})
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ContextManifestFile), data, 0o644); err != nil {
		t.Fatal(err)
	}
	contextBody := []byte("repos:\n  - id: repo\n    source: owner/repo\n")
	if err := os.WriteFile(filepath.Join(dir, "context.yaml"), contextBody, 0o600); err != nil {
		t.Fatal(err)
	}
	override := filepath.Join(t.TempDir(), "context.yaml")
	if err := os.WriteFile(override, contextBody, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(HostedContextPathEnv, override)
	registry, resolver, err := loadHostedContext(configPath, itemsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !registry.Exists {
		t.Fatal("explicit context registry was not marked present")
	}
	resolved, err := resolver.ResolveContext([]string{"repo"})
	if err != nil {
		t.Fatal(err)
	}
	if got := resolved.Items[0].Asset; got != asset {
		t.Fatalf("asset = %q, want factory config asset %q", got, asset)
	}
}

func TestLoadHostedContextRejectsMissingStagedManifest(t *testing.T) {
	clearHostedEnvironment(t)
	dir := writeHostedEnvironmentFiles(t, DispatchFargate)
	configPath := filepath.Join(dir, "factory.yaml")
	itemsPath := filepath.Join(dir, "work.yaml")
	body := []byte("repos:\n  - id: repo\n    source: owner/repo\n")
	if err := os.WriteFile(filepath.Join(dir, "context.yaml"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadHostedContext(configPath, itemsPath); err == nil || !strings.Contains(err.Error(), ContextManifestFile) {
		t.Fatalf("missing staged manifest error = %v", err)
	}
}

func TestStagedContextManifestMatchesRegistry(t *testing.T) {
	registry := factorycontext.Registry{Path: "context.yaml", Exists: true, Repos: []factorycontext.Item{{ID: "repo", Source: "owner/repo"}}}
	if err := registry.Validate(); err != nil {
		t.Fatal(err)
	}
	manifest := NewContextManifest([]ContextItem{contextTestResolvedItem("other", ContextRepoKind)})
	if err := validateStagedContextManifest(registry, manifest); err == nil {
		t.Fatal("manifest with an undeclared item was accepted")
	}
}
