package factory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type replacingAbortMarkerTable struct {
	*hostedMemTable
	replacement map[string]types.AttributeValue
	replaced    bool
}

func (t *replacingAbortMarkerTable) transact(ctx context.Context, ns string, writes []durableWrite) error {
	if !t.replaced {
		t.replaced = true
		if err := t.put(ctx, ns, dynamoRowAbort+attrStr(t.replacement, "id"), t.replacement); err != nil {
			return err
		}
	}
	return t.hostedMemTable.transact(ctx, ns, writes)
}

type staleAttemptReadTable struct {
	*hostedMemTable
	kind  string
	stale map[string]types.AttributeValue
}

func (t *staleAttemptReadTable) get(ctx context.Context, ns, kind string) (map[string]types.AttributeValue, bool, error) {
	if kind == t.kind && t.stale != nil {
		row := t.stale
		t.stale = nil
		return row, true, nil
	}
	return t.hostedMemTable.get(ctx, ns, kind)
}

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

func TestDynamoAttemptRejectsUnknownAndMismatchedRows(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*AttemptRecord, map[string]types.AttributeValue)
	}{
		{name: "unknown status", mutate: func(record *AttemptRecord, row map[string]types.AttributeValue) {
			record.Status = "mystery"
			row["status"] = sAttr("mystery")
		}},
		{name: "index disagreement", mutate: func(_ *AttemptRecord, row map[string]types.AttributeValue) {
			row["status"] = sAttr(AttemptStatusDone)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			item := Item{ID: "a", Instructions: "do", Dir: "./a"}
			tbl, store := newAttemptTestStore(t, item, nil)
			attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
			if err != nil {
				t.Fatal(err)
			}
			row, found, err := tbl.get(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID)
			if err != nil || !found {
				t.Fatalf("attempt row = %v, %v", found, err)
			}
			var record AttemptRecord
			if err := json.Unmarshal([]byte(attrStr(row, "doc")), &record); err != nil {
				t.Fatal(err)
			}
			test.mutate(&record, row)
			doc, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			row["doc"] = sAttr(string(doc))
			if err := tbl.put(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID, row); err != nil {
				t.Fatal(err)
			}
			if _, err := store.GetAttempt(context.Background(), attempt.AttemptID); err == nil {
				t.Fatal("an unknown or inconsistent attempt row was accepted")
			}
			if _, err := store.ActiveAttempts(context.Background()); err == nil {
				t.Fatal("an unknown or inconsistent attempt row disappeared from recovery")
			}
		})
	}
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

func TestDynamoAttemptInvocationUpdatesUseThePreviousRecordVersion(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	_, store := newAttemptTestStore(t, item, nil)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	store.now = func() time.Time { return now }
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if err := store.MarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatalf("recording invocation: %v", err)
	}
	now = now.Add(time.Second)
	if err := store.MarkAttemptAccepted(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatalf("recording acceptance: %v", err)
	}
	record, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if record.InvocationState != AttemptInvocationAccepted {
		t.Fatalf("invocation state = %q, want %q", record.InvocationState, AttemptInvocationAccepted)
	}
}

