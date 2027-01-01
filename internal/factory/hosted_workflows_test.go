package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStagedWorkflowResolverFailsClosedForLateReference(t *testing.T) {
	dir := t.TempDir()
	resolved := map[string][]WorkflowStep{
		"owner/repo/present": {{Name: "one", Prompt: "staged"}},
	}
	data, err := json.Marshal(resolved)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ResolvedWorkflowsFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	workflows, workflowResolver, err := LoadHostedWorkflows("", dir)
	if err != nil {
		t.Fatal(err)
	}
	state := NewDynamoDurableState(nil, "ns", nil, DurableStateOptions{Workflows: workflows, WorkflowResolver: workflowResolver})
	_, _, _, _, err = state.durableWorkflowLaunch(Item{ID: "late", Workflow: "owner/repo/missing", Dir: "./late", Model: "org/m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "staged resolved workflows") || !strings.Contains(err.Error(), "redeploy") {
		t.Fatalf("late staged workflow error = %v", err)
	}
}

func TestLoadHostedSupervisorConfigUsesStagedQualifiedWorkflow(t *testing.T) {
	clearHostedEnvironment(t)
	dir := writeHostedEnvironmentFiles(t, DispatchFargate)
	items := "- id: staged\n  workflow: owner/repo/path\n  dir: ./staged\n  model: org/staged\n"
	if err := os.WriteFile(filepath.Join(dir, "work.yaml"), []byte(items), 0o600); err != nil {
		t.Fatal(err)
	}
	resolved := map[string][]WorkflowStep{
		"owner/repo/path": {{Name: "remote", Prompt: "staged remote"}},
	}
	data, err := json.Marshal(resolved)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ResolvedWorkflowsFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(HostedConfigDirEnv, dir)
	t.Setenv("PATH", t.TempDir())
	_, workflows, workflowResolver, _, err := loadHostedSupervisorConfig()
	if err != nil {
		t.Fatal(err)
	}
	if workflowResolver == nil {
		t.Fatal("hosted supervisor did not retain the staged workflow resolver")
	}
	if got := workflows["owner/repo/path"][0].Prompt; got != "staged remote" {
		t.Fatalf("hosted supervisor workflow = %+v", workflows)
	}
}

func TestResolvedWorkflowDefinitionRestoresWorkflowContext(t *testing.T) {
	def, err := resolvedWorkflowDefinition([]WorkflowStep{
		{Name: "one", Prompt: "first", Context: []string{"repo", "skills"}},
		{Name: "two", Prompt: "second", Context: []string{"repo", "skills"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(def.Context) != 2 || def.Context[0] != "repo" || def.Context[1] != "skills" {
		t.Fatalf("definition context = %v", def.Context)
	}
	for _, step := range def.Steps {
		if len(step.Context) != 0 {
			t.Fatalf("per-step context was not stripped for YAML round-trip: %+v", step)
		}
	}
	applied := def.ApplyContext()
	for _, step := range applied.Steps {
		if len(step.Context) != 2 {
			t.Fatalf("workflow context was not reapplied: %+v", step)
		}
	}
}
