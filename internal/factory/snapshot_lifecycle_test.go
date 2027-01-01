package factory

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

type snapshotLifecycleRaceTable struct {
	*hostedMemTable
	before func([]durableWrite)
	after  func([]durableWrite)
}

func (t *snapshotLifecycleRaceTable) transact(ctx context.Context, ns string, writes []durableWrite) error {
	if t.before != nil {
		hook := t.before
		t.before = nil
		hook(writes)
	}
	err := t.hostedMemTable.transact(ctx, ns, writes)
	if err == nil && t.after != nil {
		hook := t.after
		t.after = nil
		hook(writes)
	}
	return err
}

func snapshotLifecycleDefinitions() map[string][]WorkflowStep {
	return map[string][]WorkflowStep{
		"design-build": {
			{Name: "design", Prompt: "design it"},
			{Name: "build", Prompt: "build it"},
		},
	}
}

func newSnapshotLifecycleState(tbl dynamoTable) *DynamoDurableState {
	state := NewDynamoDurableState(tbl, "ns", nil, DurableStateOptions{
		ModelRules: ModelRules{Default: "org/default"},
		Workflows:  snapshotLifecycleDefinitions(),
	})
	state.now = func() time.Time { return time.Date(2026, 12, 20, 1, 2, 3, 0, time.UTC) }
	state.attemptID = func() (string, error) { return "att_test", nil }
	return state
}

func snapshotLifecycleItem() Item {
	return Item{ID: "wf", Workflow: "design-build", Prompt: "brief", Dir: "./wf", Model: "org/m"}
}

func seedSnapshotLifecycleRetry(t *testing.T, tbl *hostedMemTable) {
	t.Helper()
	ctx := context.Background()
	item := snapshotLifecycleItem()
	seedHostedItem(tbl, item, 0)
	seedHostedState(t, tbl, item.ID, ItemState{
		State: StateFailed, Step: "build", AttemptID: "att_old",
		Steps: []StepState{
			{Name: "design", State: StepDone},
			{Name: "build", State: StepFailed},
		},
	})
	// Recover the definition from an intent, as a hosted cold start can do.
	// Retry then has a real dirty snapshot to include in its lifecycle
	// transaction rather than a no-op persistence pass.
	snapshot := snapshotWorkflowDefinition(item.Workflow, snapshotLifecycleDefinitions()[item.Workflow])
	intent := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: item.ID, AttemptID: "att_old",
		Operation: OutboxOperationDispatch, Dispatch: true,
		Item: dispatchItemFromItem(item), CreatedAt: "2026-01-01T00:00:00Z",
	}
	intent.Item.DefinitionSnapshot = &snapshot
	attrs, err := durableIntentRow(intent, OutboxStatusPending)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(ctx, "ns", dynamoRowOutbox+intent.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
}

func TestDynamoRetrySnapshotAndRemovalAreAtomic(t *testing.T) {
	ctx := context.Background()
	base := newHostedMemTable()
	seedSnapshotLifecycleRetry(t, base)
	tbl := &snapshotLifecycleRaceTable{hostedMemTable: base}
	state := newSnapshotLifecycleState(tbl)
	remover := newSnapshotLifecycleState(base)
	var removeErr error
	tbl.after = func([]durableWrite) {
		removeErr = remover.Remove(ctx, "wf")
	}
	if err := state.Retry(ctx, "wf"); err != nil {
		t.Fatal(err)
	}
	if removeErr != nil {
		t.Fatalf("competing removal: %v", removeErr)
	}
	if _, found, err := base.get(ctx, "ns", dynamoRowWorkflow+"wf"); err != nil || found {
		t.Fatalf("retry recreated a snapshot after removal: found=%v err=%v", found, err)
	}
	if _, found, err := base.get(ctx, "ns", dynamoRowRemoval+"wf"); err != nil || !found {
		t.Fatalf("removal fence is missing: found=%v err=%v", found, err)
	}
}

