package factory

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func newAttemptTestStore(t *testing.T, item Item, workflows map[string][]WorkflowStep) (*hostedMemTable, *DynamoAttemptStore) {
	t.Helper()
	tbl := newHostedMemTable()
	seedHostedItem(tbl, item, 0)
	store := NewDynamoAttemptStore(tbl, "ns", newMemObjects(), workflows)
	store.WithAttemptCredentialProvider(&MemoryAttemptCredentialProvider{Secret: "test-deployment-secret", Ref: "arn:aws:secretsmanager:us-east-1:123456789012:secret:factory-api"})
	store.now = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	next := 0
	store.attemptID = func() (string, error) {
		next++
		return fmt.Sprintf("att_test_%d", next), nil
	}
	return tbl, store
}

func TestDynamoAttemptBeginAndCompletionAreDurableAndIdempotent(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, FactoryAPIURL: "http://factory.test"})
	if err != nil {
		t.Fatal(err)
	}
	if attempt.AttemptID == "" || attempt.ClaimID == "" || attempt.Credential == "" {
		t.Fatalf("incomplete attempt: %+v", attempt)
	}
	if want := "attempts/" + attempt.AttemptID + "/transcript.json"; attempt.LogKey != want {
		t.Fatalf("log key = %q, want %q", attempt.LogKey, want)
	}
	row, found, err := tbl.get(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID)
	if err != nil || !found {
		t.Fatalf("attempt row missing: %v", err)
	}
	if strings.Contains(attrStr(row, "doc"), attempt.Credential) {
		t.Fatal("raw attempt credential was persisted")
	}
	if attrStr(row, "status") != AttemptStatusActive || attrStr(row, "claimId") != attempt.ClaimID {
		t.Fatalf("attempt row = %+v", row)
	}
	outboxRow, found, err := tbl.get(context.Background(), "ns", dynamoRowOutbox+attempt.AttemptID)
	if err != nil || !found {
		t.Fatalf("outbox row missing: %v", err)
	}
	if async, ok := outboxRow["async"].(*types.AttributeValueMemberBOOL); !ok || !async.Value {
		t.Fatalf("async outbox row is not indexed for the stream filter: %+v", outboxRow)
	}
	completion := AttemptCompletion{AttemptID: attempt.AttemptID, Claim: attempt.ClaimID, Status: "succeeded", Result: "answer", LogLocation: "s3://logs/a.log"}
	completed, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, completion)
	if err != nil {
		t.Fatal(err)
	}
	if completed.Status != AttemptStatusDone || completed.Completion == nil {
		t.Fatalf("completion = %+v", completed)
	}
	again, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, completion)
	if err != nil || again.Status != AttemptStatusDone {
		t.Fatalf("duplicate completion = %+v, %v", again, err)
	}
	if _, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, "wrong", completion); err == nil || !strings.Contains(err.Error(), "credential") {
		t.Fatalf("wrong credential error = %v", err)
	}
}

func TestDynamoAttemptCompletionRejectsUnknownStaleAndWrongClaim(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	_, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	completion := AttemptCompletion{ClaimID: attempt.ClaimID, Status: "done"}
	if _, err := store.CompleteAttempt(context.Background(), "att_unknown", attempt.Credential, completion); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("unknown attempt error = %v", err)
	}
	completion.ClaimID = "att_wrong_claim"
	if _, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, completion); err == nil || !strings.Contains(err.Error(), "claim") {
		t.Fatalf("wrong claim error = %v", err)
	}
}

func TestDynamoAttemptAbortFencesLateCompletion(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	_, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AbortAttempt(context.Background(), item.ID, attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	record, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || record.Status != AttemptStatusAborted {
		t.Fatalf("aborted record = %+v, %v", record, err)
	}
	_, err = store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{
		ClaimID: attempt.ClaimID, Status: "done", LogLocation: "s3://logs/late.log",
	})
	if err == nil || !strings.Contains(err.Error(), "abort") {
		t.Fatalf("late completion error = %v", err)
	}
}

