package factory

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/factorycontext"
)

func TestStageContextAssetsAndStagedResolver(t *testing.T) {
	source, _ := makeContextTestRepo(t)
	checkoutParent := t.TempDir()
	checkout := filepath.Join(checkoutParent, "repo")
	if output, err := exec.Command("git", "clone", "-q", "--", source, checkout).CombinedOutput(); err != nil {
		t.Fatalf("clone fixture: %v: %s", err, output)
	}
	oldResolve := registryCloneContextRepository
	registryCloneContextRepository = func(ContextItem) (string, error) { return checkout, nil }
	t.Cleanup(func() { registryCloneContextRepository = oldResolve })
	oldStage := stageContextCloneRepository
	stageContextCloneRepository = func(ContextItem) (string, error) { return checkout, nil }
	t.Cleanup(func() { stageContextCloneRepository = oldStage })

	registry := factorycontext.Registry{
		Path:   filepath.Join(t.TempDir(), "context.yaml"),
		Skills: []factorycontext.Item{{ID: "skills", Source: "owner/repo"}},
		Repos:  []factorycontext.Item{{ID: "repo", Source: "owner/repo"}},
	}
	configDir := t.TempDir()
	manifest, err := StageContextAssets(registry, configDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Items) != 2 {
		t.Fatalf("staged manifest = %#v", manifest)
	}
	encoded, err := os.ReadFile(filepath.Join(configDir, ContextManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), source) || strings.Contains(string(encoded), configDir) {
		t.Fatalf("staged manifest contains a local asset path or source: %s", encoded)
	}

	// Hosted resolution and materialisation are working-tree operations; no
	// Git executable or factory-local cache is needed after staging.
	t.Setenv("PATH", t.TempDir())
	resolver, err := NewStagedContextResolver(registry, configDir)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := resolver.ResolveContext([]string{"skills", "repo"})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Hash != manifest.Hash || !contextManifestHasAssets(resolved) {
		t.Fatalf("staged resolution = %#v", resolved)
	}
	workspace := t.TempDir()
	if err := materialiseContextFiles(workspace, resolved); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(workspace, ".spinloop", "context", "repo", "README.md"),
		filepath.Join(workspace, ".agents", "skills", "foo", "SKILL.md"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("staged context file %s: %v", path, err)
		}
	}

	// A retry or a pre-existing workspace must refuse the collision without
	// merging into or deleting the operator's existing files.
	for _, id := range []string{"repo", "skills"} {
		selected, err := resolver.ResolveContext([]string{id})
		if err != nil {
			t.Fatal(err)
		}
		if err := materialiseContextFiles(workspace, selected); err == nil {
			t.Fatalf("staged context item %q overwrote an existing destination", id)
		}
	}
	if data, err := os.ReadFile(filepath.Join(workspace, ".spinloop", "context", "repo", "README.md")); err != nil || string(data) != "context\n" {
		t.Fatalf("existing repository context was changed: %q, %v", data, err)
	}

	skillDefinition := filepath.Join(configDir, ContextAssetsDirectory, "skills", "foo", "SKILL.md")
	if err := os.WriteFile(skillDefinition, []byte("tampered\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.ResolveContext([]string{"skills"}); err == nil || !strings.Contains(err.Error(), "hash") {
		t.Fatalf("modified staged content error = %v", err)
	}

	if err := os.RemoveAll(filepath.Join(configDir, ContextAssetsDirectory, "repo")); err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.ResolveContext([]string{"repo"}); err == nil || !strings.Contains(err.Error(), "repo") {
		t.Fatalf("missing staged asset error = %v", err)
	}
}