func TestDynamoEnsureBacklogSnapshotCannotRecreateAfterRemoval(t *testing.T) {
	ctx := context.Background()
	base := newHostedMemTable()
	seedHostedItem(base, snapshotLifecycleItem(), 0)
	tbl := &snapshotLifecycleRaceTable{hostedMemTable: base}
	state := newSnapshotLifecycleState(tbl)
	remover := newSnapshotLifecycleState(base)
	var removeErr error
	tbl.before = func([]durableWrite) {
		removeErr = remover.Remove(ctx, "wf")
	}
	if err := state.EnsureBacklog(ctx, []Item{snapshotLifecycleItem()}); err == nil {
		t.Fatal("EnsureBacklog acknowledged a seed after a competing removal")
	}
	if removeErr != nil {
		t.Fatalf("competing removal: %v", removeErr)
	}
	if _, found, err := base.get(ctx, "ns", dynamoRowWorkflow+"wf"); err != nil || found {
		t.Fatalf("EnsureBacklog recreated a snapshot after removal: found=%v err=%v", found, err)
	}
	if _, found, err := base.get(ctx, "ns", dynamoRowItem+"wf"); err != nil || found {
		t.Fatalf("EnsureBacklog resurrected the removed item: found=%v err=%v", found, err)
	}
}

func TestDynamoEnsureBacklogSnapshotAndRemovalAreAtomic(t *testing.T) {
	ctx := context.Background()
	base := newHostedMemTable()
	tbl := &snapshotLifecycleRaceTable{hostedMemTable: base}
	state := newSnapshotLifecycleState(tbl)
	remover := newSnapshotLifecycleState(base)
	var removeErr error
	tbl.after = func([]durableWrite) {
		removeErr = remover.Remove(ctx, "wf")
	}
	if err := state.EnsureBacklog(ctx, []Item{snapshotLifecycleItem()}); err != nil {
		t.Fatal(err)
	}
	if removeErr != nil {
		t.Fatalf("competing removal: %v", removeErr)
	}
	if _, found, err := base.get(ctx, "ns", dynamoRowWorkflow+"wf"); err != nil || found {
		t.Fatalf("EnsureBacklog left a snapshot after removal: found=%v err=%v", found, err)
	}
	if _, found, err := base.get(ctx, "ns", dynamoRowRemoval+"wf"); err != nil || !found {
		t.Fatalf("removal fence is missing: found=%v err=%v", found, err)
	}
}

