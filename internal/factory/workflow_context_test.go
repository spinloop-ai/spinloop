package factory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadWorkflowsContextForms(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "workflows.yaml")
	body := `legacy:
  - name: one
    prompt: legacy step
object:
  steps:
    - name: one
      prompt: first
    - name: two
      prompt: second
  context:
    - shared-repo
    - docs-skill
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	workflows, err := LoadWorkflows("", dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := workflows["legacy"][0].Prompt; got != "legacy step" {
		t.Fatalf("legacy instructions = %q", got)
	}
	if got := len(workflows["legacy"][0].Context); got != 0 {
		t.Fatalf("legacy context length = %d", got)
	}
	object := workflows["object"]
	if len(object) != 2 {
		t.Fatalf("object steps = %d", len(object))
	}
	for _, step := range object {
		if len(step.Context) != 2 || step.Context[0] != "shared-repo" || step.Context[1] != "docs-skill" {
			t.Fatalf("step %q context = %#v", step.Name, step.Context)
		}
	}
	if err := ValidateWorkflows(workflows); err != nil {
		t.Fatal(err)
	}
}

func TestValidateWorkflowsRejectsDuplicateContext(t *testing.T) {
	workflows := map[string][]WorkflowStep{
		"wf": {{Name: "one", Prompt: "step", Context: []string{"same", "same"}}},
	}
	if err := ValidateWorkflows(workflows); err == nil {
		t.Fatal("expected duplicate context error")
	}
}

func TestLoadWorkflowsRejectsPerStepContext(t *testing.T) {
	for _, body := range []string{
		"legacy:\n  - name: one\n    prompt: step\n    context: [shared]\n",
		"object:\n  steps:\n    - name: one\n      prompt: step\n      context: [shared]\n",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "workflows.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadWorkflows("", dir); err == nil || !strings.Contains(err.Error(), "per-step context") {
			t.Fatalf("per-step context error = %v", err)
		}
	}
}
