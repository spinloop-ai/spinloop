package factory

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestDynamoAttemptLogURIAndExactStagingEvidence(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	_, store := newAttemptTestStore(t, item, nil)
	store.WithWorkspaceConfig("workspace-bucket", "workspaces")
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_evidence"})
	if err != nil {
		t.Fatal(err)
	}
	workspaceLocation := testAttemptWorkspaceLocation(attempt)
	logLocation := "s3://logs/final.json"
	transcript := fmt.Sprintf(`{"attemptId":%q,"claim":%q,"status":"succeeded","result":"transcript-result","workspaceCommitted":true,"workspaceLocation":%q,"logUri":%q}`,
		attempt.AttemptID, attempt.ClaimID, workspaceLocation, logLocation)
	if err := store.objects.put(context.Background(), "final.json", transcript); err != nil {
		t.Fatal(err)
	}
	completion := AttemptCompletion{
		AttemptID: attempt.AttemptID, ClaimID: attempt.ClaimID, Status: "done", Result: "transcript-result",
		LogURI: logLocation, WorkspaceLocation: workspaceLocation, WorkspaceCommitted: true,
	}

	mismatched := completion
	mismatched.Result = "different-result"
	if _, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, mismatched); err == nil || !strings.Contains(err.Error(), "result") {
		t.Fatalf("transcript/completion result mismatch was accepted: %v", err)
	}
	if _, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, completion); err == nil || !strings.Contains(err.Error(), "staged workspace object") {
		t.Fatalf("missing exact staging object was accepted: %v", err)
	}
	record, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || record.Status != AttemptStatusActive || record.WorkspaceCommitted || record.State.WorkspacePointer {
		t.Fatalf("failed evidence changed the attempt: %+v, %v", record, err)
	}

	putTestAttemptStagingObject(t, store, attempt)
	completed, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, completion)
	if err != nil {
		t.Fatalf("logUri-only transcript with exact staging evidence was refused: %v", err)
	}
	if !completed.WorkspaceCommitted || completed.WorkspaceLocation != workspaceLocation || completed.LogLocation != logLocation {
		t.Fatalf("logUri evidence was not promoted exactly: %+v", completed)
	}
}