func TestDynamoStoreDeleteUsesObservedGeneration(t *testing.T) {
	ctx := context.Background()
	for _, test := range []struct {
		name   string
		absent bool
	}{
		{name: "existing generation"},
		{name: "observed absence", absent: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := newHostedMemTable()
			store := &dynamoStore{w: &dynamoState{tbl: base, ns: "ns"}}
			oldSnapshot := snapshotWorkflowDefinition("release", []WorkflowStep{{Name: "prepare", Prompt: "old"}})
			newSnapshot := snapshotWorkflowDefinition("release", []WorkflowStep{{Name: "prepare", Prompt: "new"}})
			if !test.absent {
				if err := saveDynamoWorkflowInputs(ctx, base, "ns", map[string]workflowDefinitionSnapshot{"wf": oldSnapshot}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := store.loadWorkflowInputs("wf"); err != nil {
				t.Fatal(err)
			}
			if !test.absent {
				if err := base.del(ctx, "ns", dynamoRowWorkflow+"wf"); err != nil {
					t.Fatal(err)
				}
			}
			// The replacement is installed after the store observed the old
			// generation (or absence), but before its deletion.
			if err := saveDynamoWorkflowInputs(ctx, base, "ns", map[string]workflowDefinitionSnapshot{"wf": newSnapshot}); err != nil {
				t.Fatal(err)
			}
			if err := store.deleteWorkflowInput("wf"); err == nil {
				t.Fatal("foreground deletion removed a newer generation")
			}
			row, found, err := base.get(ctx, "ns", dynamoRowWorkflow+"wf")
			if err != nil || !found {
				t.Fatalf("new generation was deleted: found=%v err=%v", found, err)
			}
			doc, _ := json.Marshal(newSnapshot)
			if attrStr(row, "doc") != string(doc) {
				t.Fatalf("foreground deletion changed the snapshot: %s", attrStr(row, "doc"))
			}
		})
	}
}

type snapshotPlainTable struct{ dynamoTable }

func TestDynamoSnapshotLifecycleFailsClosedWithoutTransaction(t *testing.T) {
	ctx := context.Background()
	base := newHostedMemTable()
	item := snapshotLifecycleItem()
	seedHostedItem(base, item, 0)
	seedHostedState(t, base, item.ID, ItemState{State: StateDone})
	snapshot := snapshotWorkflowDefinition(item.Workflow, snapshotLifecycleDefinitions()[item.Workflow])
	if err := saveDynamoWorkflowInputs(ctx, base, "ns", map[string]workflowDefinitionSnapshot{item.ID: snapshot}); err != nil {
		t.Fatal(err)
	}
	plain := &snapshotPlainTable{dynamoTable: base}
	state := newSnapshotLifecycleState(plain)
	if err := state.Remove(ctx, item.ID); err == nil {
		t.Fatal("hosted removal succeeded without conditional transactions")
	}
	if _, found, err := base.get(ctx, "ns", dynamoRowItem+item.ID); err != nil || !found {
		t.Fatalf("fail-closed removal deleted the item: found=%v err=%v", found, err)
	}
	if _, found, err := base.get(ctx, "ns", dynamoRowWorkflow+item.ID); err != nil || !found {
		t.Fatalf("fail-closed removal deleted the snapshot: found=%v err=%v", found, err)
	}
}

func TestWorkListDynamoRemoveDeletesSnapshotAtomically(t *testing.T) {
	ctx := context.Background()
	base := newHostedMemTable()
	shared := &dynamoState{tbl: base, ns: "ns"}
	backlog := &dynamoBacklog{w: shared}
	store := &dynamoStore{w: shared, scratch: t.TempDir(), synced: map[string]string{}}
	store.attempts = NewDynamoAttemptStore(base, "ns", newMemObjects(), snapshotLifecycleDefinitions())
	item := snapshotLifecycleItem()
	item.Dir = t.TempDir()
	seedHostedItem(base, item, 0)
	seedWorkflowDefinitionSnapshot(t, base, "ns", item.ID, item.Workflow, snapshotLifecycleDefinitions()[item.Workflow])
	wl, err := NewWorkList(backlog, store, nil, "", snapshotLifecycleDefinitions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := wl.Remove(item.ID); err != nil {
		t.Fatal(err)
	}

	var atomic []durableWrite
	for _, transaction := range base.transactions {
		itemDelete, snapshotDelete := false, false
		for _, write := range transaction {
			if write.kind == dynamoRowItem+item.ID && write.delete {
				itemDelete = true
			}
			if write.kind == dynamoRowWorkflow+item.ID && write.delete {
				snapshotDelete = true
			}
		}
		if itemDelete && snapshotDelete {
			atomic = transaction
		}
	}
	if atomic == nil {
		t.Fatal("item removal and snapshot deletion did not share a transaction")
	}
	if _, found, err := base.get(ctx, "ns", dynamoRowItem+item.ID); err != nil || found {
		t.Fatalf("item row remains after removal: found=%v err=%v", found, err)
	}
	if _, found, err := base.get(ctx, "ns", dynamoRowWorkflow+item.ID); err != nil || found {
		t.Fatalf("snapshot row remains after removal: found=%v err=%v", found, err)
	}
}

func TestDynamoEnsureBacklogCommitsOnlyCurrentSnapshot(t *testing.T) {
	ctx := context.Background()
	base := newHostedMemTable()
	state := newSnapshotLifecycleState(base)
	item := snapshotLifecycleItem()
	state.workflowInputs = map[string]workflowDefinitionSnapshot{}
	state.workflowInputsDirtyIDs = map[string]bool{}
	for i := 0; i < 60; i++ {
		id := fmt.Sprintf("wf%02d", i)
		state.workflowInputs[id] = snapshotWorkflowDefinition("release", []WorkflowStep{{Name: "prepare", Prompt: id}})
		state.workflowInputsDirtyIDs[id] = true
	}
	state.workflowInputs[item.ID] = snapshotWorkflowDefinition(item.Workflow, snapshotLifecycleDefinitions()[item.Workflow])
	state.workflowInputsDirtyIDs[item.ID] = true
	state.workflowInputsDirty = true
	state.workflowInputsLoaded = true
	if err := state.EnsureBacklog(ctx, []Item{item}); err != nil {
		t.Fatal(err)
	}

	snapshotWrites := 0
	for _, transaction := range base.transactions {
		if len(transaction) > 10 {
			t.Fatalf("a single-backlog transaction grew to %d writes: %+v", len(transaction), transaction)
		}
		for _, write := range transaction {
			if strings.HasPrefix(write.kind, dynamoRowWorkflow) {
				snapshotWrites++
				if write.kind != dynamoRowWorkflow+item.ID {
					t.Fatalf("unrelated snapshot was written: %s", write.kind)
				}
			}
		}
	}
	if snapshotWrites != 1 {
		t.Fatalf("snapshot writes = %d, want only the current item's write", snapshotWrites)
	}
}

func TestDynamoStoreSaveUsesOriginalObservedGeneration(t *testing.T) {
	ctx := context.Background()
	base := newHostedMemTable()
	oldSnapshot := snapshotWorkflowDefinition("release", []WorkflowStep{{Name: "prepare", Prompt: "old"}})
	firstSnapshot := snapshotWorkflowDefinition("release", []WorkflowStep{{Name: "prepare", Prompt: "first"}})
	staleSnapshot := snapshotWorkflowDefinition("release", []WorkflowStep{{Name: "prepare", Prompt: "stale"}})
	if err := saveDynamoWorkflowInputs(ctx, base, "ns", map[string]workflowDefinitionSnapshot{"wf": oldSnapshot}); err != nil {
		t.Fatal(err)
	}
	first := &dynamoStore{w: &dynamoState{tbl: base, ns: "ns"}}
	stale := &dynamoStore{w: &dynamoState{tbl: base, ns: "ns"}}
	if _, err := first.loadWorkflowInputs("wf"); err != nil {
		t.Fatal(err)
	}
	if _, err := stale.loadWorkflowInputs("wf"); err != nil {
		t.Fatal(err)
	}
	if err := first.saveWorkflowInputs(map[string]workflowDefinitionSnapshot{"wf": firstSnapshot}); err != nil {
		t.Fatal(err)
	}
	if err := stale.saveWorkflowInputs(map[string]workflowDefinitionSnapshot{"wf": staleSnapshot}); err == nil {
		t.Fatal("a stale foreground save overwrote a newer generation")
	}
	row, found, err := base.get(ctx, "ns", dynamoRowWorkflow+"wf")
	if err != nil || !found {
		t.Fatalf("reading the replacement: found=%v err=%v", found, err)
	}
	doc, _ := json.Marshal(firstSnapshot)
	if attrStr(row, "doc") != string(doc) {
		t.Fatalf("stale save changed the replacement: %s", attrStr(row, "doc"))
	}
}

func TestDynamoStoreSaveDoesNotRecreateAfterObservedAbsence(t *testing.T) {
	ctx := context.Background()
	base := newHostedMemTable()
	stale := &dynamoStore{w: &dynamoState{tbl: base, ns: "ns"}}
	if _, err := stale.loadWorkflowInputs("wf"); err != nil {
		t.Fatal(err)
	}
	replacement := snapshotWorkflowDefinition("release", []WorkflowStep{{Name: "prepare", Prompt: "replacement"}})
	if err := saveDynamoWorkflowInputs(ctx, base, "ns", map[string]workflowDefinitionSnapshot{"wf": replacement}); err != nil {
		t.Fatal(err)
	}
	staleSnapshot := snapshotWorkflowDefinition("release", []WorkflowStep{{Name: "prepare", Prompt: "stale"}})
	if err := stale.saveWorkflowInputs(map[string]workflowDefinitionSnapshot{"wf": staleSnapshot}); err == nil {
		t.Fatal("a stale writer recreated a snapshot after an observed absence")
	}
	row, found, err := base.get(ctx, "ns", dynamoRowWorkflow+"wf")
	if err != nil || !found {
		t.Fatalf("reading the replacement: found=%v err=%v", found, err)
	}
	doc, _ := json.Marshal(replacement)
	if attrStr(row, "doc") != string(doc) {
		t.Fatalf("stale writer changed the replacement: %s", attrStr(row, "doc"))
	}
}

func TestDynamoFreshWorkflowReplacesStaleSidecar(t *testing.T) {
	ctx := context.Background()
	tbl := newHostedMemTable()
	currentDefs := []WorkflowStep{{Name: "prepare", Prompt: "current"}}
	oldDefs := []WorkflowStep{{Name: "prepare", Prompt: "old"}}
	item := snapshotLifecycleItem()
	item.Workflow = "release"
	seedHostedItem(tbl, item, 0)
	seedWorkflowDefinitionSnapshot(t, tbl, "ns", item.ID, item.Workflow, oldDefs)
	state := NewDynamoDurableState(tbl, "ns", nil, DurableStateOptions{Workflows: map[string][]WorkflowStep{"release": currentDefs}})
	launch, _, _, _, err := state.durableWorkflowLaunch(item, nil)
	if err != nil {
		t.Fatalf("fresh item inherited an old snapshot: %v", err)
	}
	if launch.DefinitionSnapshot == nil || !launch.DefinitionSnapshot.matches(item.Workflow, currentDefs) {
		t.Fatalf("fresh launch did not use current definitions: %+v", launch.DefinitionSnapshot)
	}
	if err := state.persistWorkflowInputs(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestDynamoRemovalDoesNotRefreshSnapshotGeneration(t *testing.T) {
	ctx := context.Background()
	base := newHostedMemTable()
	shared := &dynamoState{tbl: base, ns: "ns"}
	backlog := &dynamoBacklog{w: shared}
	store := &dynamoStore{w: shared, scratch: t.TempDir(), synced: map[string]string{}}
	store.attempts = NewDynamoAttemptStore(base, "ns", newMemObjects(), snapshotLifecycleDefinitions())
	item := snapshotLifecycleItem()
	item.Dir = t.TempDir()
	seedHostedItem(base, item, 0)
	seedWorkflowDefinitionSnapshot(t, base, "ns", item.ID, item.Workflow, snapshotLifecycleDefinitions()[item.Workflow])
	wl, err := NewWorkList(backlog, store, nil, "", snapshotLifecycleDefinitions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	replacement := snapshotWorkflowDefinition(item.Workflow, []WorkflowStep{{Name: "prepare", Prompt: "replacement"}})
	if err := saveDynamoWorkflowInputs(ctx, base, "ns", map[string]workflowDefinitionSnapshot{item.ID: replacement}); err != nil {
		t.Fatal(err)
	}
	if err := wl.Remove(item.ID); err == nil {
		t.Fatal("removal refreshed and deleted a newer snapshot generation")
	}
	if _, found, err := base.get(ctx, "ns", dynamoRowItem+item.ID); err != nil || !found {
		t.Fatalf("failed removal deleted the item: found=%v err=%v", found, err)
	}
	row, found, err := base.get(ctx, "ns", dynamoRowWorkflow+item.ID)
	if err != nil || !found {
		t.Fatalf("failed removal deleted the replacement: found=%v err=%v", found, err)
	}
	doc, _ := json.Marshal(replacement)
	if attrStr(row, "doc") != string(doc) {
		t.Fatalf("failed removal changed the replacement: %s", attrStr(row, "doc"))
	}
}

func TestDynamoStandaloneSnapshotSaveIsBounded(t *testing.T) {
	ctx := context.Background()
	base := newHostedMemTable()
	inputs := map[string]workflowDefinitionSnapshot{}
	for i := 0; i < 60; i++ {
		id := fmt.Sprintf("wf%02d", i)
		inputs[id] = snapshotWorkflowDefinition("release", []WorkflowStep{{Name: "prepare", Prompt: id}})
	}
	if err := saveDynamoWorkflowInputs(ctx, base, "ns", inputs); err != nil {
		t.Fatal(err)
	}
	for _, transaction := range base.transactions {
		if len(transaction) > maxDynamoTransactionWrites {
			t.Fatalf("snapshot transaction has %d actions", len(transaction))
		}
	}
}

func TestDynamoPersistWorkflowInputsIsBounded(t *testing.T) {
	ctx := context.Background()
	base := newHostedMemTable()
	state := newSnapshotLifecycleState(base)
	state.workflowInputs = map[string]workflowDefinitionSnapshot{}
	for i := 0; i < 60; i++ {
		id := fmt.Sprintf("wf%02d", i)
		state.workflowInputs[id] = snapshotWorkflowDefinition("release", []WorkflowStep{{Name: "prepare", Prompt: id}})
	}
	state.workflowInputsDirty = true
	state.workflowInputsLoaded = true
	if err := state.persistWorkflowInputs(ctx); err != nil {
		t.Fatal(err)
	}
	for _, transaction := range base.transactions {
		if len(transaction) > maxDynamoTransactionWrites {
			t.Fatalf("snapshot transaction has %d actions", len(transaction))
		}
	}
}

func TestDynamoPruneRecordAndSnapshotAreAtomic(t *testing.T) {
	ctx := context.Background()
	base := newHostedMemTable()
	shared := &dynamoState{tbl: base, ns: "ns"}
	backlog := &dynamoBacklog{w: shared}
	store := &dynamoStore{w: shared, scratch: t.TempDir(), synced: map[string]string{}}
	store.attempts = NewDynamoAttemptStore(base, "ns", newMemObjects(), snapshotLifecycleDefinitions())
	item := snapshotLifecycleItem()
	seedHostedState(t, base, item.ID, ItemState{State: StateDone})
	seedWorkflowDefinitionSnapshot(t, base, "ns", item.ID, item.Workflow, snapshotLifecycleDefinitions()[item.Workflow])
	wl, err := NewWorkList(backlog, store, nil, "", snapshotLifecycleDefinitions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := wl.pruneLocked(); err != nil {
		t.Fatal(err)
	}
	var atomic bool
	for _, transaction := range base.transactions {
		stateDelete, snapshotDelete, itemCheck := false, false, false
		for _, write := range transaction {
			stateDelete = stateDelete || write.kind == dynamoRowState+item.ID && write.delete
			snapshotDelete = snapshotDelete || write.kind == dynamoRowWorkflow+item.ID && write.delete
			itemCheck = itemCheck || write.check && write.kind == dynamoRowItem+item.ID
		}
		atomic = atomic || stateDelete && snapshotDelete && itemCheck
	}
	if !atomic {
		t.Fatal("record pruning, snapshot deletion and item-absence fencing were not atomic")
	}
	if _, found, err := base.get(ctx, "ns", dynamoRowState+item.ID); err != nil || found {
		t.Fatalf("pruned record remains: found=%v err=%v", found, err)
	}
	if _, found, err := base.get(ctx, "ns", dynamoRowWorkflow+item.ID); err != nil || found {
		t.Fatalf("pruned snapshot remains: found=%v err=%v", found, err)
	}
}

func TestDynamoPruneFailureKeepsRecordAndNewSnapshot(t *testing.T) {
	ctx := context.Background()
	base := newHostedMemTable()
	shared := &dynamoState{tbl: base, ns: "ns"}
	backlog := &dynamoBacklog{w: shared}
	store := &dynamoStore{w: shared, scratch: t.TempDir(), synced: map[string]string{}}
	store.attempts = NewDynamoAttemptStore(base, "ns", newMemObjects(), snapshotLifecycleDefinitions())
	item := snapshotLifecycleItem()
	seedHostedState(t, base, item.ID, ItemState{State: StateDone})
	seedWorkflowDefinitionSnapshot(t, base, "ns", item.ID, item.Workflow, snapshotLifecycleDefinitions()[item.Workflow])
	wl, err := NewWorkList(backlog, store, nil, "", snapshotLifecycleDefinitions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	replacement := snapshotWorkflowDefinition(item.Workflow, []WorkflowStep{{Name: "prepare", Prompt: "replacement"}})
	if err := saveDynamoWorkflowInputs(ctx, base, "ns", map[string]workflowDefinitionSnapshot{item.ID: replacement}); err != nil {
		t.Fatal(err)
	}
	if err := wl.pruneLocked(); err == nil {
		t.Fatal("pruning deleted a newer snapshot generation")
	}
	if _, found, err := base.get(ctx, "ns", dynamoRowState+item.ID); err != nil || !found {
		t.Fatalf("failed pruning deleted the record: found=%v err=%v", found, err)
	}
	if _, found, err := base.get(ctx, "ns", dynamoRowWorkflow+item.ID); err != nil || !found {
		t.Fatalf("failed pruning deleted the replacement: found=%v err=%v", found, err)
	}
	if _, found := wl.records[item.ID]; !found {
		t.Fatal("failed pruning acknowledged the in-memory record removal")
	}
}
