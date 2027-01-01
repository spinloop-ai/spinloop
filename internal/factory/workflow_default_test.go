package factory

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/spinloop-ai/spinloop/internal/workflow"
)

func defaultWorkflowWorkList(t *testing.T, content string, workflows map[string][]WorkflowStep, defaultWorkflow string, resolver WorkflowResolver) (*WorkList, string, *stepRecorder) {
	t.Helper()
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	d.start = rec.start
	path := writeItems(t, content)
	backlogDefault := defaultWorkflow
	if resolver != nil {
		// The fake is installed after construction; these remote-default
		// fixtures already carry prompt, so parsing needs no default.
		backlogDefault = ""
	}
	wl, err := NewWorkList(&fileBacklog{path: path, defaultWorkflow: backlogDefault}, newMemStore(t), d, "http://gateway:4000", workflows, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resolver != nil {
		wl.workflowResolver = resolver
		if _, err := wl.WithDefaultWorkflow(defaultWorkflow); err != nil {
			t.Fatal(err)
		}
	}
	return wl, path, rec
}

func TestWorkListDefaultWorkflowRunsWithoutChangingAuthoredItem(t *testing.T) {
	wl, path, rec := defaultWorkflowWorkList(t, itemsFile(itemSpec{id: "a", dir: t.TempDir(), instr: "do"}), twoStepWorkflows(), "design-build", nil)
	wl.pass(nil)
	if rec.launchCount() != 1 {
		t.Fatalf("default workflow launches = %d, want 1", rec.launchCount())
	}
	if got := rec.at(0).prompt(); got != "design the thing\n\ndo" {
		t.Fatalf("default first-step prompt = %q", got)
	}
	if got := wl.List()[0].Workflow; got != "" {
		t.Fatalf("the API view acquired the default workflow %q", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "workflow:") {
		t.Fatalf("the authored items file was rewritten with a workflow: %s", data)
	}
	rec.end(0)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.Step == "implement" })
	wl.pass(nil)
	rec.end(1)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.State == StateDone })
}

func TestWorkListExplicitWorkflowWinsOverDefault(t *testing.T) {
	workflows := twoStepWorkflows()
	workflows["other"] = []WorkflowStep{{Name: "other", Prompt: "other step"}}
	wl, _, rec := defaultWorkflowWorkList(t, itemsFile(itemSpec{id: "a", dir: t.TempDir(), workflow: "other"}), workflows, "design-build", nil)
	wl.pass(nil)
	if got := rec.at(0).prompt(); got != "other step" {
		t.Fatalf("explicit workflow prompt = %q, want other step", got)
	}
	if got := wl.List()[0].Workflow; got != "other" {
		t.Fatalf("authored workflow = %q, want other", got)
	}
	rec.end(0)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.State == StateDone })
}

func TestWorkListDefaultOnlyItemAndNoDefaultCompatibility(t *testing.T) {
	oneStep := map[string][]WorkflowStep{"design-build": {{Name: "design", Prompt: "design"}}}
	content := "- id: a\n  dir: " + t.TempDir() + "\n  model: org/m\n"
	wl, path, rec := defaultWorkflowWorkList(t, content, oneStep, "design-build", nil)
	wl.pass(nil)
	if got := rec.at(0).prompt(); got != "design" {
		t.Fatalf("default-only prompt = %q", got)
	}
	if got := wl.List()[0].Workflow; got != "" {
		t.Fatalf("default-only API view acquired workflow %q", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "workflow:") {
		t.Fatalf("default-only authored file was changed: %s", data)
	}
	rec.end(0)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.State == StateDone })

	plain, _, plainRec := defaultWorkflowWorkList(t, itemsFile(itemSpec{id: "plain", dir: t.TempDir(), instr: "do"}), nil, "", nil)
	plain.pass(nil)
	if got := plainRec.at(0).prompt(); got != "do" {
		t.Fatalf("no-default plain prompt = %q, want do", got)
	}
	plainRec.end(0)
	awaitRecord(t, plain, "plain", func(st ItemState) bool { return st.State == StateDone })
}