func TestDynamoAttemptAdmissionReplayReusesTheSameClaim(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	_, store := newAttemptTestStore(t, item, nil)
	req := AttemptRequest{Item: item, Launch: item, SessionID: "session-replay"}
	first, err := store.BeginAttempt(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := store.BeginAttempt(context.Background(), req)
	if err != nil {
		t.Fatalf("replaying admission: %v", err)
	}
	if !replayed.Reused || replayed.AttemptID != first.AttemptID || replayed.ClaimID != first.ClaimID || replayed.Credential != first.Credential {
		t.Fatalf("replayed attempt = %+v, first = %+v", replayed, first)
	}
	changed := req
	changed.Item.Instructions = "different work"
	changed.Launch = changed.Item
	if _, err := store.BeginAttempt(context.Background(), changed); err == nil {
		t.Fatal("a reused session admitted different work")
	}
}

func TestDynamoAttemptInvocationRevisionRejectsStaleWriter(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	stale, found, err := tbl.get(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID)
	if err != nil || !found {
		t.Fatalf("reading the initial attempt: %v, found=%v", err, found)
	}
	if err := store.MarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	store.tbl = &staleAttemptReadTable{hostedMemTable: tbl, kind: dynamoRowAttempt + attempt.AttemptID, stale: stale}
	if err := store.MarkAttemptAccepted(context.Background(), attempt.AttemptID, attempt.ClaimID); err == nil {
		t.Fatal("a stale invocation writer overwrote the newer revision")
	}
	record, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if record.InvocationState != AttemptInvocationInvoking || record.Revision != 2 {
		t.Fatalf("stale writer changed the record: %+v", record)
	}
}

func TestDynamoAttemptExpiredRecoveryLosesToHeartbeat(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, store := newAttemptTestStore(t, item, nil)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	store.now = func() time.Time { return now }
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	stale, found, err := tbl.get(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID)
	if err != nil || !found {
		t.Fatalf("reading initial attempt: %v, found=%v", err, found)
	}
	now = now.Add(AttemptClaimLease - time.Second)
	if err := store.HeartbeatAttempt(context.Background(), attempt.AttemptID, attempt.ClaimID, attempt.Credential); err != nil {
		t.Fatalf("renewing the claim: %v", err)
	}
	now = now.Add(time.Second)
	store.tbl = &staleAttemptReadTable{hostedMemTable: tbl, kind: dynamoRowAttempt + attempt.AttemptID, stale: stale}
	if err := store.FailExpiredAttempt(context.Background(), attempt.AttemptID, attempt.ClaimID, errors.New("expired")); err == nil {
		t.Fatal("stale expiry recovery failed a renewed claim")
	}
	record, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != AttemptStatusActive || record.Revision != 2 {
		t.Fatalf("renewed claim was changed by recovery: %+v", record)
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

func TestDynamoAttemptAbortDoesNotAcceptCompletedAttempt(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	_, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{
		ClaimID: attempt.ClaimID, Status: "done", Result: "finished",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.AbortAttempt(context.Background(), item.ID, attempt.AttemptID, attempt.ClaimID); err == nil {
		t.Fatal("a completed attempt was successfully aborted")
	}
	record, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || record.Status != AttemptStatusDone {
		t.Fatalf("completed attempt changed state: %+v, %v", record, err)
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

func TestDynamoAttemptDuplicateCompletionIgnoresControlIntents(t *testing.T) {
	for _, operation := range []string{OutboxOperationPriority, OutboxOperationAbort} {
		t.Run(operation, func(t *testing.T) {
			item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
			tbl, store := newAttemptTestStore(t, item, nil)
			attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
			if err != nil {
				t.Fatal(err)
			}
			completion := AttemptCompletion{ClaimID: attempt.ClaimID, Status: "done", Result: "finished"}
			if _, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, completion); err != nil {
				t.Fatal(err)
			}
			intent := DispatchIntent{
				Version: 1, Namespace: "ns", ItemID: item.ID, AttemptID: "control-" + operation,
				TargetAttemptID: attempt.AttemptID, Operation: operation, Dispatch: operation == OutboxOperationAbort,
				Item: dispatchItemFromItem(item), CreatedAt: store.timestamp(),
			}
			attrs, err := durableIntentRow(intent, OutboxStatusPending)
			if err != nil {
				t.Fatal(err)
			}
			if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+intent.AttemptID, attrs); err != nil {
				t.Fatal(err)
			}
			if _, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, completion); err != nil {
				t.Fatalf("duplicate completion was fenced by %s intent: %v", operation, err)
			}
		})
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

func testAttemptWorkspaceLocation(attempt Attempt) string {
	return fmt.Sprintf("s3://workspace-bucket/workspaces/staging/a/%s/%s.tar.gz", attempt.AttemptID, attempt.ClaimID)
}

func putTestAttemptStagingObject(t *testing.T, store *DynamoAttemptStore, attempt Attempt) {
	t.Helper()
	_, key, err := parseFactoryS3URI(testAttemptWorkspaceLocation(attempt))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.objects.put(context.Background(), key, "immutable snapshot"); err != nil {
		t.Fatal(err)
	}
}

func TestDynamoAttemptRecoversFinalTranscriptWithoutDuplicateCompletion(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	_, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	store.WithWorkspaceConfig("workspace-bucket", "workspaces")
	objects := store.objects.(*memObjects)
	location := "s3://logs/final.json"
	workspaceLocation := testAttemptWorkspaceLocation(attempt)
	putTestAttemptStagingObject(t, store, attempt)
	body := fmt.Sprintf(`{"attemptId":%q,"claim":%q,"status":"succeeded","result":"finished","workspaceCommitted":true,"workspaceLocation":%q,"logLocation":%q}`, attempt.AttemptID, attempt.ClaimID, workspaceLocation, location)
	staged := strings.Replace(body, `"status":"succeeded"`, `"status":"staged"`, 1)
	if err := objects.put(context.Background(), attempt.LogKey, staged); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.RecoverAttempt(context.Background(), attempt.AttemptRecord); err != nil || ok {
		t.Fatalf("staged transcript was accepted as completion: ok=%v err=%v", ok, err)
	}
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
	if recovered.Status != AttemptStatusDone || recovered.LogLocation != location || recovered.LogKey != "" || !recovered.WorkspaceCommitted || recovered.WorkspaceLocation != workspaceLocation {
		t.Fatalf("recovered record = %+v", recovered)
	}
	again, ok, err := store.RecoverAttempt(context.Background(), recovered)
	if err != nil || ok || again.Status != AttemptStatusDone {
		t.Fatalf("terminal recovery repeated a transition: %+v, %v, %v", again, ok, err)
	}
}

func TestDynamoAttemptRecoveryReconcilesExpiredStagedIntent(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	store.WithWorkspaceConfig("workspace-bucket", "workspaces")
	record := attempt.AttemptRecord
	record.ClaimExpiresAt = store.now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	attrs, err := attemptRecordRow(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowAttempt+record.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"attemptId":%q,"claim":%q,"status":"staged","result":"finished","workspaceLocation":%q,"logLocation":"s3://logs/final.json"}`, record.AttemptID, record.ClaimID, testAttemptWorkspaceLocation(attempt))
	if err := store.objects.(*memObjects).put(context.Background(), record.LogKey, body); err != nil {
		t.Fatal(err)
	}
	recovered, ok, err := store.RecoverAttempt(context.Background(), record)
	if err != nil || !ok {
		t.Fatalf("expired staged intent was not reconciled: ok=%v err=%v", ok, err)
	}
	if recovered.Status != AttemptStatusFailed || recovered.Completion == nil || !strings.Contains(recovered.Completion.Error, "did not produce a final transcript") {
		t.Fatalf("staged recovery outcome = %+v", recovered)
	}
	if recovered.WorkspaceCommitted || recovered.State.WorkspacePointer {
		t.Fatalf("staged intent was promoted as a workspace commit: %+v", recovered)
	}
}

func TestDynamoAttemptRecoveryLeavesAmbiguousStagedIntentForRemoteStop(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	record, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	record.ClaimExpiresAt = store.now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	attrs, err := attemptRecordRow(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowAttempt+record.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"attemptId":%q,"claim":%q,"status":"staged","result":"finished","workspaceLocation":%q,"logLocation":"s3://logs/final.json"}`, record.AttemptID, record.ClaimID, testAttemptWorkspaceLocation(attempt))
	if err := store.objects.(*memObjects).put(context.Background(), record.LogKey, body); err != nil {
		t.Fatal(err)
	}
	latest, ok, err := store.RecoverAttempt(context.Background(), record)
	if err != nil || ok || latest.Status != AttemptStatusActive {
		t.Fatalf("ambiguous staged intent was completed instead of left for remote stop: %+v, ok=%v err=%v", latest, ok, err)
	}
}

func TestDynamoAttemptRecoveryRequiresIdentityAndCommittedSuccess(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	_, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	store.WithWorkspaceConfig("workspace-bucket", "workspaces")
	objects := store.objects.(*memObjects)
	workspaceLocation := testAttemptWorkspaceLocation(attempt)
	base := fmt.Sprintf(`{"attemptId":%q,"claim":%q,"status":"succeeded","result":"finished","workspaceCommitted":true,"workspaceLocation":%q,"logLocation":"s3://logs/final.json"}`, attempt.AttemptID, attempt.ClaimID, workspaceLocation)
	missingIdentity := strings.Replace(base, `"attemptId":`+fmt.Sprintf("%q", attempt.AttemptID)+`,`, ``, 1)
	if err := objects.put(context.Background(), attempt.LogKey, missingIdentity); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.RecoverAttempt(context.Background(), attempt.AttemptRecord); err == nil || ok {
		t.Fatalf("transcript without attempt identity was accepted: ok=%v err=%v", ok, err)
	}
	for _, status := range []string{"done", "completed"} {
		body := strings.Replace(base, `"status":"succeeded"`, `"status":"`+status+`"`, 1)
		body = strings.Replace(body, `"workspaceCommitted":true`, `"workspaceCommitted":false`, 1)
		if err := objects.put(context.Background(), attempt.LogKey, body); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := store.RecoverAttempt(context.Background(), attempt.AttemptRecord); err != nil || ok {
			t.Fatalf("uncommitted %s transcript was accepted: ok=%v err=%v", status, ok, err)
		}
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

func TestDynamoAttemptTerminalReplaySeesReplacementAttemptRow(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_original"})
	if err != nil {
		t.Fatal(err)
	}
	completion := AttemptCompletion{ClaimID: attempt.ClaimID, Status: "done", Result: "finished"}
	if _, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, completion); err != nil {
		t.Fatal(err)
	}
	original, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	replacement := original
	replacement.AttemptID = "att_replacement"
	replacement.ClaimID = "claim_replacement"
	replacement.SessionID = "ses_replacement"
	replacement.Status = AttemptStatusActive
	replacement.Revision = 1
	replacement.Completion = nil
	replacement.State = ItemState{State: StateRunning, AttemptID: replacement.AttemptID, ClaimID: replacement.ClaimID}
	attrs, err := attemptRecordRow(replacement)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowAttempt+replacement.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	// Remove the other possible ownership evidence. The attempt row alone must
	// still fence an identical replay of the old completion.
	if err := tbl.del(context.Background(), "ns", dynamoRowState+item.ID); err != nil {
		t.Fatal(err)
	}
	if err := tbl.del(context.Background(), "ns", dynamoRowOutbox+replacement.AttemptID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, completion); err == nil {
		t.Fatal("an old completion was acknowledged behind a replacement attempt row")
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

func TestDynamoAttemptWorkspacePromotionIsConditionalAndExact(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	_, store := newAttemptTestStore(t, item, nil)
	store.WithWorkspaceConfig("workspace-bucket", "workspaces")
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	workspaceLocation := testAttemptWorkspaceLocation(attempt)
	putTestAttemptStagingObject(t, store, attempt)
	finalBody := fmt.Sprintf(`{"attemptId":%q,"claim":%q,"status":"succeeded","result":"finished","workspaceCommitted":true,"workspaceLocation":%q,"logLocation":"s3://logs/final.json"}`, attempt.AttemptID, attempt.ClaimID, workspaceLocation)
	if err := store.objects.(*memObjects).put(context.Background(), "final.json", finalBody); err != nil {
		t.Fatal(err)
	}
	completed, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{
		ClaimID: attempt.ClaimID, Status: "done", Result: "finished", LogLocation: "s3://logs/final.json", WorkspaceLocation: workspaceLocation, WorkspaceCommitted: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !completed.WorkspaceCommitted || completed.WorkspaceLocation != workspaceLocation || !completed.State.WorkspacePointer || completed.State.WorkspaceLocation != workspaceLocation {
		t.Fatalf("workspace was not promoted with completion: %+v", completed)
	}
}

func TestDynamoAttemptCompletionRejectsStagedOrForeignTranscript(t *testing.T) {
	for _, test := range []struct {
		name string
		body func(Attempt) string
	}{
		{name: "staged", body: func(attempt Attempt) string {
			return fmt.Sprintf(`{"attemptId":%q,"claim":%q,"status":"staged","result":"finished","logLocation":"s3://logs/final.json"}`, attempt.AttemptID, attempt.ClaimID)
		}},
		{name: "foreign", body: func(attempt Attempt) string {
			return fmt.Sprintf(`{"attemptId":"att_other","claim":"claim_other","status":"succeeded","result":"finished","workspaceCommitted":true,"workspaceLocation":%q,"logLocation":"s3://logs/final.json"}`, testAttemptWorkspaceLocation(attempt))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
			_, store := newAttemptTestStore(t, item, nil)
			attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.objects.(*memObjects).put(context.Background(), "final.json", test.body(attempt)); err != nil {
				t.Fatal(err)
			}
			_, err = store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{
				ClaimID: attempt.ClaimID, Status: "done", Result: "finished", LogLocation: "s3://logs/final.json",
			})
			if err == nil {
				t.Fatal("an invalid final transcript was accepted")
			}
			record, getErr := store.GetAttempt(context.Background(), attempt.AttemptID)
			if getErr != nil || record.Status != AttemptStatusActive {
				t.Fatalf("invalid completion changed the attempt: %+v, %v", record, getErr)
			}
		})
	}
}

func TestDynamoAttemptWorkspacePromotionRejectsUnsafeLocations(t *testing.T) {
	for _, test := range []struct {
		name     string
		location func(Attempt) string
	}{
		{name: "missing", location: func(Attempt) string { return "" }},
		{name: "canonical", location: func(Attempt) string { return "s3://workspace-bucket/workspaces/items/a.tar.gz" }},
		{name: "wrong attempt", location: func(attempt Attempt) string {
			return "s3://workspace-bucket/workspaces/staging/a/att_other/claim.tar.gz"
		}},
		{name: "wrong bucket", location: func(attempt Attempt) string {
			return "s3://other-bucket/workspaces/staging/a/" + attempt.AttemptID + "/" + attempt.ClaimID + ".tar.gz"
		}},
		{name: "dot segment", location: func(attempt Attempt) string {
			return "s3://workspace-bucket/workspaces/staging/a/../" + attempt.AttemptID + "/" + attempt.ClaimID + ".tar.gz"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
			_, store := newAttemptTestStore(t, item, nil)
			store.WithWorkspaceConfig("workspace-bucket", "workspaces")
			attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{
				ClaimID: attempt.ClaimID, Status: "done", Result: "finished", LogLocation: "s3://logs/final.json", WorkspaceLocation: test.location(attempt), WorkspaceCommitted: true,
			})
			if err == nil {
				t.Fatal("unsafe workspace location was accepted")
			}
			record, getErr := store.GetAttempt(context.Background(), attempt.AttemptID)
			if getErr != nil {
				t.Fatal(getErr)
			}
			if record.Status != AttemptStatusActive || record.WorkspaceCommitted || record.State.WorkspacePointer {
				t.Fatalf("unsafe completion changed durable state: %+v", record)
			}
		})
	}
}

func TestDynamoAttemptCompletionReadsDocumentOnlyOwnership(t *testing.T) {
	for _, test := range []struct {
		name       string
		owner      string
		wantStatus string
		wantErr    bool
	}{
		{name: "current owner", owner: "", wantStatus: AttemptStatusDone},
		{name: "newer document owner", owner: "att_newer", wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
			tbl, store := newAttemptTestStore(t, item, nil)
			attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
			if err != nil {
				t.Fatal(err)
			}
			row, found, err := tbl.get(context.Background(), "ns", dynamoRowState+item.ID)
			if err != nil || !found {
				t.Fatalf("state row = %v, %v", found, err)
			}
			delete(row, "attemptId")
			if test.owner != "" {
				var state ItemState
				if err := json.Unmarshal([]byte(attrStr(row, "doc")), &state); err != nil {
					t.Fatal(err)
				}
				state.AttemptID = test.owner
				state.ClaimID = "claim_newer"
				doc, err := json.Marshal(state)
				if err != nil {
					t.Fatal(err)
				}
				row["doc"] = sAttr(string(doc))
			}
			if err := tbl.put(context.Background(), "ns", dynamoRowState+item.ID, row); err != nil {
				t.Fatal(err)
			}
			_, err = store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{
				ClaimID: attempt.ClaimID, Status: "done", Result: "finished",
			})
			if test.wantErr {
				if err == nil {
					t.Fatal("completion overwrote a newer document-only owner")
				}
				return
			}
			if err != nil {
				t.Fatalf("valid document-only owner was rejected: %v", err)
			}
			completed, getErr := store.GetAttempt(context.Background(), attempt.AttemptID)
			if getErr != nil {
				t.Fatal(getErr)
			}
			if completed.Status != test.wantStatus {
				t.Fatalf("completion status = %q", completed.Status)
			}
		})
	}
}

func TestDynamoAttemptReplayChecksCurrentOwnershipAndFences(t *testing.T) {
	for _, test := range []struct {
		name  string
		setup func(*testing.T, *hostedMemTable, Item, Attempt)
	}{
		{
			name: "missing state row",
			setup: func(t *testing.T, tbl *hostedMemTable, item Item, _ Attempt) {
				if err := tbl.del(context.Background(), "ns", dynamoRowState+item.ID); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "newer attempt owner",
			setup: func(t *testing.T, tbl *hostedMemTable, item Item, _ Attempt) {
				row, found, err := tbl.get(context.Background(), "ns", dynamoRowState+item.ID)
				if err != nil || !found {
					t.Fatalf("state row = %v, %v", found, err)
				}
				row["attemptId"] = sAttr("att_newer")
				row["doc"] = sAttr(`{"state":"running","attemptId":"att_newer","claimId":"claim_newer"}`)
				if err := tbl.put(context.Background(), "ns", dynamoRowState+item.ID, row); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "pending abort",
			setup: func(t *testing.T, tbl *hostedMemTable, item Item, _ Attempt) {
				if err := tbl.put(context.Background(), "ns", dynamoRowAbort+item.ID, map[string]types.AttributeValue{
					"id": sAttr(item.ID), "targetAttemptId": sAttr("att_target"),
				}); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
			tbl, store := newAttemptTestStore(t, item, nil)
			attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_replay_fence"})
			if err != nil {
				t.Fatal(err)
			}
			test.setup(t, tbl, item, attempt)
			_, err = store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_replay_fence"})
			if err == nil {
				t.Fatal("same-session replay bypassed current ownership or fencing")
			}
		})
	}
}

func TestDynamoAttemptAbortAdoptsCompatibleItemMarker(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_marker_adoption"})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowAbort+item.ID, map[string]types.AttributeValue{
		"id": sAttr(item.ID), "requestedAt": sAttr("2026-01-02T03:04:05Z"),
		"targetAttemptId": sAttr(attempt.AttemptID), "claimId": sAttr(attempt.ClaimID),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.AbortAttempt(context.Background(), item.ID, attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatalf("compatible item marker was not adopted: %v", err)
	}
	marker, found, err := tbl.get(context.Background(), "ns", dynamoRowAbort+item.ID)
	if err != nil || !found || attrStr(marker, "targetAttemptId") != attempt.AttemptID || attrStr(marker, "claimId") != attempt.ClaimID {
		t.Fatalf("adopted marker lost identity: %+v, found=%v, err=%v", marker, found, err)
	}
}

func TestDynamoAttemptAbortRejectsUntargetedMarker(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_untargeted_marker"})
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowAbort+item.ID, map[string]types.AttributeValue{
		"id": sAttr(item.ID), "requestedAt": sAttr("2026-01-02T03:04:05Z"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.AbortAttempt(context.Background(), item.ID, attempt.AttemptID, attempt.ClaimID); err == nil {
		t.Fatal("an untargeted marker was adopted without proof of ownership")
	}
	marker, found, err := tbl.get(context.Background(), "ns", dynamoRowAbort+item.ID)
	if err != nil || !found || attrStr(marker, "targetAttemptId") != "" {
		t.Fatalf("untargeted marker was overwritten: %+v, %v, %v", marker, found, err)
	}
}

func TestDynamoAttemptAbortMarkerReplacementIsFenced(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_marker_replacement"})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	const requested = "2026-01-02T03:04:05Z"
	marker := map[string]types.AttributeValue{
		"id": sAttr(item.ID), "requestedAt": sAttr(requested),
		"targetAttemptId": sAttr(attempt.AttemptID), "claimId": sAttr(attempt.ClaimID),
	}
	replacement := cloneTestAttrs(marker)
	replacement["attemptId"] = sAttr("att_replacement")
	racing := &replacingAbortMarkerTable{hostedMemTable: tbl, replacement: replacement}
	store.tbl = racing
	if err := store.AbortAttempt(context.Background(), item.ID, attempt.AttemptID, attempt.ClaimID); err == nil {
		t.Fatal("a replacement abort marker was overwritten")
	}
	row, found, err := racing.get(context.Background(), "ns", dynamoRowAbort+item.ID)
	if err != nil || !found || attrStr(row, "attemptId") != "att_replacement" {
		t.Fatalf("replacement marker was not retained: found=%v row=%+v err=%v", found, row, err)
	}
	record, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || record.Status != AttemptStatusActive {
		t.Fatalf("marker race changed the attempt: %+v, %v", record, err)
	}
}

func TestDynamoAttemptAbortDoesNotOverwriteConcurrentInvocation(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_abort_race"})
	if err != nil {
		t.Fatal(err)
	}
	stale, found, err := tbl.get(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID)
	if err != nil || !found {
		t.Fatalf("reading initial attempt: %v, found=%v", err, found)
	}
	if won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	store.tbl = &staleAttemptReadTable{hostedMemTable: tbl, kind: dynamoRowAttempt + attempt.AttemptID, stale: stale}
	if err := store.AbortAttempt(context.Background(), item.ID, attempt.AttemptID, attempt.ClaimID); err == nil {
		t.Fatal("stale abort snapshot overwrote a concurrent invocation")
	}
	record, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || record.Status != AttemptStatusActive || record.InvocationState != AttemptInvocationInvoking {
		t.Fatalf("concurrent invocation was changed by abort: %+v, %v", record, err)
	}
}

func TestDynamoAttemptRemoteStopIntentAndConfirmationAreDurableAndIdempotent(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_remote_stop"})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	if err := store.AbortAttempt(context.Background(), item.ID, attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	record, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || !attemptRemoteStopPending(record) || record.RemoteStopState != AttemptRemoteStopPending {
		t.Fatalf("abort did not persist remote stop intent: %+v, %v", record, err)
	}
	marker, found, err := tbl.get(context.Background(), "ns", dynamoRowAbort+item.ID)
	if err != nil || !found || attrStr(marker, "targetAttemptId") != attempt.AttemptID || attrStr(marker, "claimId") != attempt.ClaimID {
		t.Fatalf("abort marker does not retain attempt identity: %+v, found=%v, err=%v", marker, found, err)
	}
	pending, err := store.PendingAttemptStops(context.Background())
	if err != nil || len(pending) != 1 || pending[0].AttemptID != attempt.AttemptID {
		t.Fatalf("pending stop recovery = %+v, %v", pending, err)
	}
	confirmed, err := store.ConfirmAttemptStop(context.Background(), item.ID, attempt.AttemptID, attempt.ClaimID)
	if err != nil || confirmed.RemoteStopState != AttemptRemoteStopConfirmed {
		t.Fatalf("confirming stop = %+v, %v", confirmed, err)
	}
	again, err := store.ConfirmAttemptStop(context.Background(), item.ID, attempt.AttemptID, attempt.ClaimID)
	if err != nil || again.Revision != confirmed.Revision || again.RemoteStopState != AttemptRemoteStopConfirmed {
		t.Fatalf("duplicate confirmation changed the record: %+v, %v", again, err)
	}
	if _, err := store.ConfirmAttemptStop(context.Background(), item.ID, attempt.AttemptID, "claim_wrong"); err == nil {
		t.Fatal("confirmation accepted a different claim")
	}
	pending, err = store.PendingAttemptStops(context.Background())
	if err != nil || len(pending) != 0 {
		t.Fatalf("confirmed attempt remained pending: %+v, %v", pending, err)
	}
}
