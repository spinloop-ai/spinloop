package factory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/strands"
)

func TestContextSkillAdapterCoversOneShotHarnessForms(t *testing.T) {
	workspace := t.TempDir()
	manifest := contextDispatchManifest(t)
	if err := materialiseContextFiles(workspace, manifest); err != nil {
		t.Fatal(err)
	}
	forms := map[string][]string{
		"opencode": {"run", "--auto", "work"},
		"pi":       {"--print", "work"},
		"strands":  {"--print", "--agent", "wrapper", "work"},
	}
	for name, args := range forms {
		t.Run(name, func(t *testing.T) {
			got, err := addContextSkillInstructions(args, workspace, manifest)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(got[len(got)-1], "Use foo.") {
				t.Fatalf("skill instructions missing from %s prompt: %q", name, got[len(got)-1])
			}
		})
	}
}

func TestContextSkillAdapterRejectsInvalidSkill(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, ".agents", "skills", "foo")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "SKILL.md"), []byte("not frontmatter"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := NewContextManifest([]ContextItem{contextTestResolvedItem("skills", ContextSkillKind)})
	if _, err := addContextSkillInstructions([]string{"--print", "work"}, workspace, manifest); err == nil {
		t.Fatal("expected invalid skill error")
	}
}

func TestContextSkillEnvironmentSelectsStrandsWorkspace(t *testing.T) {
	manifest := NewContextManifest([]ContextItem{contextTestResolvedItem("skills", ContextSkillKind)})
	if got := contextSkillEnvironment("opencode", manifest); len(got) != 0 {
		t.Fatalf("opencode received Strands-only environment: %v", got)
	}
	got := contextSkillEnvironment("strands", manifest)
	if len(got) != 1 || got[0] != strands.SkillsDirEnv+"=.agents/skills" {
		t.Fatalf("Strands skill environment = %v", got)
	}
	if got := contextSkillEnvironment("strands", nil); len(got) != 0 {
		t.Fatalf("no-context launch received skill environment: %v", got)
	}
}