func TestWorkListAddDefaultOnlyItem(t *testing.T) {
	oneStep := map[string][]WorkflowStep{"design-build": {{Name: "design", Prompt: "design"}}}
	wl, path, _ := defaultWorkflowWorkList(t, "[]\n", oneStep, "design-build", nil)
	item := Item{ID: "added", Dir: t.TempDir(), Model: "org/m"}
	if err := wl.Add(item); err != nil {
		t.Fatalf("API add with a configured default: %v", err)
	}
	if got := wl.List()[0].Workflow; got != "" {
		t.Fatalf("API-added item acquired workflow %q", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "workflow: design-build") {
		t.Fatalf("API add wrote the default into the items file: %s", data)
	}
	items, err := LoadItemsWithWorkflowDefault(path, "design-build")
	if err != nil {
		t.Fatalf("the authored default-only file cannot be reloaded: %v", err)
	}
	if len(items) != 1 || items[0].Workflow != "" {
		t.Fatalf("API add changed the authored workflow: %+v", items)
	}
}

func TestWorkListQualifiedDefaultUsesRepositoryResolver(t *testing.T) {
	const id = "spinloop-ai/spinloop-workflows/design-build-review"
	fake := &fakeWorkflowResolver{defs: map[string]workflow.Definition{
		id: fakeWorkflowDefinition("design-build-review", "remote"),
	}}
	wl, _, rec := defaultWorkflowWorkList(t, itemsFile(itemSpec{id: "a", dir: t.TempDir(), instr: "do"}), nil, id, fake)
	wl.pass(nil)
	if got := rec.at(0).prompt(); got != "remote design\n\ndo" {
		t.Fatalf("qualified default prompt = %q", got)
	}
	if fake.calls != 1 {
		t.Fatalf("qualified default resolver calls = %d, want 1", fake.calls)
	}
	rec.end(0)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.Step == "implement" })
	wl.pass(nil)
	rec.end(1)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.State == StateDone })
	if fake.calls != 1 {
		t.Fatalf("qualified default was resolved more than once: %d", fake.calls)
	}
}

func TestDurableDefaultWorkflowPreservesAuthoredItem(t *testing.T) {
	tbl := newHostedMemTable()
	state := hostedTestState(tbl, newMemObjects())
	state.defaultWorkflow = "design-build"
	if err := state.Add(context.Background(), Item{ID: "a", Dir: "./a"}); err != nil {
		t.Fatalf("default-only durable add: %v", err)
	}
	itemRow, ok := tbl.rows[tkey("ns", dynamoRowItem+"a")]
	if !ok || attrStr(itemRow, "workflow") != "" {
		t.Fatalf("durable item row acquired a workflow: %+v", itemRow)
	}
	outboxRow, ok := tbl.rows[tkey("ns", dynamoRowOutbox+"att_test")]
	if !ok {
		t.Fatal("durable dispatch intent was not written")
	}
	intent, err := durableIntentFromRow(outboxRow)
	if err != nil {
		t.Fatal(err)
	}
	if intent.Item.Workflow != "" || intent.Launch == nil || intent.Launch.Workflow != "design-build" || intent.Step != "design" {
		t.Fatalf("default durable intent = %+v", intent)
	}
	views, err := state.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].Workflow != "" {
		t.Fatalf("durable API view acquired the default: %+v", views)
	}

	plainTbl := newHostedMemTable()
	plainState := hostedTestState(plainTbl, newMemObjects())
	if err := plainState.Add(context.Background(), Item{ID: "plain", Dir: "./plain"}); err == nil || !strings.Contains(err.Error(), "neither") {
		t.Fatalf("no-default durable default-only item should remain invalid: %v", err)
	}
}

