package factory

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateHostedItemIntentFencesAuthoredModelRemoval(t *testing.T) {
	tbl := newHostedMemTable()
	item := Item{ID: "a", Prompt: "do", Dir: "./a", Model: "org/original"}
	seedHostedItem(tbl, item, 0)
	authored := "org/original"
	intent := DispatchIntent{
		ItemID: "a", AttemptID: "att_model",
		Item:          DispatchItem{ID: "a", Prompt: "do", Dir: "./a", Model: "org/default"},
		AuthoredModel: &authored,
	}
	item.Model = ""
	seedHostedItem(tbl, item, 0)
	if err := validateHostedItemIntent(context.Background(), tbl, "ns", intent); err == nil || !strings.Contains(err.Error(), "authored model") {
		t.Fatalf("an authored model removal was accepted: %v", err)
	}
}

func TestValidateHostedItemIntentAllowsInheritedDefault(t *testing.T) {
	tbl := newHostedMemTable()
	item := Item{ID: "a", Prompt: "do", Dir: "./a"}
	seedHostedItem(tbl, item, 0)
	authored := ""
	intent := DispatchIntent{
		ItemID: "a", AttemptID: "att_default",
		Item:          DispatchItem{ID: "a", Prompt: "do", Dir: "./a", Model: "org/default"},
		AuthoredModel: &authored,
	}
	if err := validateHostedItemIntent(context.Background(), tbl, "ns", intent); err != nil {
		t.Fatalf("legitimate default inheritance was refused: %v", err)
	}
}

func TestValidateHostedItemIntentRejectsAmbiguousLegacyModel(t *testing.T) {
	tbl := newHostedMemTable()
	item := Item{ID: "a", Prompt: "do", Dir: "./a"}
	seedHostedItem(tbl, item, 0)
	intent := DispatchIntent{
		ItemID: "a", AttemptID: "att_legacy",
		Item: DispatchItem{ID: "a", Prompt: "do", Dir: "./a", Model: "org/default"},
	}
	if err := validateHostedItemIntent(context.Background(), tbl, "ns", intent); err == nil || !strings.Contains(err.Error(), "back up") {
		t.Fatalf("an ambiguous legacy model change was accepted: %v", err)
	}
}

func TestFreshHostedLaunchRejectsClearedModel(t *testing.T) {
	defs := []WorkflowStep{{Name: "prepare", Run: "printf ok"}}
	snapshot := snapshotWorkflowDefinition("release", defs)
	launch := dispatchItemFromItem(Item{
		ID: "wf", Workflow: "release", Model: "org/effective", Run: "printf ok",
		Step: "prepare", StepIndex: 1, StepCount: 1, DefinitionSnapshot: &snapshot,
	})
	intent := DispatchIntent{
		ItemID: "wf", AttemptID: "att_cleared",
		Item:   DispatchItem{ID: "wf", Workflow: "release", Model: "org/effective"},
		Launch: &launch,
	}
	launch.Model = ""
	ds := NewDynamoDurableState(nil, "ns", nil, DurableStateOptions{})
	if _, _, _, _, err := hostedWorkflowLaunch(ds, intent, nil, false); err == nil || !strings.Contains(err.Error(), "stale launch model") {
		t.Fatalf("a cleared launch model was accepted: %v", err)
	}
}

func TestWorkflowLaunchCannotBypassResolvedMetadataValidation(t *testing.T) {
	launch := DispatchItem{ID: "wf", Workflow: "release", Prompt: "do", Dir: "./wf", Model: "org/m"}
	intent := DispatchIntent{
		ItemID: "wf", AttemptID: "att_authored_shape",
		Item:   DispatchItem{ID: "wf", Workflow: "release", Dir: "./wf", Model: "org/m"},
		Launch: &launch,
	}
	data, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	var decoded DispatchIntent
	if err := json.Unmarshal(data, &decoded); err == nil || !strings.Contains(err.Error(), "incomplete workflow step identity") {
		t.Fatalf("an authored-shaped workflow launch bypassed validation: %v", err)
	}
}

func TestSameDispatchLaunchRejectsClearedModel(t *testing.T) {
	launch := dispatchItemFromItem(Item{ID: "wf", Model: "org/m"})
	cleared := launch
	cleared.Model = ""
	if sameDispatchLaunch(cleared, launch) {
		t.Fatal("a cleared model matched the recorded launch")
	}
}

func TestDurableAddPreservesAuthoredEmptyModel(t *testing.T) {
	tbl := newHostedMemTable()
	state := hostedTestState(tbl, newMemObjects())
	if err := state.Add(context.Background(), Item{ID: "a", Prompt: "do", Dir: "./a"}); err != nil {
		t.Fatal(err)
	}
	row, found, err := tbl.get(context.Background(), "ns", dynamoRowOutbox+"att_test")
	if err != nil || !found {
		t.Fatalf("reading the added intent: found=%v, err=%v", found, err)
	}
	intent, err := durableIntentFromRow(row)
	if err != nil {
		t.Fatal(err)
	}
	if intent.Item.Model != "org/default" {
		t.Fatalf("effective model = %q, want org/default", intent.Item.Model)
	}
	if intent.AuthoredModel == nil || *intent.AuthoredModel != "" {
		t.Fatalf("authored model was not preserved as an explicit empty value: %+v", intent.AuthoredModel)
	}
}

func TestAttemptAdmissionFencesAuthoredModelChange(t *testing.T) {
	store := NewMemoryAttemptStore()
	authored := ""
	item := Item{ID: "a", Prompt: "do", Dir: "./a", Model: "org/default"}
	req := AttemptRequest{Item: item, Launch: item, AuthoredModel: &authored, SessionID: "ses_authored_model"}
	first, err := store.BeginAttempt(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if first.Dispatch.AuthoredModel == nil || *first.Dispatch.AuthoredModel != "" {
		t.Fatalf("attempt did not retain the authored empty model: %+v", first.Dispatch.AuthoredModel)
	}
	replayed, err := store.BeginAttempt(context.Background(), req)
	if err != nil || !replayed.Reused || replayed.AttemptID != first.AttemptID {
		t.Fatalf("identical authored admission was not replayed: %+v, %v", replayed, err)
	}
	changedAuthored := "org/other"
	changed := req
	changed.AuthoredModel = &changedAuthored
	if _, err := store.BeginAttempt(context.Background(), changed); err == nil {
		t.Fatal("a reused session accepted a different authored model")
	}
}
