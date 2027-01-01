package factory

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func seedWorkflowDefinitionSnapshot(t *testing.T, tbl dynamoTable, ns, id, workflow string, defs []WorkflowStep) {
	t.Helper()
	snapshot := snapshotWorkflowDefinition(workflow, defs)
	doc, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	// Seed the fixture directly so tests of lifecycle transaction shape do
	// not count the setup write as part of the operation under test.
	if err := tbl.put(context.Background(), ns, dynamoRowWorkflow+id, map[string]types.AttributeValue{
		"id": sAttr(id), "workflow": sAttr(workflow), "doc": sAttr(string(doc)), "updatedAt": sAttr(stampClock()),
	}); err != nil {
		t.Fatal(err)
	}
}

func snapshotTestDefinitions() map[string][]WorkflowStep {
	return map[string][]WorkflowStep{
		"mixed": {
			{Name: "prepare", Run: "printf 'prepared\\n'"},
			{Name: "agent", Prompt: "do agent"},
		},
	}
}

func TestDynamoWorkflowSnapshotWritesDoNotOverwriteAnotherInstance(t *testing.T) {
	ctx := context.Background()
	tbl := newHostedMemTable()
	firstDefs := []WorkflowStep{{Name: "prepare", Prompt: "first"}}
	secondDefs := []WorkflowStep{{Name: "prepare", Prompt: "second"}}
	first := NewDynamoDurableState(tbl, "ns", nil, DurableStateOptions{})
	first.workflowInputs = map[string]workflowDefinitionSnapshot{"wf": snapshotWorkflowDefinition("release", firstDefs)}
	first.workflowInputsDirty = true
	if err := first.persistWorkflowInputs(ctx); err != nil {
		t.Fatalf("the first snapshot write failed: %v", err)
	}
	second := NewDynamoDurableState(tbl, "ns", nil, DurableStateOptions{})
	second.workflowInputs = map[string]workflowDefinitionSnapshot{"wf": snapshotWorkflowDefinition("release", secondDefs)}
	second.workflowInputsDirty = true
	if err := second.persistWorkflowInputs(ctx); err == nil {
		t.Fatal("a stale instance overwrote another instance's snapshot")
	}
	row, found, err := tbl.get(ctx, "ns", dynamoRowWorkflow+"wf")
	if err != nil || !found {
		t.Fatalf("reading the committed snapshot: found=%v err=%v", found, err)
	}
	var committed workflowDefinitionSnapshot
	if err := json.Unmarshal([]byte(attrStr(row, "doc")), &committed); err != nil {
		t.Fatal(err)
	}
	if !sameWorkflowDefinitionSnapshot(committed, snapshotWorkflowDefinition("release", firstDefs)) {
		t.Fatalf("the committed snapshot changed: %+v", committed)
	}
}

