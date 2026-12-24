package factory

import (
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func TestDynamoAttemptPendingAbortMarkerFencesCompletion(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	// Model a pending abort marker without changing the attempt row itself;
	// completion must refuse it even though the attempt still looks active.
	if err := tbl.put(context.Background(), "ns", dynamoRowAbort+item.ID, map[string]types.AttributeValue{
		"id": sAttr(item.ID), "targetAttemptId": sAttr(attempt.AttemptID),
	}); err != nil {
		t.Fatal(err)
	}
	_, err = store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{
		ClaimID: attempt.ClaimID, Status: "done",
	})
	if err == nil || !strings.Contains(err.Error(), "abort") {
		t.Fatalf("completion across an abort marker error = %v", err)
	}
}

type transactionSizeRecorder struct {
	sizes []int
}

func (r *transactionSizeRecorder) transact(_ context.Context, _ string, writes []durableWrite) error {
	r.sizes = append(r.sizes, len(writes))
	return nil
}

func TestTransactDurableWritesRejectsOversizedTransactionBeforeWriting(t *testing.T) {
	recorder := &transactionSizeRecorder{}
	writes := make([]durableWrite, maxDynamoTransactionWrites+1)
	if err := transactDurableWrites(context.Background(), recorder, "ns", writes); err == nil {
		t.Fatal("an oversized transaction was accepted")
	}
	if len(recorder.sizes) != 0 {
		t.Fatalf("oversized transaction reached the table: %v", recorder.sizes)
	}
	if err := transactDurableWrites(context.Background(), recorder, "ns", writes[:maxDynamoTransactionWrites]); err != nil {
		t.Fatalf("transaction at the limit was refused: %v", err)
	}
	if len(recorder.sizes) != 1 || recorder.sizes[0] != maxDynamoTransactionWrites {
		t.Fatalf("transaction sizes = %v", recorder.sizes)
	}
}

func TestDynamoStoreSaveAllowsWorkflowRetryAfterAttempt(t *testing.T) {
	item := Item{ID: "wf", Workflow: "design-build", Instructions: "brief", Dir: "./wf", Model: "org/m"}
	workflows := map[string][]WorkflowStep{"design-build": {
		{Name: "design", Instructions: "design"},
		{Name: "build", Instructions: "build"},
	}}
	tbl, attempts := newAttemptTestStore(t, item, workflows)
	first, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: item, Step: "design", StepIndex: 0})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := attempts.CompleteAttempt(context.Background(), first.AttemptID, first.Credential, AttemptCompletion{
		ClaimID: first.ClaimID, Status: "failed", Error: "boom",
	}); err != nil {
		t.Fatal(err)
	}
	store := &dynamoStore{w: &dynamoState{tbl: tbl, ns: "ns"}, attempts: attempts}
	records, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	state := records[item.ID]
	state.State = StateBacklog
	for i := range state.Steps {
		if state.Steps[i].State == StepFailed {
			state.Steps[i] = StepState{Name: state.Steps[i].Name, State: StepPending}
		}
	}
	syncStep(&state)
	if err := store.Save(map[string]ItemState{item.ID: state}); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got[item.ID].State != StateBacklog || got[item.ID].Steps[0].State != StepPending {
		t.Fatalf("workflow retry was overwritten by the stale-attempt guard: %+v", got[item.ID])
	}
}
