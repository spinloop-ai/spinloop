package factory

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func TestHostedFreshLaunchRejectsEditedModel(t *testing.T) {
	defs := []WorkflowStep{{Name: "prepare", Run: "printf ok"}}
	snapshot := snapshotWorkflowDefinition("release", defs)
	launch := dispatchItemFromItem(Item{
		ID: "wf", Workflow: "release", Model: "original", Dir: "./work", Priority: 2,
		Run: "printf ok", Step: "prepare", StepIndex: 1, StepCount: 1, DefinitionSnapshot: &snapshot,
	})
	intent := DispatchIntent{
		ItemID: "wf", AttemptID: "att_fresh",
		Item:   DispatchItem{ID: "wf", Workflow: "release", Model: "original", Dir: "./work", Priority: 2},
		Launch: &launch,
	}
	launch.Model = "edited"
	ds := NewDynamoDurableState(nil, "ns", nil, DurableStateOptions{})
	if _, _, _, _, err := hostedWorkflowLaunch(ds, intent, nil, false); err == nil || !strings.Contains(err.Error(), "model") {
		t.Fatalf("a fresh launch with an edited model was accepted: %v", err)
	}
}

func TestAllPendingRetryRetainsDefinitionFencing(t *testing.T) {
	defs := []WorkflowStep{{Name: "prepare", Prompt: "original"}}
	snapshot := snapshotWorkflowDefinition("release", defs)
	state := &ItemState{State: StateBacklog, Steps: []StepState{{Name: "prepare", State: StepPending}}}
	launch := dispatchItemFromItem(Item{
		ID: "wf", Workflow: "release", Prompt: "original", Step: "prepare", StepIndex: 1, StepCount: 1,
		DefinitionSnapshot: &snapshot,
	})
	index := 0
	intent := DispatchIntent{
		ItemID: "wf", AttemptID: "att_retry", Step: "prepare", StepIndex: &index,
		Item: DispatchItem{ID: "wf", Workflow: "release", DefinitionSnapshot: &snapshot}, Launch: &launch,
	}
	changed := NewDynamoDurableState(nil, "ns", nil, DurableStateOptions{Workflows: map[string][]WorkflowStep{
		"release": {{Name: "prepare", Prompt: "edited"}},
	}})
	if _, _, _, _, err := hostedWorkflowLaunch(changed, intent, state, true); err == nil || !strings.Contains(err.Error(), "definition changed") {
		t.Fatalf("an all-pending retry bypassed definition fencing: %v", err)
	}
}

func TestUndefinedWorkflowFailurePreservesStepsForRetry(t *testing.T) {
	wl, _, _ := testWorkList(t, "- id: wf\n  workflow: missing\n  dir: ./\n", func(store *memStore) {
		store.seedRecord("wf", ItemState{
			State: StateFailed, Step: "prepare",
			Steps: []StepState{{Name: "prepare", State: StepFailed}},
		})
	})
	if _, _, _, _, _, ok := wl.workflowStepForAdmission(wl.items[0]); ok {
		t.Fatal("an undefined workflow was admitted")
	}
	if got := wl.records["wf"]; len(got.Steps) != 1 || got.Steps[0].State != StepFailed {
		t.Fatalf("undefined workflow erased recorded steps: %+v", got)
	}
	if err := wl.Retry("wf"); err != nil {
		t.Fatalf("retrying the preserved workflow record: %v", err)
	}
	if got := wl.records["wf"]; len(got.Steps) != 1 || got.Steps[0].State != StepPending {
		t.Fatalf("retry did not preserve and requeue the step: %+v", got)
	}
}

