package workflowrepo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadDefinitionAppliesWorkflowContext(t *testing.T) {
	dir := t.TempDir()
	body := `name: example
steps:
  - name: one
    instructions: do work
context:
  - shared-repo
  - docs-skill
`
	if err := os.WriteFile(filepath.Join(dir, DefinitionFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	ref := Reference{Repo: Repository{Canonical: "github.com/owner/repo", Display: "owner/repo"}, Path: "example"}
	def, err := ReadDefinition(ref, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(def.Steps) != 1 || len(def.Steps[0].Context) != 2 {
		t.Fatalf("definition = %#v", def)
	}
	if def.Steps[0].Context[0] != "shared-repo" || def.Steps[0].Context[1] != "docs-skill" {
		t.Fatalf("step context = %#v", def.Steps[0].Context)
	}
}

func TestReadDefinitionRejectsPerStepContext(t *testing.T) {
	dir := t.TempDir()
	body := `name: example
steps:
  - name: one
    instructions: do work
    context: [shared-repo]
`
	if err := os.WriteFile(filepath.Join(dir, DefinitionFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	ref := Reference{Repo: Repository{Canonical: "github.com/owner/repo", Display: "owner/repo"}, Path: "example"}
	if _, err := ReadDefinition(ref, dir); err == nil || !strings.Contains(err.Error(), "per-step context") {
		t.Fatalf("per-step context error = %v", err)
	}
}