func TestDurableQualifiedDefaultUsesRepositoryResolver(t *testing.T) {
	const id = "spinloop-ai/spinloop-workflows/design-build-review"
	fake := &fakeWorkflowResolver{defs: map[string]workflow.Definition{
		id: fakeWorkflowDefinition("design-build-review", "remote"),
	}}
	tbl := newHostedMemTable()
	state := NewDynamoDurableState(tbl, "ns", newMemObjects(), DurableStateOptions{
		ModelRules: ModelRules{Default: "org/default"}, WorkflowResolver: fake, DefaultWorkflow: id,
	})
	state.now = func() time.Time { return time.Date(2026, 12, 20, 1, 2, 3, 0, time.UTC) }
	state.attemptID = func() (string, error) { return "att_remote", nil }
	if err := state.Add(context.Background(), Item{ID: "remote", Prompt: "do", Dir: "./remote"}); err != nil {
		t.Fatal(err)
	}
	row, ok := tbl.rows[tkey("ns", dynamoRowOutbox+"att_remote")]
	if !ok {
		t.Fatal("qualified default dispatch was not written")
	}
	intent, err := durableIntentFromRow(row)
	if err != nil {
		t.Fatal(err)
	}
	if intent.Item.Workflow != "" || intent.Launch == nil || intent.Launch.Workflow != id || fake.calls != 1 {
		t.Fatalf("qualified durable default intent = %+v, resolver calls %d", intent, fake.calls)
	}
}

func TestDurableDefaultWorkflowRetryAndAbortKeepStepProgress(t *testing.T) {
	t.Run("retry", func(t *testing.T) {
		tbl := newHostedMemTable()
		state := hostedTestState(tbl, newMemObjects())
		state.defaultWorkflow = "design-build"
		item := Item{ID: "a", Dir: "./a"}
		seedHostedItem(tbl, item, 0)
		seedHostedState(t, tbl, "a", ItemState{State: StateFailed, Steps: []StepState{
			{Name: "design", State: StepFailed}, {Name: "build", State: StepPending},
		}})
		seedWorkflowDefinitionSnapshot(t, tbl, "ns", "a", "design-build", state.workflows["design-build"])
		if err := state.Retry(context.Background(), "a"); err != nil {
			t.Fatalf("retry with default workflow: %v", err)
		}
		row := tbl.rows[tkey("ns", dynamoRowOutbox+"att_test")]
		intent, err := durableIntentFromRow(row)
		if err != nil {
			t.Fatal(err)
		}
		if intent.Item.Workflow != "" || intent.Launch == nil || intent.Launch.Workflow != "design-build" || intent.Step != "design" {
			t.Fatalf("retry intent = %+v", intent)
		}
	})

	t.Run("abort", func(t *testing.T) {
		tbl := newHostedMemTable()
		state := hostedTestState(tbl, newMemObjects())
		state.defaultWorkflow = "design-build"
		item := Item{ID: "a", Dir: "./a"}
		seedHostedItem(tbl, item, 0)
		running := ItemState{State: StateRunning, Steps: []StepState{
			{Name: "design", State: StepRunning}, {Name: "build", State: StepPending},
		}}
		attrs, err := durableStateAttrsForAttempt("a", running, "2026-01-01T00:00:00Z", "att_current")
		if err != nil {
			t.Fatal(err)
		}
		if err := tbl.put(context.Background(), "ns", dynamoRowState+"a", attrs); err != nil {
			t.Fatal(err)
		}
		effectiveItem := item
		effectiveItem.Model = "org/default"
		current := DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: "att_current", TaskARN: fargateTestTaskARN,
			Operation: OutboxOperationDispatch, Dispatch: true, Item: dispatchItemFromItem(effectiveItem)}
		current = withAuthoredModel(current, item.Model)
		row, err := durableIntentRow(current, OutboxStatusRunning)
		if err != nil {
			t.Fatal(err)
		}
		if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+current.AttemptID, row); err != nil {
			t.Fatal(err)
		}
		state.attemptID = func() (string, error) { return "att_abort", nil }
		if err := state.Abort(context.Background(), "a"); err != nil {
			t.Fatalf("abort with default workflow: %v", err)
		}
		abortRow, ok := tbl.rows[tkey("ns", dynamoRowOutbox+"att_abort")]
		if !ok {
			t.Fatal("abort intent was not written")
		}
		abortIntent, err := durableIntentFromRow(abortRow)
		if err != nil {
			t.Fatal(err)
		}
		if abortIntent.Item.Model != "org/default" || abortIntent.AuthoredModel == nil || *abortIntent.AuthoredModel != "" {
			t.Fatalf("abort lost effective or authored model: %+v", abortIntent)
		}
		views, err := state.List(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(views) != 1 || views[0].State != StateBacklog || len(views[0].Steps) != 2 || views[0].Steps[0].State != StepPending {
			t.Fatalf("abort did not preserve default workflow progress: %+v", views)
		}
	})
}

