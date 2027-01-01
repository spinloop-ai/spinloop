package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/workflow"
	"github.com/spinloop-ai/spinloop/internal/workflowrepo"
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

func TestLoadHostedWorkflowsWithoutSidecarFailsClosedForLateReference(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	workflows, workflowResolver, err := LoadHostedWorkflows("", dir)
	if err != nil {
		t.Fatal(err)
	}
	if workflowResolver == nil {
		t.Fatal("hosted loading without a sidecar returned a nil resolver")
	}
	state := NewDynamoDurableState(nil, "ns", nil, DurableStateOptions{Workflows: workflows, WorkflowResolver: workflowResolver})
	_, _, _, _, err = state.durableWorkflowLaunch(Item{ID: "late", Workflow: "owner/repo/missing", Dir: "./late", Model: "org/m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "staged resolved workflows") || !strings.Contains(err.Error(), "redeploy") {
		t.Fatalf("missing-sidecar late workflow error = %v", err)
	}
}

func TestStagedWorkflowResolverAcceptsEquivalentAlias(t *testing.T) {
	resolver := stagedWorkflowResolver{workflows: map[string][]WorkflowStep{
		"github.com/owner/repo/path": {{Name: "remote", Prompt: "staged"}},
	}}
	ref, err := workflowrepo.ParseID("owner/repo/path")
	if err != nil {
		t.Fatal(err)
	}
	def, err := resolver.Resolve(ref)
	if err != nil {
		t.Fatal(err)
	}
	if len(def.Steps) != 1 || def.Steps[0].Prompt != "staged" {
		t.Fatalf("alias resolution = %+v", def)
	}
}

func TestResolveWorkflowReferencesWithDefaultPreservesAuthoredMap(t *testing.T) {
	const id = "owner/repo/path"
	workflows := map[string][]WorkflowStep{
		"local": {{Name: "local", Prompt: "local instructions"}},
	}
	fake := &fakeWorkflowResolver{defs: map[string]workflow.Definition{
		id: fakeWorkflowDefinition("remote", "remote"),
	}}
	resolved, _, err := ResolveWorkflowReferencesWithDefault(nil, workflows, id, fake)
	if err != nil {
		t.Fatal(err)
	}
	if got := resolved["local"][0].Prompt; got != "local instructions" {
		t.Fatalf("authored local workflow was discarded: %+v", resolved)
	}
	if got := resolved[id][0].Prompt; got != "remote design" {
		t.Fatalf("qualified default was not resolved: %+v", resolved)
	}
}

func TestResolveWorkflowReferencesWithDefaultRetainsItemDefinitions(t *testing.T) {
	const itemWorkflow = "owner/repo/item"
	const defaultWorkflow = "owner/repo/default"
	fake := &fakeWorkflowResolver{defs: map[string]workflow.Definition{
		itemWorkflow:    fakeWorkflowDefinition("item", "item"),
		defaultWorkflow: fakeWorkflowDefinition("default", "default"),
	}}
	resolved, _, err := ResolveWorkflowReferencesWithDefault(
		[]Item{{ID: "item", Workflow: itemWorkflow}},
		map[string][]WorkflowStep{},
		defaultWorkflow,
		fake,
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := resolved[itemWorkflow][0].Prompt; got != "item design" {
		t.Fatalf("item workflow was discarded while resolving the default: %+v", resolved)
	}
	if got := resolved[defaultWorkflow][0].Prompt; got != "default design" {
		t.Fatalf("default workflow was not resolved: %+v", resolved)
	}
}

func TestHostedLoadingDropsAuthoredQualifiedDefinitions(t *testing.T) {
	dir := t.TempDir()
	body := `local:
  - name: local
    prompt: local instructions
owner/repo/unused:
  - name: unused
    prompt: authored remote instructions
`
	if err := os.WriteFile(filepath.Join(dir, WorkflowFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	workflows, resolver, err := LoadHostedWorkflows("", dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := workflows["owner/repo/unused"]; ok {
		t.Fatal("authored qualified definition survived hosted loading")
	}
	state := NewDynamoDurableState(nil, "ns", nil, DurableStateOptions{Workflows: workflows, WorkflowResolver: resolver})
	_, _, _, _, err = state.durableWorkflowLaunch(Item{ID: "late", Workflow: "owner/repo/unused", Dir: "./late", Model: "org/m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "redeploy") {
		t.Fatalf("unused authored qualified definition was executable: %v", err)
	}
}

func TestQualifiedDefaultDoesNotUseAuthoredDefinition(t *testing.T) {
	const id = "owner/repo/path"
	workflows := map[string][]WorkflowStep{
		"local": {{Name: "local", Prompt: "local instructions"}},
		id:      {{Name: "authored", Prompt: "authored remote"}},
	}
	fake := &fakeWorkflowResolver{defs: map[string]workflow.Definition{
		id: fakeWorkflowDefinition("remote", "resolved"),
	}}
	resolved, _, err := ResolveWorkflowReferencesWithDefault(nil, workflows, id, fake)
	if err != nil {
		t.Fatal(err)
	}
	if got := resolved[id][0].Prompt; got != "resolved design" {
		t.Fatalf("qualified default used authored definition: %+v", resolved[id])
	}
	if fake.calls != 1 {
		t.Fatalf("qualified default resolver calls = %d", fake.calls)
	}
	if got := resolved["local"][0].Prompt; got != "local instructions" {
		t.Fatalf("local definition was lost: %+v", resolved)
	}
}

func TestStagedWorkflowResolverRejectsConflictingAliases(t *testing.T) {
	resolver := stagedWorkflowResolver{workflows: map[string][]WorkflowStep{
		"owner/repo/path":            {{Name: "one", Prompt: "short"}},
		"github.com/owner/repo/path": {{Name: "one", Prompt: "host"}},
	}}
	ref, err := workflowrepo.ParseID("owner/repo/path")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.Resolve(ref); err == nil || !strings.Contains(err.Error(), "conflicting staged aliases") {
		t.Fatalf("conflicting aliases error = %v", err)
	}
}

func TestStagedWorkflowResolverMatchesSSHAlias(t *testing.T) {
	resolver := stagedWorkflowResolver{workflows: map[string][]WorkflowStep{
		"git@github.com:owner/repo/path": {{Name: "one", Prompt: "ssh"}},
	}}
	ref, err := workflowrepo.ParseID("owner/repo/path")
	if err != nil {
		t.Fatal(err)
	}
	def, err := resolver.Resolve(ref)
	if err != nil {
		t.Fatal(err)
	}
	if len(def.Steps) != 1 || def.Steps[0].Prompt != "ssh" {
		t.Fatalf("SSH alias resolution = %+v", def)
	}
}

func TestStagedResolverIsConsultedDespiteMapEntry(t *testing.T) {
	const id = "owner/repo/path"
	state := NewDynamoDurableState(nil, "ns", nil, DurableStateOptions{
		Workflows: map[string][]WorkflowStep{id: {{Name: "authored", Prompt: "authored"}}},
		WorkflowResolver: stagedWorkflowResolver{workflows: map[string][]WorkflowStep{
			id: {{Name: "staged", Prompt: "staged"}},
		}},
	})
	launch, _, _, _, err := state.durableWorkflowLaunch(Item{ID: "item", Workflow: id, Dir: "./item", Model: "org/m"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if launch.Prompt != "staged" {
		t.Fatalf("map entry bypassed staged resolver: %+v", launch)
	}
}

func TestDurableCredentialReferenceErrorDoesNotEchoSecret(t *testing.T) {
	state := NewDynamoDurableState(nil, "ns", nil, DurableStateOptions{
		WorkflowResolver: stagedWorkflowResolver{workflows: map[string][]WorkflowStep{}},
	})
	_, _, _, _, err := state.durableWorkflowLaunch(Item{ID: "item", Workflow: "owner/repo/path?token=secret", Dir: "./item", Model: "org/m"}, nil)
	if err == nil {
		t.Fatal("credential-bearing durable workflow reference was accepted")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("durable error leaked the credential: %v", err)
	}
}

func TestDefaultWorkflowCredentialErrorDoesNotEchoSecret(t *testing.T) {
	_, _, err := ResolveWorkflowReferencesWithDefault(nil, map[string][]WorkflowStep{}, "owner/repo:secret", &fakeWorkflowResolver{})
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("default workflow error leaked credential: %v", err)
	}
	resolver := stagedWorkflowResolver{workflows: map[string][]WorkflowStep{}}
	ref, parseErr := workflowrepo.ParseID("owner/repo/path")
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	ref.Path = "path:user:secret"
	if _, err := resolver.Resolve(ref); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("staged resolver error leaked credential: %v", err)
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