func TestRemovedWorkflowAdmissionPreservesSteps(t *testing.T) {
	wl, _, _ := testWorkList(t, "- id: wf\n  prompt: do\n  dir: ./\n", func(store *memStore) {
		store.seedRecord("wf", ItemState{
			State: StateBacklog, Step: "prepare",
			Steps: []StepState{{Name: "prepare", State: StepPending}},
		})
	})
	wl.pass(nil)
	if got := wl.records["wf"]; len(got.Steps) != 1 || got.Steps[0].State != StepFailed {
		t.Fatalf("removing a workflow erased recorded steps: %+v", got)
	}
}

func TestDurableRetryRefusesRemovedWorkflowWithoutErasingSteps(t *testing.T) {
	ctx := context.Background()
	tbl := newHostedMemTable()
	item := Item{ID: "wf", Prompt: "do", Dir: "./", Model: "org/m"}
	seedHostedItem(tbl, item, 0)
	seedHostedState(t, tbl, "wf", ItemState{
		State: StateFailed, Step: "prepare",
		Steps: []StepState{{Name: "prepare", State: StepFailed}},
	})
	ds := NewDynamoDurableState(tbl, "ns", nil, DurableStateOptions{})
	if err := ds.Retry(ctx, "wf"); err == nil || !strings.Contains(err.Error(), "no longer names a workflow") {
		t.Fatalf("durable retry accepted a removed workflow: %v", err)
	}
	row, found, err := tbl.get(ctx, "ns", dynamoRowState+"wf")
	if err != nil || !found || !strings.Contains(attrStr(row, "doc"), "prepare") {
		t.Fatalf("durable retry erased the recorded steps: found=%v row=%+v err=%v", found, row, err)
	}
}

func TestResolvedLaunchRequiresSnapshotAndCompleteShape(t *testing.T) {
	item := dispatchItemFromItem(Item{ID: "wf", Step: "build", Run: "printf ok", StepIndex: 1, StepCount: 2})
	if err := validateDispatchItemInputMetadata(item); err == nil || !strings.Contains(err.Error(), "snapshot") {
		t.Fatalf("a snapshot-less resolved launch was accepted: %v", err)
	}
	for _, mutate := range []func(*DispatchItem){
		func(item *DispatchItem) { item.Step, item.Run, item.StepKind, item.InputFingerprint = "", "", "", "" },
		func(item *DispatchItem) {
			item.Step, item.Run, item.StepKind, item.InputFingerprint = "", "", "", ""
			item.StepCount = 2
		},
	} {
		candidate := item
		mutate(&candidate)
		if err := validateDispatchItemInputMetadata(candidate); err == nil {
			t.Fatal("step index/count alone bypassed resolved-launch validation")
		}
	}
}

type reviewWorkflowRaceTable struct {
	*hostedMemTable
	onGet func()
}

func (t *reviewWorkflowRaceTable) get(ctx context.Context, ns, kind string) (map[string]types.AttributeValue, bool, error) {
	row, found, err := t.hostedMemTable.get(ctx, ns, kind)
	if kind == dynamoRowWorkflow+"wf" && t.onGet != nil {
		hook := t.onGet
		t.onGet = nil
		hook()
	}
	return row, found, err
}

func (t *reviewWorkflowRaceTable) queryPrefix(ctx context.Context, ns, prefix string) ([]map[string]types.AttributeValue, error) {
	rows, err := t.hostedMemTable.queryPrefix(ctx, ns, prefix)
	if prefix == dynamoRowWorkflow && t.onGet != nil {
		hook := t.onGet
		t.onGet = nil
		hook()
	}
	return rows, err
}

type reviewPlainWorkflowTable struct{ dynamoTable }

func TestDynamoSnapshotIdenticalWriteChecksExistence(t *testing.T) {
	ctx := context.Background()
	base := newHostedMemTable()
	snapshot := snapshotWorkflowDefinition("release", []WorkflowStep{{Name: "prepare", Prompt: "same"}})
	if err := saveDynamoWorkflowInputs(ctx, base, "ns", map[string]workflowDefinitionSnapshot{"wf": snapshot}); err != nil {
		t.Fatal(err)
	}
	tbl := &reviewWorkflowRaceTable{hostedMemTable: base}
	tbl.onGet = func() { _ = base.del(ctx, "ns", dynamoRowWorkflow+"wf") }
	if err := saveDynamoWorkflowInputs(ctx, tbl, "ns", map[string]workflowDefinitionSnapshot{"wf": snapshot}); err == nil {
		t.Fatal("an identical snapshot write succeeded after a concurrent delete")
	}
}