func TestWorkflowDefinitionSnapshotFileRestartDetectsInputEdit(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "work.yaml")
	if err := writeItemsFile(itemsPath, []fileItem{{ID: "wf", Workflow: "mixed", Dir: dir}}); err != nil {
		t.Fatal(err)
	}
	defs := snapshotTestDefinitions()
	store, err := OpenStore(itemsPath)
	if err != nil {
		t.Fatal(err)
	}
	wl, err := NewWorkList(&fileBacklog{path: itemsPath}, store, nil, "", defs, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, steps, _, ok := wl.workflowStepForAdmission(wl.items[0])
	if !ok {
		t.Fatal("the initial workflow step was not admissible")
	}
	wl.records["wf"] = ItemState{State: StateBacklog, Steps: steps}
	wl.saveLocked()
	sidecar, ok := workflowInputsPath(store)
	if !ok {
		t.Fatal("the real file store has no durable snapshot path")
	}
	data, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatal(err)
	}
	var persisted map[string]workflowDefinitionSnapshot
	if err := json.Unmarshal(data, &persisted); err != nil {
		t.Fatal(err)
	}
	if got := persisted["wf"].Steps[0]; got.Kind != "run" || got.Fingerprint == "" {
		t.Fatalf("the sidecar did not persist step kind/fingerprint: %+v", got)
	}
	store.Close()

	store, err = OpenStore(itemsPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	edited := snapshotTestDefinitions()
	edited["mixed"][1].Prompt = "do something else"
	recovered, err := NewWorkList(&fileBacklog{path: itemsPath}, store, nil, "", edited, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, _, ok := recovered.workflowStepForAdmission(recovered.items[0]); ok {
		t.Fatal("an edited prompt was admitted after recreating WorkList")
	}
	if why := recovered.records["wf"].Why; !strings.Contains(why, "definition changed") || !strings.Contains(why, "input") {
		t.Fatalf("the restart did not report the definition change: %q", why)
	}
	if err := recovered.Retry("wf"); err != nil {
		t.Fatalf("retrying the definition-change failure: %v", err)
	}
	if _, _, _, _, _, ok := recovered.workflowStepForAdmission(recovered.items[0]); ok {
		t.Fatal("a retry erased the recorded progress and admitted the edited definition")
	}
	if got := len(recovered.records["wf"].Steps); got != 2 {
		t.Fatalf("the definition-change failure erased workflow progress: %d steps", got)
	}
}

func TestWorkflowDefinitionSnapshotLegacyFileProgressRequiresMigration(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "work.yaml")
	if err := writeItemsFile(itemsPath, []fileItem{{ID: "wf", Workflow: "mixed", Dir: dir}}); err != nil {
		t.Fatal(err)
	}
	defs := snapshotTestDefinitions()
	store, err := OpenStore(itemsPath)
	if err != nil {
		t.Fatal(err)
	}
	wl, err := NewWorkList(&fileBacklog{path: itemsPath}, store, nil, "", defs, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, steps, _, ok := wl.workflowStepForAdmission(wl.items[0])
	if !ok {
		t.Fatal("the initial workflow step was not admissible")
	}
	wl.records["wf"] = ItemState{State: StateBacklog, Steps: steps}
	wl.saveLocked()
	sidecar, _ := workflowInputsPath(store)
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}
	store.Close()

	store, err = OpenStore(itemsPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	recovered, err := NewWorkList(&fileBacklog{path: itemsPath}, store, nil, "", defs, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, _, ok := recovered.workflowStepForAdmission(recovered.items[0]); ok {
		t.Fatal("legacy progress without a snapshot was silently admitted")
	}
	if why := recovered.records["wf"].Why; !strings.Contains(why, "back up") || !strings.Contains(why, "rewrite") {
		t.Fatalf("legacy progress did not carry migration guidance: %q", why)
	}
}

func TestDynamoWorkflowDefinitionSnapshotRestartAndIntentFallback(t *testing.T) {
	ctx := context.Background()
	tbl := newHostedMemTable()
	defs := snapshotTestDefinitions()
	item := Item{ID: "wf", Workflow: "mixed", Prompt: "brief", Dir: "./wf", Model: "org/m"}
	state := NewDynamoDurableState(tbl, "ns", nil, DurableStateOptions{Workflows: defs})
	launch, _, _, _, err := state.durableWorkflowLaunch(item, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.persistWorkflowInputs(ctx); err != nil {
		t.Fatal(err)
	}
	seedHostedItem(tbl, item, 0)
	recorded := ItemState{State: StateBacklog, Steps: []StepState{
		{Name: "prepare", State: StepDone},
		{Name: "agent", State: StepPending},
	}}
	seedHostedState(t, tbl, item.ID, recorded)

	recovered := NewDynamoDurableState(tbl, "ns", nil, DurableStateOptions{Workflows: defs})
	got, _, _, _, err := recovered.durableWorkflowLaunch(item, &recorded)
	if err != nil {
		t.Fatal(err)
	}
	if got.Prompt != "do agent\n\nbrief" || got.Run != "" || got.Step != "agent" {
		t.Fatalf("recovered launch = %+v", got)
	}

	edited := snapshotTestDefinitions()
	edited["mixed"][0].Run = "printf 'changed\\n'"
	changed := NewDynamoDurableState(tbl, "ns", nil, DurableStateOptions{Workflows: edited})
	if _, _, _, _, err := changed.durableWorkflowLaunch(item, &recorded); err == nil || !strings.Contains(err.Error(), "definition changed") {
		t.Fatalf("an edited shell script was admitted after DynamoDB recreation: %v", err)
	}

	// The intent itself is a durable fallback when the sidecar is absent.
	intent, err := state.newIntent(item, OutboxOperationDispatch, "", nil, &launch)
	if err != nil {
		t.Fatal(err)
	}
	// Recovery is bound to the current attempt, not to an arbitrary historical
	// intent with the same item id.
	recorded.AttemptID = intent.AttemptID
	seedHostedState(t, tbl, item.ID, recorded)
	row, err := durableIntentRow(intent, OutboxStatusPending)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(ctx, "ns", dynamoRowOutbox+intent.AttemptID, row); err != nil {
		t.Fatal(err)
	}
	if err := tbl.del(ctx, "ns", dynamoRowWorkflow+item.ID); err != nil {
		t.Fatal(err)
	}
	fallback := NewDynamoDurableState(tbl, "ns", nil, DurableStateOptions{Workflows: defs})
	if _, _, _, _, err := fallback.durableWorkflowLaunch(item, &recorded); err != nil {
		t.Fatalf("the durable intent snapshot was not used for recovery: %v", err)
	}
	var decoded DispatchIntent
	if err := json.Unmarshal([]byte(attrStr(row, "doc")), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Item.DefinitionSnapshot == nil || decoded.Launch == nil || decoded.Launch.DefinitionSnapshot == nil {
		t.Fatal("the durable intent did not retain definition snapshots")
	}
}

func TestDurableLaunchSnapshotMetadataMismatchIsRefused(t *testing.T) {
	defs := snapshotTestDefinitions()
	snapshot := snapshotWorkflowDefinition("mixed", defs["mixed"])
	authored := Item{ID: "wf", Workflow: "mixed", DefinitionSnapshot: &snapshot}
	item := Item{ID: "wf", Workflow: "mixed", Run: "printf 'prepared\\n'", Step: "prepare", StepIndex: 1, StepCount: 2, DefinitionSnapshot: &snapshot}
	launch := dispatchItemFromItem(item)
	intent := DispatchIntent{ItemID: "wf", Item: dispatchItemFromItem(authored), Launch: &launch}
	if err := validateDispatchIntentInputMetadata(intent); err != nil {
		t.Fatalf("a consistent durable launch was refused: %v", err)
	}
	launch.DefinitionSnapshot.Steps[0].Fingerprint = strings.Repeat("0", 64)
	if err := validateDispatchIntentInputMetadata(intent); err == nil || !strings.Contains(err.Error(), "conflicting definition snapshots") || !strings.Contains(err.Error(), "back up") {
		t.Fatalf("a fingerprint-only durable snapshot edit was not refused with migration guidance: %v", err)
	}
}

func TestDynamoWorkflowDefinitionSnapshotLegacyProgressRequiresMigration(t *testing.T) {
	tbl := newHostedMemTable()
	defs := snapshotTestDefinitions()
	item := Item{ID: "wf", Workflow: "mixed", Dir: "./wf", Model: "org/m"}
	seedHostedItem(tbl, item, 0)
	recorded := ItemState{State: StateBacklog, Steps: []StepState{{Name: "prepare", State: StepDone}, {Name: "agent", State: StepPending}}}
	seedHostedState(t, tbl, item.ID, recorded)
	state := NewDynamoDurableState(tbl, "ns", nil, DurableStateOptions{Workflows: defs})
	if _, _, _, _, err := state.durableWorkflowLaunch(item, &recorded); err == nil || !strings.Contains(err.Error(), "back up") || !strings.Contains(err.Error(), "rewrite") {
		t.Fatalf("legacy DynamoDB progress did not produce migration guidance: %v", err)
	}
}

func TestWorkflowDefinitionSnapshotReloadsAndRejectsChanges(t *testing.T) {
	tbl := newHostedMemTable()
	defs := []WorkflowStep{{Name: "design", Prompt: "design"}, {Name: "build", Prompt: "build"}}
	item := Item{ID: "wf", Workflow: "design-build", Dir: "./wf", Model: "org/m"}
	seedHostedItem(tbl, item, 0)
	state := ItemState{State: StateRunning, Steps: []StepState{
		{Name: "design", State: StepDone}, {Name: "build", State: StepPending},
	}}
	seedHostedState(t, tbl, item.ID, state)
	seedWorkflowDefinitionSnapshot(t, tbl, "ns", item.ID, item.Workflow, defs)

	newState := func(definitions []WorkflowStep) *DynamoDurableState {
		return NewDynamoDurableState(tbl, "ns", nil, DurableStateOptions{
			Workflows: map[string][]WorkflowStep{"design-build": definitions},
		})
	}
	launch, _, _, _, err := newState(defs).durableWorkflowLaunch(item, &state)
	if err != nil {
		t.Fatalf("reloading the durable snapshot: %v", err)
	}
	if launch.DefinitionSnapshot == nil || !launch.DefinitionSnapshot.matches(item.Workflow, defs) {
		t.Fatalf("the launch did not carry the recorded definition: %+v", launch)
	}

	changed := []WorkflowStep{{Name: "design", Prompt: "edited"}, {Name: "build", Prompt: "build"}}
	if _, _, _, _, err := newState(changed).durableWorkflowLaunch(item, &state); err == nil || !strings.Contains(err.Error(), "definition changed") {
		t.Fatalf("an edited step input was accepted under recorded progress: %v", err)
	}
}

func TestWorkflowDefinitionSnapshotMissingIsRefusedWithMigrationGuidance(t *testing.T) {
	tbl := newHostedMemTable()
	defs := []WorkflowStep{{Name: "design", Prompt: "design"}, {Name: "build", Prompt: "build"}}
	item := Item{ID: "wf", Workflow: "design-build", Dir: "./wf", Model: "org/m"}
	seedHostedItem(tbl, item, 0)
	state := ItemState{State: StateRunning, Steps: []StepState{
		{Name: "design", State: StepDone}, {Name: "build", State: StepPending},
	}}
	seedHostedState(t, tbl, item.ID, state)
	stateWithDefinitions := NewDynamoDurableState(tbl, "ns", nil, DurableStateOptions{
		Workflows: map[string][]WorkflowStep{"design-build": defs},
	})
	if _, _, _, _, err := stateWithDefinitions.durableWorkflowLaunch(item, &state); err == nil || !strings.Contains(err.Error(), "without a durable step-input snapshot") || !strings.Contains(err.Error(), "back up") {
		t.Fatalf("a missing snapshot was not refused with migration guidance: %v", err)
	}
}

func TestWorkflowDefinitionSnapshotFileStoreRoundTrip(t *testing.T) {
	path := writeItems(t, itemsFile(itemSpec{id: "wf", dir: t.TempDir(), workflow: "design-build"}))
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defs := []WorkflowStep{{Name: "design", Prompt: "design"}, {Name: "build", Run: "printf build"}}
	inputs := map[string]workflowDefinitionSnapshot{
		"wf": snapshotWorkflowDefinition("design-build", defs),
	}
	if err := saveWorkflowInputsForStore(store, inputs); err != nil {
		store.Close()
		t.Fatal(err)
	}
	store.Close()

	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	loaded, err := loadWorkflowInputsForStore(reopened)
	if err != nil {
		t.Fatal(err)
	}
	if !sameWorkflowDefinitionSnapshot(loaded["wf"], inputs["wf"]) {
		t.Fatalf("file-store snapshot did not survive reopening: %+v", loaded)
	}
}

func TestDispatchItemRejectsMismatchedInputMetadata(t *testing.T) {
	dispatch := dispatchItemFromItem(Item{ID: "wf", Step: "build", Run: "printf ok", StepIndex: 1, StepCount: 2})
	dispatch.StepKind = "prompt"
	data, err := json.Marshal(dispatch)
	if err != nil {
		t.Fatal(err)
	}
	var decoded DispatchItem
	if err := json.Unmarshal(data, &decoded); err == nil || !strings.Contains(err.Error(), "step kind") {
		t.Fatalf("a mismatched step kind was accepted: %v", err)
	}

	dispatch = dispatchItemFromItem(Item{ID: "wf", Step: "build", Run: "printf ok", StepIndex: 1, StepCount: 2})
	dispatch.InputFingerprint = "not-the-input-hash"
	data, err = json.Marshal(dispatch)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &decoded); err == nil || !strings.Contains(err.Error(), "fingerprint") {
		t.Fatalf("a mismatched input fingerprint was accepted: %v", err)
	}
}

func TestDispatchItemFingerprintCoversResolvedPromptAndRejectsEdits(t *testing.T) {
	defs := []WorkflowStep{{Name: "design", Prompt: "design"}, {Name: "build", Prompt: "build"}}
	snapshot := snapshotWorkflowDefinition("design-build", defs)
	launch := Item{ID: "wf", Workflow: "design-build", Prompt: "design\n\nbrief", Step: "design", StepIndex: 1, StepCount: 2, DefinitionSnapshot: &snapshot}
	dispatch := dispatchItemFromItem(launch)
	if dispatch.InputFingerprint == snapshot.Steps[0].Fingerprint {
		t.Fatal("the resolved prompt fingerprint was copied from the authored definition")
	}
	if err := validateDispatchItemInputMetadata(dispatch); err != nil {
		t.Fatalf("a resolved prompt with an item brief was refused: %v", err)
	}
	dispatch.Prompt = "edited"
	data, err := json.Marshal(dispatch)
	if err != nil {
		t.Fatal(err)
	}
	var decoded DispatchItem
	if err := json.Unmarshal(data, &decoded); err == nil || !strings.Contains(err.Error(), "resolved prompt/run") {
		t.Fatalf("an edited resolved prompt retained its old fingerprint: %v", err)
	}
}

func TestDispatchItemRequiresCompleteConsistentLaunchMetadata(t *testing.T) {
	base := dispatchItemFromItem(Item{ID: "wf", Step: "build", Run: "printf ok", StepIndex: 1, StepCount: 2})
	tests := []struct {
		name   string
		mutate func(*DispatchItem)
	}{
		{name: "missing kind", mutate: func(item *DispatchItem) { item.StepKind = "" }},
		{name: "missing fingerprint", mutate: func(item *DispatchItem) { item.InputFingerprint = "" }},
		{name: "both inputs", mutate: func(item *DispatchItem) { item.Prompt = "also" }},
		{name: "no input", mutate: func(item *DispatchItem) { item.Run = "" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			item := base
			test.mutate(&item)
			if err := validateDispatchItemInputMetadata(item); err == nil {
				t.Fatal("invalid resolved launch metadata was accepted")
			}
		})
	}

	defs := []WorkflowStep{{Name: "design", Prompt: "design"}, {Name: "build", Prompt: "build"}}
	snapshot := snapshotWorkflowDefinition("design-build", defs)
	wrongIndex := dispatchItemFromItem(Item{ID: "wf", Workflow: "design-build", Prompt: "design", Step: "design", StepIndex: 2, StepCount: 2, DefinitionSnapshot: &snapshot})
	if err := validateDispatchItemInputMetadata(wrongIndex); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("a wrong step index fell back to a name match: %v", err)
	}
	wrongCount := dispatchItemFromItem(Item{ID: "wf", Workflow: "design-build", Prompt: "design", Step: "design", StepIndex: 1, StepCount: 3, DefinitionSnapshot: &snapshot})
	if err := validateDispatchItemInputMetadata(wrongCount); err == nil || !strings.Contains(err.Error(), "step count") {
		t.Fatalf("a wrong step count was accepted: %v", err)
	}
}

func TestHostedWorkflowLaunchUsesDurableInputOnlyForFreshIntents(t *testing.T) {
	defs := []WorkflowStep{{Name: "prepare", Run: "printf durable"}}
	snapshot := snapshotWorkflowDefinition("release", defs)
	launch := dispatchItemFromItem(Item{ID: "wf", Workflow: "release", Run: "printf durable", Step: "prepare", StepIndex: 1, StepCount: 1, DefinitionSnapshot: &snapshot})
	index := 0
	intent := DispatchIntent{ItemID: "wf", AttemptID: "att_fresh", Item: DispatchItem{ID: "wf", Workflow: "release"}, Launch: &launch, Step: "prepare", StepIndex: &index}
	ds := NewDynamoDurableState(nil, "ns", nil, DurableStateOptions{})
	got, step, stepIndex, steps, err := hostedWorkflowLaunch(ds, intent, nil, false)
	if err != nil {
		t.Fatalf("a fresh durable launch depended on current definitions: %v", err)
	}
	if got.Run != "printf durable" || step != "prepare" || stepIndex != 0 || len(steps) != 1 {
		t.Fatalf("the fresh durable launch changed during recovery: %+v", got)
	}

	intent.Item.DefinitionSnapshot = &snapshot
	recorded := &ItemState{State: StateRunning, Steps: []StepState{{Name: "prepare", State: StepRunning}}}
	changed := NewDynamoDurableState(nil, "ns", nil, DurableStateOptions{Workflows: map[string][]WorkflowStep{
		"release": {{Name: "prepare", Run: "printf edited"}},
	}})
	if _, _, _, _, err := hostedWorkflowLaunch(changed, intent, recorded, true); err == nil || !strings.Contains(err.Error(), "definition changed") {
		t.Fatalf("recorded progress accepted an edited definition: %v", err)
	}
}

func TestSameDispatchLaunchRejectsChangedStepIdentity(t *testing.T) {
	launch := dispatchItemFromItem(Item{ID: "wf", Step: "build", Run: "printf ok", StepIndex: 1, StepCount: 2})
	if !sameDispatchLaunch(launch, launch) {
		t.Fatal("an identical launch did not match")
	}
	changedKind := launch
	changedKind.StepKind = "prompt"
	if sameDispatchLaunch(changedKind, launch) {
		t.Fatal("a changed step kind matched the recorded launch")
	}
	changedFingerprint := launch
	changedFingerprint.InputFingerprint = "changed"
	if sameDispatchLaunch(changedFingerprint, launch) {
		t.Fatal("a changed input fingerprint matched the recorded launch")
	}

	snapshot := snapshotWorkflowDefinition("", []WorkflowStep{{Name: "build", Run: "printf ok"}, {Name: "other", Prompt: "other"}})
	originalWithSnapshot := launch
	originalWithSnapshot.DefinitionSnapshot = &snapshot
	changedSnapshot := cloneWorkflowDefinitionSnapshot(snapshot)
	changedSnapshot.Steps[0].Fingerprint = "changed"
	changedWithSnapshot := originalWithSnapshot
	changedWithSnapshot.DefinitionSnapshot = &changedSnapshot
	if sameDispatchLaunch(changedWithSnapshot, originalWithSnapshot) {
		t.Fatal("a changed definition snapshot matched the recorded launch")
	}
}
