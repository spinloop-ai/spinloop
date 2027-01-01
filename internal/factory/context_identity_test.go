package factory

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestContextManifestRejectsTamperedItemsAndHash(t *testing.T) {
	original := NewContextManifest([]ContextItem{contextTestResolvedItem("repo", ContextRepoKind)})
	changedItem := contextTestResolvedItem("repo", ContextRepoKind)
	changedItem.Source = "owner/other"
	changedItem.Repository = "https://github.com/owner/other.git"
	changedItem.Commit = strings.Repeat("e", 40)
	changedItem.ContentHash = strings.Repeat("f", 64)
	changed := NewContextManifest([]ContextItem{changedItem})
	changed.Hash = original.Hash
	if sameContextManifest(original, changed) {
		t.Fatal("changed items with the old hash compared equal")
	}
	if err := validateContextManifest(changed); err == nil {
		t.Fatal("tampered manifest hash was accepted")
	}
	if contextHash(changed) == contextHash(original) {
		t.Fatal("canonical progress hash did not change with the items")
	}
}

func TestAuthoredDispatchItemOmitsResolvedContext(t *testing.T) {
	manifest := NewContextManifest([]ContextItem{contextTestResolvedItem("repo", ContextRepoKind)})
	item := Item{ID: "item", Context: manifest}
	if got := authoredDispatchItemFromItem(item); got.Context != nil {
		t.Fatalf("authored dispatch item acquired context: %#v", got.Context)
	}
	launch := dispatchItemFromItem(item)
	if launch.Context == nil {
		t.Fatal("effective launch lost context")
	}
}

func TestContextBundleIsDeterministic(t *testing.T) {
	manifest := contextDispatchManifest(t)
	first, err := createContextBundle(manifest)
	if err != nil {
		t.Fatal(err)
	}
	second, err := createContextBundle(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("identical context produced different bundle bytes")
	}
}

func TestContextBundleRefusesCredentialFiles(t *testing.T) {
	repo, _ := makeContextTestRepo(t)
	item := contextTestStagedItem(t, repo, "repo", ContextRepoKind)
	if err := os.MkdirAll(filepath.Join(item.Asset, ".docker"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Asset, ".docker", "config.json"), []byte(`{"auth":"do-not-package"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := NewContextManifest([]ContextItem{item})
	if _, err := createContextBundle(manifest); err == nil || !strings.Contains(err.Error(), "credential") {
		t.Fatalf("credential bundle error = %v", err)
	}
}

func TestMaterialiseRejectsSymlinkedDestinationAncestor(t *testing.T) {
	repo, _ := makeContextTestRepo(t)
	workspace := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(workspace, ".agents")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	manifest := NewContextManifest([]ContextItem{contextTestStagedItem(t, repo, "skills", ContextSkillKind)})
	if err := materialiseContextFiles(workspace, manifest); err == nil {
		t.Fatal("symlinked destination ancestor was accepted")
	}
	if _, err := os.Stat(filepath.Join(outside, "skills", "foo")); !os.IsNotExist(err) {
		t.Fatalf("context escaped through destination symlink: %v", err)
	}
}

func TestMaterialiseRejectsSymlinkedSourceAncestor(t *testing.T) {
	repo, _ := makeContextTestRepo(t)
	item := contextTestStagedItem(t, repo, "skills", ContextSkillKind)
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(outside, "foo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "foo", "SKILL.md"), []byte("---\nname: foo\ndescription: test\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(item.Asset, "foo")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "foo"), filepath.Join(item.Asset, "foo")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	manifest := NewContextManifest([]ContextItem{item})
	if err := materialiseContextFiles(t.TempDir(), manifest); err == nil {
		t.Fatal("symlinked source ancestor was accepted")
	}
}