func TestDynamoSnapshotDeletePreservesNewGeneration(t *testing.T) {
	ctx := context.Background()
	base := newHostedMemTable()
	oldSnapshot := snapshotWorkflowDefinition("release", []WorkflowStep{{Name: "prepare", Prompt: "old"}})
	newSnapshot := snapshotWorkflowDefinition("release", []WorkflowStep{{Name: "prepare", Prompt: "new"}})
	if err := saveDynamoWorkflowInputs(ctx, base, "ns", map[string]workflowDefinitionSnapshot{"wf": oldSnapshot}); err != nil {
		t.Fatal(err)
	}
	oldRow, found, err := base.get(ctx, "ns", dynamoRowWorkflow+"wf")
	if err != nil || !found {
		t.Fatalf("reading the observed snapshot: found=%v err=%v", found, err)
	}
	observed := dynamoWorkflowSnapshotGeneration{row: oldRow, found: true, observed: true}
	// Install the replacement before deletion, not after the delete helper's
	// own read. The observed generation must fence this stale delete.
	_ = base.del(ctx, "ns", dynamoRowWorkflow+"wf")
	if err := saveDynamoWorkflowInputs(ctx, base, "ns", map[string]workflowDefinitionSnapshot{"wf": newSnapshot}); err != nil {
		t.Fatal(err)
	}
	tbl := &reviewWorkflowRaceTable{hostedMemTable: base}
	if err := deleteDynamoWorkflowInput(ctx, tbl, "ns", "wf", observed); err == nil {
		t.Fatal("a stale snapshot delete succeeded after a new generation was installed")
	}
	row, found, err := base.get(ctx, "ns", dynamoRowWorkflow+"wf")
	if err != nil || !found {
		t.Fatalf("new snapshot was deleted: found=%v err=%v", found, err)
	}
	doc, _ := json.Marshal(newSnapshot)
	if attrStr(row, "doc") != string(doc) {
		t.Fatalf("snapshot generation changed: %s", attrStr(row, "doc"))
	}
}

func TestDynamoSnapshotMutationsFailClosedWithoutConditionalWriter(t *testing.T) {
	ctx := context.Background()
	base := newHostedMemTable()
	snapshot := snapshotWorkflowDefinition("release", []WorkflowStep{{Name: "prepare", Prompt: "same"}})
	if err := saveDynamoWorkflowInputs(ctx, base, "ns", map[string]workflowDefinitionSnapshot{"wf": snapshot}); err != nil {
		t.Fatal(err)
	}
	plain := &reviewPlainWorkflowTable{dynamoTable: base}
	if err := saveDynamoWorkflowInputs(ctx, plain, "ns", map[string]workflowDefinitionSnapshot{"wf": snapshot}); err == nil {
		t.Fatal("snapshot write succeeded without conditional primitives")
	}
	row, found, err := base.get(ctx, "ns", dynamoRowWorkflow+"wf")
	if err != nil || !found {
		t.Fatalf("reading the observed snapshot: found=%v err=%v", found, err)
	}
	observed := dynamoWorkflowSnapshotGeneration{row: row, found: true, observed: true}
	if err := deleteDynamoWorkflowInput(ctx, plain, "ns", "wf", observed); err == nil {
		t.Fatal("snapshot delete succeeded without conditional primitives")
	}
	if _, found, _ := base.get(ctx, "ns", dynamoRowWorkflow+"wf"); !found {
		t.Fatal("fail-closed snapshot operation removed the row")
	}
}