func TestDynamoAttemptRemovalFencesCompletion(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowRemoval+item.ID, map[string]types.AttributeValue{"id": sAttr(item.ID)}); err != nil {
		t.Fatal(err)
	}
	_, err = store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{
		ClaimID: attempt.ClaimID, Status: "done",
	})
	if err == nil || !strings.Contains(err.Error(), "removed") {
		t.Fatalf("removal fence error = %v", err)
	}
}

func TestDynamoAttemptRecoverPendingOnlyTouchesAsyncIntents(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, store := newAttemptTestStore(t, item, nil)
	for _, tc := range []struct {
		id    string
		async bool
	}{{"att_async", true}, {"att_fargate", false}} {
		intent := DispatchIntent{
			Version: 1, Namespace: "ns", ItemID: item.ID, AttemptID: tc.id,
			Operation: OutboxOperationDispatch, Dispatch: true, Async: tc.async,
			Item: dispatchItemFromItem(item), CreatedAt: "2026-01-02T03:04:05Z",
		}
		attrs, err := durableIntentRow(intent, OutboxStatusPending)
		if err != nil {
			t.Fatal(err)
		}
		if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+tc.id, attrs); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RecoverPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	asyncRow, _, _ := tbl.get(context.Background(), "ns", dynamoRowOutbox+"att_async")
	fargateRow, _, _ := tbl.get(context.Background(), "ns", dynamoRowOutbox+"att_fargate")
	if attrStr(asyncRow, "status") != OutboxStatusFailed || attrStr(fargateRow, "status") != OutboxStatusPending {
		t.Fatalf("recovery statuses: async=%q fargate=%q", attrStr(asyncRow, "status"), attrStr(fargateRow, "status"))
	}
}

func TestDynamoAttemptPreservesAuthoredItemAndRejectsMismatchedLaunch(t *testing.T) {
	item := Item{ID: "a", Instructions: "authored", Dir: "./a", Model: "authored/model"}
	tbl, store := newAttemptTestStore(t, item, nil)
	launch := item
	launch.Instructions = "effective"
	launch.Model = "deployed/model"
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: launch})
	if err != nil {
		t.Fatal(err)
	}
	if attempt.Dispatch.Item.Model != "authored/model" || attempt.Dispatch.Launch == nil || attempt.Dispatch.Launch.Model != "deployed/model" {
		t.Fatalf("authored and effective launch were conflated: %+v", attempt.Dispatch)
	}

	_, other := newAttemptTestStore(t, item, nil)
	launch.ID = "other"
	if _, err := other.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: launch}); err == nil {
		t.Fatal("a launch for another item was admitted")
	}
	rows, err := other.tbl.queryPrefix(context.Background(), "ns", dynamoRowOutbox)
	if err != nil || len(rows) != 0 {
		t.Fatalf("mismatched launch wrote an intent: %+v, %v", rows, err)
	}
	_ = tbl
}

func TestDynamoAttemptDuplicateCompletionIsFencedByReplacement(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, store := newAttemptTestStore(t, item, nil)
	first, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	completion := AttemptCompletion{ClaimID: first.ClaimID, Status: "done", Result: "first"}
	if _, err := store.CompleteAttempt(context.Background(), first.AttemptID, first.Credential, completion); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteAttempt(context.Background(), first.AttemptID, first.Credential, completion); err != nil {
		t.Fatalf("immediate duplicate was not idempotent: %v", err)
	}
	if err := tbl.del(context.Background(), "ns", dynamoRowState+item.ID); err != nil {
		t.Fatal(err)
	}
	second, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	if second.AttemptID == first.AttemptID {
		t.Fatal("replacement reused the attempt identity")
	}
	if _, err := store.CompleteAttempt(context.Background(), first.AttemptID, first.Credential, completion); err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Fatalf("duplicate from replaced attempt = %v", err)
	}
}

func TestDynamoAttemptCustomLogLocationIsReadExactly(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, LogKey: "custom/original.json"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.objects.put(context.Background(), "other/final.json", "final transcript"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{
		ClaimID: attempt.ClaimID, Status: "done", LogLocation: "s3://logs/other/final.json",
	}); err != nil {
		t.Fatal(err)
	}
	record, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	body, ok, err := store.ReadAttemptLog(context.Background(), record)
	if err != nil || !ok || body != "final transcript" {
		t.Fatalf("exact log location = %q, %v, %v", body, ok, err)
	}
	_ = tbl
}

