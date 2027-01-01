package factory

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/factorycontext"
)

func TestRegistryContextResolverPinsCommitsAndDiscoversSkills(t *testing.T) {
	repo, commit := makeContextTestRepo(t)
	parent := t.TempDir()
	checkout := filepath.Join(parent, "repo")
	if output, err := exec.Command("git", "clone", "-q", repo, checkout).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v: %s", err, output)
	}
	oldClone := registryCloneContextRepository
	registryCloneContextRepository = func(ContextItem) (string, error) { return checkout, nil }
	t.Cleanup(func() { registryCloneContextRepository = oldClone })
	registry := factorycontext.Registry{
		Path:   "context.yaml",
		Skills: []factorycontext.Item{{ID: "skills", Source: "owner/repo"}},
		Repos:  []factorycontext.Item{{ID: "repo", Source: "owner/repo"}},
	}
	resolver := NewRegistryContextResolver(registry)
	manifest, err := resolver.ResolveContext([]string{"skills", "repo"})
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Items) != 2 || manifest.Hash == "" {
		t.Fatalf("manifest = %#v", manifest)
	}
	for _, item := range manifest.Items {
		if item.Commit != strings.TrimSpace(commit) {
			t.Errorf("item %q commit = %q, want %q", item.ID, item.Commit, strings.TrimSpace(commit))
		}
		if item.Destination == "" || item.ContentHash == "" {
			t.Errorf("item %q lacks destination/content identity: %+v", item.ID, item)
		}
		for _, skill := range item.Skills {
			if skill.Destination == "" || skill.ContentHash == "" {
				t.Errorf("skill %q lacks destination/content identity: %+v", skill.Name, skill)
			}
		}
	}
	if got := manifest.Items[0].Skills[0].Path; got != "skills/foo" {
		t.Fatalf("skill path = %q", got)
	}
	if _, err := resolver.ResolveContext([]string{"missing"}); err == nil {
		t.Fatal("expected unknown ID error")
	}
	if _, err := resolver.ResolveContext([]string{"repo", "repo"}); err == nil {
		t.Fatal("expected duplicate ID error")
	}
}