func TestDynamoSnapshotUpdateUsesObservedGeneration(t *testing.T) {
	ctx := context.Background()
	base := newHostedMemTable()
	oldSnapshot := snapshotWorkflowDefinition("release", []WorkflowStep{{Name: "prepare", Prompt: "old"}})
	newSnapshot := snapshotWorkflowDefinition("release", []WorkflowStep{{Name: "prepare", Prompt: "new"}})
	if err := saveDynamoWorkflowInputs(ctx, base, "ns", map[string]workflowDefinitionSnapshot{"wf": oldSnapshot}); err != nil {
		t.Fatal(err)
	}
	store := &dynamoStore{w: &dynamoState{tbl: base, ns: "ns"}}
	if _, err := store.loadWorkflowInputs("wf"); err != nil {
		t.Fatal(err)
	}
	observed := store.workflowInputGenerations["wf"]
	// A legitimate edit replaces the observed document.
	if err := saveDynamoWorkflowInputs(ctx, base, "ns", map[string]workflowDefinitionSnapshot{"wf": newSnapshot}); err != nil {
		t.Fatalf("a legitimate snapshot update was refused: %v", err)
	}
	row, found, err := base.get(ctx, "ns", dynamoRowWorkflow+"wf")
	if err != nil || !found {
		t.Fatalf("updated snapshot: found=%v err=%v", found, err)
	}
	doc, _ := json.Marshal(newSnapshot)
	if attrStr(row, "doc") != string(doc) {
		t.Fatalf("snapshot was not updated: %s", attrStr(row, "doc"))
	}
	// Replaying the write with the old observed generation must not overwrite
	// the newer document.
	third := snapshotWorkflowDefinition("release", []WorkflowStep{{Name: "prepare", Prompt: "third"}})
	write, err := dynamoWorkflowSnapshotPutWrite("wf", third, observed)
	if err != nil {
		t.Fatal(err)
	}
	if err := transactDurableWrites(ctx, base, "ns", []durableWrite{write}); err == nil {
		t.Fatal("a stale snapshot writer overwrote a newer generation")
	}
}

func TestDurableAbortPreservesEffectiveDefaultModelForPlainItem(t *testing.T) {
	ctx := context.Background()
	tbl := newHostedMemTable()
	state := hostedTestState(tbl, newMemObjects())
	item := Item{ID: "plain", Prompt: "do", Dir: "./plain"}
	seedHostedItem(tbl, item, 0)
	running := ItemState{State: StateRunning, AttemptID: "att_current"}
	attrs, err := durableStateAttrsForAttempt(item.ID, running, "2026-01-01T00:00:00Z", "att_current")
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(ctx, "ns", dynamoRowState+item.ID, attrs); err != nil {
		t.Fatal(err)
	}
	effective := item
	effective.Model = "org/default"
	active := DispatchIntent{Namespace: "ns", ItemID: item.ID, AttemptID: "att_current", TaskARN: fargateTestTaskARN,
		Operation: OutboxOperationDispatch, Dispatch: true, Item: dispatchItemFromItem(effective)}
	active = withAuthoredModel(active, item.Model)
	row, err := durableIntentRow(active, OutboxStatusRunning)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(ctx, "ns", dynamoRowOutbox+active.AttemptID, row); err != nil {
		t.Fatal(err)
	}
	state.attemptID = func() (string, error) { return "att_abort", nil }
	if err := state.Abort(ctx, item.ID); err != nil {
		t.Fatal(err)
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
	next, err := hostedNextDispatch("ns", abortIntent.Item.item(), &ItemState{State: StateBacklog}, state.workflows, tbl)
	if err != nil {
		t.Fatal(err)
	}
	inheritAuthoredModel(next, abortIntent)
	if next.Item.Model != "org/default" || next.AuthoredModel == nil || *next.AuthoredModel != "" {
		t.Fatalf("replacement lost effective or authored model: %+v", next)
	}
}
