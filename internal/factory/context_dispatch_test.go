package factory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func contextDispatchManifest(t *testing.T) *ContextManifest {
	t.Helper()
	repo, _ := makeContextTestRepo(t)
	return NewContextManifest([]ContextItem{
		contextTestStagedItem(t, repo, "repo", ContextRepoKind),
		contextTestStagedItem(t, repo, "skills", ContextSkillKind),
	})
}

func TestBareDispatchMaterialisesContextBeforeStart(t *testing.T) {
	work := t.TempDir()
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "token", false)
	d.start = rec.start
	item := Item{ID: "a", Prompt: "work", Dir: work, Model: "org/model", Context: contextDispatchManifest(t)}
	child, _, err := d.Launch(item, filepath.Join(work, "a.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer rec.end(0)
	if child == nil {
		t.Fatal("no child")
	}
	if prompt := rec.at(0).prompt(); !strings.Contains(prompt, "Use foo.") {
		t.Fatalf("skill instructions were not added to the prompt: %q", prompt)
	}
	for _, path := range []string{
		filepath.Join(ItemWorkspaceDir(work), ".spinloop", "context", "repo", "README.md"),
		filepath.Join(ItemWorkspaceDir(work), ".agents", "skills", "foo", "SKILL.md"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("context was not present before launch: %v", err)
		}
	}
}

func TestDockerDispatchMaterialisesContextBeforeStart(t *testing.T) {
	h := testDockerHarness(t)
	l, rec, work := testDockerLauncher(t, h, "spinloop/agent:test")
	itemDir := filepath.Join(work, "a")
	if err := os.MkdirAll(itemDir, 0o755); err != nil {
		t.Fatal(err)
	}
	item := Item{ID: "a", Prompt: "work", Dir: itemDir, Model: "org/model", Context: contextDispatchManifest(t)}
	child, _, err := l.Launch(item, filepath.Join(work, "a.log"))
	if err != nil {
		t.Fatal(err)
	}
	if child == nil {
		t.Fatal("no child")
	}
	if len(rec.calls) != 1 || !strings.Contains(rec.calls[0].args[len(rec.calls[0].args)-1], "Use foo.") {
		t.Fatal("skill instructions were not added to the container prompt")
	}
	for _, path := range []string{
		filepath.Join(ItemWorkspaceDir(itemDir), ".spinloop", "context", "repo", "README.md"),
		filepath.Join(ItemWorkspaceDir(itemDir), ".agents", "skills", "foo", "SKILL.md"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("context was not present before container launch: %v", err)
		}
	}
}