func TestDynamoAttemptRecoversFinalTranscriptWithoutDuplicateCompletion(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	_, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	objects := store.objects.(*memObjects)
	location := "s3://logs/final.json"
	body := fmt.Sprintf(`{"attemptId":%q,"claim":%q,"status":"succeeded","result":"finished","logLocation":%q}`, attempt.AttemptID, attempt.ClaimID, location)
	if err := objects.put(context.Background(), attempt.LogKey, body); err != nil {
		t.Fatal(err)
	}
	if err := objects.put(context.Background(), "final.json", body); err != nil {
		t.Fatal(err)
	}
	recovered, ok, err := store.RecoverAttempt(context.Background(), attempt.AttemptRecord)
	if err != nil || !ok {
		t.Fatalf("transcript recovery = %+v, %v, %v", recovered, ok, err)
	}
	if recovered.Status != AttemptStatusDone || recovered.LogLocation != location || recovered.LogKey != "" {
		t.Fatalf("recovered record = %+v", recovered)
	}
	again, ok, err := store.RecoverAttempt(context.Background(), recovered)
	if err != nil || ok || again.Status != AttemptStatusDone {
		t.Fatalf("terminal recovery repeated a transition: %+v, %v, %v", again, ok, err)
	}
}

func TestDynamoAttemptExactLogLocationWinsOverOriginalKey(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	_, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	objects := store.objects.(*memObjects)
	if err := objects.put(context.Background(), attempt.LogKey, "stale"); err != nil {
		t.Fatal(err)
	}
	if err := objects.put(context.Background(), "final.json", "final"); err != nil {
		t.Fatal(err)
	}
	record := attempt.AttemptRecord
	record.LogLocation = "s3://logs/final.json"
	body, ok, err := store.ReadAttemptLog(context.Background(), record)
	if err != nil || !ok || body != "final" {
		t.Fatalf("exact log = %q, %v, %v", body, ok, err)
	}
}

func TestDynamoAttemptRefusesSecondAdmissionWhenStateRowIsMissing(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, store := newAttemptTestStore(t, item, nil)
	first, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.del(context.Background(), "ns", dynamoRowState+item.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item}); err == nil {
		t.Fatal("a second attempt was admitted behind an active durable claim")
	}
	rows, err := tbl.queryPrefix(context.Background(), "ns", dynamoRowAttempt)
	if err != nil || len(rows) != 1 || attrStr(rows[0], "attemptId") != first.AttemptID {
		t.Fatalf("second admission wrote an attempt: %+v, %v", rows, err)
	}
}

func TestDynamoAttemptWorkflowCompletionAllowsNextStep(t *testing.T) {
	item := Item{ID: "wf", Workflow: "design-build", Instructions: "brief", Dir: "./wf", Model: "org/m"}
	workflows := map[string][]WorkflowStep{"design-build": {
		{Name: "design", Instructions: "design"},
		{Name: "build", Instructions: "build"},
	}}
	_, store := newAttemptTestStore(t, item, workflows)
	first, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Step: "design", StepIndex: 0})
	if err != nil {
		t.Fatal(err)
	}
	if first.Step != "design" || first.Dispatch.Launch == nil || first.Dispatch.Launch.Instructions != "design\n\nbrief" {
		t.Fatalf("first workflow launch = %+v", first.Dispatch)
	}
	if _, err := store.CompleteAttempt(context.Background(), first.AttemptID, first.Credential, AttemptCompletion{
		ClaimID: first.ClaimID, Status: "done", Result: "designed", LogLocation: "s3://logs/design.log",
	}); err != nil {
		t.Fatal(err)
	}
	second, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Step: "build", StepIndex: 1})
	if err != nil {
		t.Fatal(err)
	}
	if second.AttemptID == first.AttemptID || second.Step != "build" || second.Dispatch.Launch.Instructions != "build" {
		t.Fatalf("second workflow launch = %+v", second.Dispatch)
	}
}
