package factory

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/workflow"
	"github.com/spinloop-ai/spinloop/internal/workflowrepo"
)

type fakeWorkflowResolver struct {
	defs  map[string]workflow.Definition
	err   error
	calls int
}

func (f *fakeWorkflowResolver) Resolve(ref workflowrepo.Reference) (workflow.Definition, error) {
	f.calls++
	if f.err != nil {
		return workflow.Definition{}, f.err
	}
	def, ok := f.defs[ref.ID()]
	if !ok {
		return workflow.Definition{}, fmt.Errorf("no definition for %s", ref.ID())
	}
	return def, nil
}

func fakeWorkflowDefinition(name, instruction string) workflow.Definition {
	return workflow.Definition{Name: name, Steps: []workflow.Step{
		{Name: "design", Instructions: instruction + " design"},
		{Name: "implement", Instructions: instruction + " implement"},
	}}
}

func TestResolveWorkflowReferencesShortAndSSHIDs(t *testing.T) {
	shortID := "spinloop-ai/spinloop-workflows/design-build-review"
	sshID := "git@github.com:another-org/some-workflows/some-workflow"
	fake := &fakeWorkflowResolver{defs: map[string]workflow.Definition{
		shortID: fakeWorkflowDefinition("design-build-review", "shared"),
		sshID:   fakeWorkflowDefinition("some-workflow", "ssh"),
	}}
	local := map[string][]WorkflowStep{"local": {{Name: "local", Instructions: "local instruction"}}}
	items := []Item{
		{ID: "local-item", Workflow: "local"},
		{ID: "short-item", Workflow: shortID},
		{ID: "ssh-item", Workflow: sshID},
	}
	resolved, resolver, err := resolveWorkflowReferences(items, local, fake)
	if err != nil {
		t.Fatal(err)
	}
	if resolver != fake || fake.calls != 2 {
		t.Fatalf("resolver calls = %d, want 2", fake.calls)
	}
	if len(resolved["local"]) != 1 || resolved["local"][0].Instructions != "local instruction" {
		t.Fatal("local workflow definition changed")
	}
	if len(resolved[shortID]) != 2 || resolved[shortID][0].Instructions != "shared design" {
		t.Fatalf("short ID was not resolved: %+v", resolved[shortID])
	}
	if len(resolved[sshID]) != 2 || resolved[sshID][0].Instructions != "ssh design" {
		t.Fatalf("SSH ID was not resolved: %+v", resolved[sshID])
	}
}

func TestResolveWorkflowReferencesUnavailableNamesItem(t *testing.T) {
	fake := &fakeWorkflowResolver{err: errors.New("offline; run spinloop workflow pull")}
	_, _, err := resolveWorkflowReferences([]Item{{ID: "remote-item", Workflow: "spinloop-ai/spinloop-workflows/openspec"}}, nil, fake)
	if err == nil || !strings.Contains(err.Error(), "remote-item") || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("unavailable remote workflow error = %v", err)
	}
}

func TestWorkListResolvesQualifiedItemAtAdmission(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	wl, _ := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(itemSpec{id: "plain", dir: t.TempDir(), instr: "plain"}), twoStepWorkflows())
	const id = "spinloop-ai/spinloop-workflows/design-build-review"
	fake := &fakeWorkflowResolver{defs: map[string]workflow.Definition{
		id: fakeWorkflowDefinition("design-build-review", "remote"),
	}}
	wl.workflowResolver = fake
	wl.items = []Item{{ID: "remote", Workflow: id, Dir: t.TempDir(), Model: "org/m"}}

	wl.pass(nil)
	if rec.launchCount() != 1 || fake.calls != 1 {
		t.Fatalf("first admission launches = %d, resolver calls = %d", rec.launchCount(), fake.calls)
	}
	if got := rec.at(0).prompt(); got != "remote design" {
		t.Fatalf("remote first-step prompt = %q", got)
	}
	rec.end(0)
	awaitRecord(t, wl, "remote", func(st ItemState) bool { return st.Step == "implement" })
	wl.pass(nil)
	rec.end(1)
	awaitRecord(t, wl, "remote", func(st ItemState) bool { return st.State == StateDone })
	if fake.calls != 1 {
		t.Fatalf("the run resolved the same workflow more than once: %d", fake.calls)
	}
}

func TestWorkListFailsUnavailableQualifiedItemAlone(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	wl, _ := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(itemSpec{id: "plain", dir: t.TempDir(), instr: "plain"}), twoStepWorkflows())
	const id = "spinloop-ai/spinloop-workflows/openspec"
	wl.workflowResolver = &fakeWorkflowResolver{err: errors.New("offline; run spinloop workflow pull")}
	wl.items = []Item{{ID: "remote", Workflow: id, Dir: t.TempDir(), Model: "org/m"}}

	wl.pass(nil)
	st, ok := recordOf(wl, "remote")
	if !ok || st.State != StateFailed || !strings.Contains(st.Why, id) || !strings.Contains(st.Why, "offline") {
		t.Fatalf("unavailable remote item record = %+v", st)
	}
	if rec.launchCount() != 0 {
		t.Fatal("an unavailable remote workflow launched an agent")
	}
}

func TestDurableWorkflowLaunchResolvesQualifiedID(t *testing.T) {
	const id = "spinloop-ai/spinloop-workflows/design-build-review"
	fake := &fakeWorkflowResolver{defs: map[string]workflow.Definition{
		id: fakeWorkflowDefinition("design-build-review", "durable"),
	}}
	state := NewDynamoDurableState(nil, "ns", nil, DurableStateOptions{WorkflowResolver: fake})
	item := Item{ID: "remote", Workflow: id, Dir: "./remote", Model: "org/m"}
	launch, step, index, _, err := state.durableWorkflowLaunch(item, nil)
	if err != nil {
		t.Fatal(err)
	}
	if step != "design" || index != 0 || launch.Instructions != "durable design" {
		t.Fatalf("durable launch = %+v, step %q, index %d", launch, step, index)
	}
	if _, _, _, _, err := state.durableWorkflowLaunch(item, nil); err != nil {
		t.Fatal(err)
	}
	if fake.calls != 1 {
		t.Fatalf("durable state resolved the workflow repeatedly: %d", fake.calls)
	}
}