func TestStagedContextManifestChecksCanonicalRegistryCoordinates(t *testing.T) {
	registry := factorycontext.Registry{Path: "context.yaml", Repos: []factorycontext.Item{{ID: "repo", Source: "owner/repo"}}}
	item := contextTestResolvedItem("repo", ContextRepoKind)
	item.Repository = "https://github.com/owner/other.git"
	manifest := NewContextManifest([]ContextItem{item}) // Recompute after tampering.
	if err := validateStagedContextManifest(registry, manifest); err == nil || !strings.Contains(err.Error(), "canonical repository") {
		t.Fatalf("canonical repository tamper error = %v", err)
	}

	registry = factorycontext.Registry{Path: "context.yaml", Repos: []factorycontext.Item{{ID: "repo", Source: "owner/repo/team"}}}
	item = contextTestResolvedItem("repo", ContextRepoKind)
	item.Source = "owner/repo/team"
	item.Path = "team"
	manifest = NewContextManifest([]ContextItem{item})
	manifest.Items[0].Path = "other"
	manifest = NewContextManifest(manifest.Items) // Recompute after tampering.
	if err := validateStagedContextManifest(registry, manifest); err == nil || !strings.Contains(err.Error(), "selected path") {
		t.Fatalf("selected path tamper error = %v", err)
	}
}

func TestStagedContextManifestChecksDeclaredSkillPaths(t *testing.T) {
	registry := factorycontext.Registry{Path: "context.yaml", Skills: []factorycontext.Item{{ID: "skills", Source: "owner/repo/skills/foo"}}}
	item := contextTestResolvedItem("skills", ContextSkillKind)
	item.Source = "owner/repo/skills/foo"
	item.Path = "skills/foo"
	item.Skills[0].Path = "skills/foo"
	manifest := NewContextManifest([]ContextItem{item})
	if err := validateStagedContextManifest(registry, manifest); err != nil {
		t.Fatalf("valid explicit skill manifest was rejected: %v", err)
	}
	manifest.Items[0].Skills[0].Path = "skills/bar"
	manifest = NewContextManifest(manifest.Items) // Recompute after tampering.
	if err := validateStagedContextManifest(registry, manifest); err == nil || !strings.Contains(err.Error(), "declared path") {
		t.Fatalf("skill path tamper error = %v", err)
	}
}

func TestStagedContextManifestChecksImplicitBundlePaths(t *testing.T) {
	registry := factorycontext.Registry{Path: "context.yaml", Skills: []factorycontext.Item{{ID: "skills", Source: "owner/repo"}}}
	manifest := NewContextManifest([]ContextItem{contextTestResolvedItem("skills", ContextSkillKind)})
	manifest.Items[0].Skills[0].Path = "other/foo"
	manifest = NewContextManifest(manifest.Items)
	if err := validateStagedContextManifest(registry, manifest); err == nil || !strings.Contains(err.Error(), "declared bundle") {
		t.Fatalf("implicit bundle path tamper error = %v", err)
	}
}

func TestStagedJSONRejectsEmptyAndIncorrectHashes(t *testing.T) {
	registry := factorycontext.Registry{Path: "context.yaml", Repos: []factorycontext.Item{{ID: "repo", Source: "owner/repo"}}}
	for _, hash := range []string{"", strings.Repeat("0", 64)} {
		configDir := t.TempDir()
		manifest := NewContextManifest([]ContextItem{contextTestResolvedItem("repo", ContextRepoKind)})
		manifest.Hash = hash
		data, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(configDir, ContextManifestFile), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := NewStagedContextResolver(registry, configDir); err == nil {
			t.Fatalf("staged JSON with hash %q was accepted", hash)
		}
	}
}

func TestStageContextAssetsRefusesMissingSource(t *testing.T) {
	oldResolve := registryCloneContextRepository
	registryCloneContextRepository = func(ContextItem) (string, error) {
		return "", os.ErrNotExist
	}
	t.Cleanup(func() { registryCloneContextRepository = oldResolve })
	registry := factorycontext.Registry{
		Path:  filepath.Join(t.TempDir(), "context.yaml"),
		Repos: []factorycontext.Item{{ID: "missing", Source: "owner/missing"}},
	}
	configDir := t.TempDir()
	if _, err := StageContextAssets(registry, configDir); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("missing source error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(configDir, ContextManifestFile)); !os.IsNotExist(err) {
		t.Fatalf("failed staging wrote a manifest: %v", err)
	}
}
