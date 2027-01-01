package factory

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestHostedNextDispatchResolvesAndChecksContext(t *testing.T) {
	workflows := map[string][]WorkflowStep{
		"wf": {
			{Name: "one", Prompt: "first", Context: []string{"repo"}},
			{Name: "two", Prompt: "second", Context: []string{"repo"}},
		},
	}
	manifest := NewContextManifest([]ContextItem{contextTestResolvedItem("repo", ContextRepoKind)})
	resolver := fakeContextResolver{manifest: manifest}
	item := Item{ID: "item", Workflow: "wf", Dir: "./item", Model: "org/model"}
	intent, err := hostedNextDispatchForWorkflow("ns", item, nil, workflows, "", resolver)
	if err != nil {
		t.Fatal(err)
	}
	if intent.Launch == nil || !sameContextManifest(intent.Launch.Context, manifest) {
		t.Fatalf("hosted launch context = %#v", intent.Launch)
	}
	state := &ItemState{
		Steps:       []StepState{{Name: "one", State: StepDone}, {Name: "two", State: StepPending}},
		ContextHash: "different",
	}
	if _, err := hostedNextDispatchForWorkflow("ns", item, state, workflows, "", resolver); err == nil {
		t.Fatal("changed context under recorded progress was accepted")
	}
}

type countingContextResolver struct {
	manifest *ContextManifest
	calls    int
}

func (r *countingContextResolver) ResolveContext([]string) (*ContextManifest, error) {
	r.calls++
	return r.manifest, nil
}

func TestDefaultWorkflowContextIsReusedWithoutAuthoringIt(t *testing.T) {
	workflows := twoStepWorkflows()
	for i := range workflows["design-build"] {
		workflows["design-build"][i].Context = []string{"repo", "skills"}
	}
	wl, path, rec := defaultWorkflowWorkList(t, itemsFile(itemSpec{id: "a", dir: t.TempDir(), instr: "do"}), workflows, "design-build", nil)
	defer wl.Close()
	resolver := &countingContextResolver{manifest: contextDispatchManifest(t)}
	wl.WithContextResolver(resolver)
	wl.pass(nil)
	if rec.launchCount() != 1 {
		t.Fatalf("default workflow launches = %d", rec.launchCount())
	}
	rec.end(0)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.Step == "implement" })
	if resolver.calls != 1 {
		t.Fatalf("first launch resolved context %d times", resolver.calls)
	}
	if _, err := wl.contextForWorkflow(Item{ID: "a"}, workflows["design-build"][1]); err != nil {
		t.Fatal(err)
	}
	if resolver.calls != 1 {
		t.Fatalf("second step re-resolved context; calls = %d", resolver.calls)
	}
	if wl.List()[0].Workflow != "" {
		t.Fatal("default workflow was written to the public item view")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "context:") {
		t.Fatalf("authored items file contains context: %s", data)
	}
}

func TestMemoryAttemptRecordsContextIdentityOnlyOnLaunch(t *testing.T) {
	store := NewMemoryAttemptStore()
	manifest := NewContextManifest([]ContextItem{contextTestResolvedItem("repo", ContextRepoKind)})
	item := Item{ID: "item", Workflow: "wf", Dir: "./item", Model: "org/model"}
	launch := item
	launch.Context = manifest
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: launch, Step: "one", StepIndex: 0, SessionID: "session", FactoryAPIURL: "http://factory.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if attempt.Dispatch.Item.Context != nil {
		t.Fatal("authored attempt snapshot contains context")
	}
	if attempt.Dispatch.Launch == nil || !sameContextManifest(attempt.Dispatch.Launch.Context, manifest) {
		t.Fatal("effective attempt launch lost context")
	}
	if attempt.State.ContextHash != contextHash(manifest) {
		t.Fatalf("attempt state context hash = %q, want %q", attempt.State.ContextHash, contextHash(manifest))
	}
}
