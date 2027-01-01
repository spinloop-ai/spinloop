package factory

import (
	"errors"
	"testing"
)

type fakeContextResolver struct {
	manifest *ContextManifest
	err      error
}

func (f fakeContextResolver) ResolveContext(ids []string) (*ContextManifest, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.manifest, nil
}

func TestResolveContextManifest(t *testing.T) {
	resolver := fakeContextResolver{manifest: NewContextManifest([]ContextItem{contextTestResolvedItem("repo", ContextRepoKind)})}
	manifest, err := resolveContextManifest(resolver, []string{"repo"})
	if err != nil {
		t.Fatal(err)
	}
	if manifest == nil || manifest.Hash == "" || !sameContextIDs(manifest, []string{"repo"}) {
		t.Fatalf("manifest = %#v", manifest)
	}
	if _, err := resolveContextManifest(nil, []string{"repo"}); err == nil {
		t.Fatal("expected a missing registry error")
	}
	resolver.err = errors.New("unknown context")
	if _, err := resolveContextManifest(resolver, []string{"repo"}); err == nil {
		t.Fatal("expected resolver error")
	}
}

func TestDispatchItemCarriesContextWithoutAuthoringIt(t *testing.T) {
	manifest := NewContextManifest([]ContextItem{contextTestResolvedItem("repo", ContextRepoKind)})
	item := Item{ID: "item", Context: manifest}
	dispatch := dispatchItemFromItem(item)
	if !sameContextManifest(dispatch.Context, manifest) {
		t.Fatal("dispatch lost context")
	}
	if got := dispatch.item().Context; !sameContextManifest(got, manifest) {
		t.Fatal("dispatch item conversion lost context")
	}
	if got := fileItemFromItem(item); got.ID != "item" {
		t.Fatalf("authored item = %#v", got)
	}
}

func TestDurableWorkflowLaunchChecksContextHash(t *testing.T) {
	workflows := map[string][]WorkflowStep{
		"wf": {{Name: "one", Prompt: "work", Context: []string{"repo"}}},
	}
	resolver := fakeContextResolver{manifest: NewContextManifest([]ContextItem{contextTestResolvedItem("repo", ContextRepoKind)})}
	state := NewDynamoDurableState(nil, "ns", nil, DurableStateOptions{Workflows: workflows, ContextResolver: resolver})
	item := Item{ID: "item", Workflow: "wf"}
	launch, _, _, _, err := state.durableWorkflowLaunch(item, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !sameContextManifest(launch.Context, resolver.manifest) {
		t.Fatalf("launch context = %#v", launch.Context)
	}
	recorded := &ItemState{Steps: []StepState{{Name: "one", State: StepPending}}, ContextHash: "different"}
	if _, _, _, _, err := state.durableWorkflowLaunch(item, recorded); err == nil {
		t.Fatal("expected a context mismatch error")
	}
}