func TestHostedDefaultWorkflowChainsNextStepWithoutChangingItem(t *testing.T) {
	oldAttempt, oldClock := hostedFargateAttemptID, hostedFargateClock
	hostedFargateAttemptID = func() (string, error) { return "att_next", nil }
	hostedFargateClock = func() time.Time { return time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { hostedFargateAttemptID, hostedFargateClock = oldAttempt, oldClock })

	tbl := newHostedMemTable()
	workflows := twoStepWorkflows()
	intent, err := hostedNextDispatchForWorkflow("ns", Item{ID: "wf", Prompt: "brief", Dir: "./wf", Model: "org/m"}, nil, workflows, "design-build")
	if err != nil {
		t.Fatal(err)
	}
	intent.AttemptID = "att_first"
	attrs, err := durableIntentRow(*intent, OutboxStatusPending)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+intent.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	run, err := beginHostedFargateRunWithDefault(context.Background(), tbl, tbl, "ns", *intent, fargateLaunchSpec{SessionID: "ses_first"}, workflows, "design-build")
	if err != nil {
		t.Fatal(err)
	}
	if err := finishHostedFargateRun(context.Background(), tbl, run, nil); err != nil {
		t.Fatal(err)
	}
	nextRow, ok, err := tbl.get(context.Background(), "ns", dynamoRowOutbox+"att_next")
	if err != nil || !ok {
		t.Fatalf("next default workflow dispatch missing: %v, %v", ok, err)
	}
	next, err := durableIntentFromRow(nextRow)
	if err != nil {
		t.Fatal(err)
	}
	if next.Item.Workflow != "" || next.Launch == nil || next.Launch.Workflow != "design-build" || next.Step != "implement" {
		t.Fatalf("next default workflow intent = %+v", next)
	}
	if _, err := beginHostedFargateRunWithDefault(context.Background(), tbl, tbl, "ns", next, fargateLaunchSpec{ItemID: "wf", AttemptID: next.AttemptID, SessionID: "ses_next"}, workflows, "design-build"); err != nil {
		t.Fatalf("next default workflow supervisor could not claim the handoff: %v", err)
	}
}

func TestDynamoAttemptDefaultWorkflowKeepsAuthoredItem(t *testing.T) {
	authored := Item{ID: "wf", Prompt: "brief", Dir: "./wf", Model: "org/m"}
	workflows := twoStepWorkflows()
	_, store := newAttemptTestStore(t, authored, workflows)

	firstLaunch := authored
	firstLaunch.Workflow = "design-build"
	firstLaunch.Prompt = "design the thing\n\nbrief"
	first, err := store.BeginAttempt(context.Background(), AttemptRequest{
		Item: authored, Launch: firstLaunch, Step: "design", StepIndex: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.Dispatch.Item.Workflow != "" || first.Dispatch.Launch == nil || first.Dispatch.Launch.Workflow != "design-build" {
		t.Fatalf("default attempt mixed authored and effective workflows: %+v", first.Dispatch)
	}
	if _, err := store.CompleteAttempt(context.Background(), first.AttemptID, first.Credential, AttemptCompletion{
		ClaimID: first.ClaimID, Status: "done", Result: "designed",
	}); err != nil {
		t.Fatal(err)
	}
	secondLaunch := authored
	secondLaunch.Workflow = "design-build"
	secondLaunch.Prompt = "implement the design"
	second, err := store.BeginAttempt(context.Background(), AttemptRequest{
		Item: authored, Launch: secondLaunch, Step: "implement", StepIndex: 1,
	})
	if err != nil {
		t.Fatalf("next default workflow attempt: %v", err)
	}
	if second.Dispatch.Item.Workflow != "" || second.Dispatch.Launch == nil || second.Dispatch.Launch.Workflow != "design-build" || second.Step != "implement" {
		t.Fatalf("next default attempt = %+v", second.Dispatch)
	}
}
