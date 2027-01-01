package factory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkflowContextIntegrationAcrossDispatchAndAgentCore(t *testing.T) {
	manifest := contextDispatchManifest(t)
	workflows := map[string][]WorkflowStep{
		"wf": {{Name: "one", Prompt: "work", Context: []string{"repo", "skills"}}},
	}
	resolver := fakeContextResolver{manifest: manifest}
	state := NewDynamoDurableState(nil, "ns", nil, DurableStateOptions{Workflows: workflows, ContextResolver: resolver})
	launch, _, _, _, err := state.durableWorkflowLaunch(Item{ID: "integration", Workflow: "wf"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !sameContextManifest(launch.Context, manifest) {
		t.Fatalf("workflow launch context = %#v", launch.Context)
	}

	work := t.TempDir()
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	dispatcher := NewDispatcher(h, "http://gateway:4000", "gw", "token", false)
	dispatcher.start = rec.start
	item := launch.item()
	item.Dir = work
	item.Model = "org/model"
	child, _, err := dispatcher.Launch(item, filepath.Join(work, "integration.log"))
	if err != nil {
		t.Fatal(err)
	}
	if child == nil {
		t.Fatal("no child")
	}
	defer rec.end(0)
	for _, path := range []string{
		filepath.Join(ItemWorkspaceDir(work), ".spinloop", "context", "repo", "README.md"),
		filepath.Join(ItemWorkspaceDir(work), ".agents", "skills", "foo", "SKILL.md"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("integrated context file %s: %v", path, err)
		}
	}
	if prompt := rec.at(0).prompt(); !strings.Contains(prompt, "Use foo.") {
		t.Fatalf("integrated skill prompt = %q", prompt)
	}

	bundle, err := createContextBundle(launch.Context)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(bundle)
	payload, err := json.Marshal(agentcoreRuntimeInput{
		ContextBundle: "s3://bucket/workspaces/attempts/attempt/context.tar.gz",
		ContextHash:   hex.EncodeToString(digest[:]), ContextManifestHash: contextHash(launch.Context),
	})
	if err != nil {
		t.Fatal(err)
	}
	var input agentcoreRuntimeInput
	if err := json.Unmarshal(payload, &input); err != nil {
		t.Fatal(err)
	}
	if input.ContextHash == "" || input.ContextManifestHash != contextHash(manifest) || len(bundle) == 0 {
		t.Fatalf("integrated AgentCore payload = %+v", input)
	}
}
