package factory

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func TestMemoryAttemptCompletionIdempotencyKeyAndBody(t *testing.T) {
	store := NewMemoryAttemptStore()
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_completion_key"})
	if err != nil {
		t.Fatal(err)
	}
	completion := AttemptCompletion{
		AttemptID: attempt.AttemptID, Claim: attempt.ClaimID, Status: "succeeded",
		Result: map[string]any{"answer": "original"},
	}
	key := expectedAttemptCompletionKey(attempt.AttemptID, attempt.ClaimID)
	first, err := store.CompleteAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.Credential, completion, key)
	if err != nil {
		t.Fatal(err)
	}
	if first.CompletionKey != key || first.CompletionHash == "" || first.Completion == nil {
		t.Fatalf("completion was not durably keyed: %+v", first)
	}
	replay, err := store.CompleteAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.Credential, completion, key)
	if err != nil {
		t.Fatalf("identical retry: %v", err)
	}
	if replay.Completion == nil || replay.Completion.Result.(map[string]any)["answer"] != "original" {
		t.Fatalf("retry did not return the recorded result: %+v", replay.Completion)
	}

	changed := completion
	changed.Result = map[string]any{"answer": "changed"}
	if _, err := store.CompleteAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.Credential, changed, key); err == nil {
		t.Fatal("the same key was accepted for a different completion body")
	}
	if _, err := store.CompleteAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.Credential, completion, "att_other:completion:claim_other"); err == nil {
		t.Fatal("a key for another attempt and claim was accepted")
	}
	wrongAttempt := completion
	wrongAttempt.AttemptID = "att_other"
	if _, err := store.CompleteAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.Credential, wrongAttempt, key); err == nil {
		t.Fatal("a completion for another attempt was accepted")
	}
	wrongClaim := completion
	wrongClaim.ClaimID = "claim_other"
	wrongClaim.Claim = ""
	if _, err := store.CompleteAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.Credential, wrongClaim, expectedAttemptCompletionKey(attempt.AttemptID, "claim_other")); err == nil {
		t.Fatal("a completion for another claim was accepted")
	}
	if _, err := store.CompleteAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.Credential, completion, ""); err == nil {
		t.Fatal("a keyed completion accepted an empty key")
	}

	legacyItem := Item{ID: "b", Instructions: "do", Dir: "./b"}
	legacy, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: legacyItem, Launch: legacyItem, SessionID: "ses_legacy_completion"})
	if err != nil {
		t.Fatal(err)
	}
	legacyCompletion := AttemptCompletion{ClaimID: legacy.ClaimID, Status: "done", Result: "legacy"}
	legacyFirst, err := store.CompleteAttempt(context.Background(), legacy.AttemptID, legacy.Credential, legacyCompletion)
	if err != nil {
		t.Fatal(err)
	}
	if legacyFirst.CompletionKey != expectedAttemptCompletionKey(legacy.AttemptID, legacy.ClaimID) {
		t.Fatalf("legacy completion did not derive its deterministic key: %+v", legacyFirst)
	}
	if _, err := store.CompleteAttempt(context.Background(), legacy.AttemptID, legacy.Credential, legacyCompletion); err != nil {
		t.Fatalf("legacy exact retry was not idempotent: %v", err)
	}
}

func TestDynamoAttemptCompletionIdempotencySurvivesStoreRecreation(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	tbl, store := newAttemptTestStore(t, item, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_durable_completion_key"})
	if err != nil {
		t.Fatal(err)
	}
	completion := AttemptCompletion{
		AttemptID: attempt.AttemptID, Claim: attempt.ClaimID, Status: "succeeded",
		Result: "durable-original",
	}
	key := expectedAttemptCompletionKey(attempt.AttemptID, attempt.ClaimID)
	first, err := store.CompleteAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.Credential, completion, key)
	if err != nil {
		t.Fatal(err)
	}
	row, found, err := tbl.get(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID)
	if err != nil || !found {
		t.Fatalf("attempt row = %v, %v", found, err)
	}
	if attrStr(row, "completionKey") != key || attrStr(row, "completionHash") == "" {
		t.Fatalf("completion key/hash were not persisted: %+v", row)
	}

	// A new store over the same table must deduplicate from durable state, not
	// from a process-local cache.
	other := NewDynamoAttemptStore(tbl, "ns", store.objects, nil)
	other.now = store.now
	replay, err := other.CompleteAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.Credential, completion, key)
	if err != nil {
		t.Fatalf("durable identical retry: %v", err)
	}
	if replay.Completion == nil || replay.Completion.Result != "durable-original" || replay.CompletionKey != key {
		t.Fatalf("durable retry returned a different completion: %+v", replay)
	}
	changed := completion
	changed.Result = "durable-changed"
	if _, err := other.CompleteAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.Credential, changed, key); err == nil {
		t.Fatal("Dynamo accepted a different body with the recorded key")
	}
	if _, err := other.CompleteAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.Credential, completion, "wrong-key"); err == nil {
		t.Fatal("Dynamo accepted a mismatched key")
	}
	if _, err := other.CompleteAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.Credential, completion, ""); err == nil {
		t.Fatal("Dynamo accepted an empty key")
	}

	// A later removal fence still wins over an otherwise identical retry.
	if err := tbl.put(context.Background(), "ns", dynamoRowRemoval+item.ID, map[string]types.AttributeValue{"id": sAttr(item.ID)}); err != nil {
		t.Fatal(err)
	}
	if _, err := other.CompleteAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.Credential, completion, key); err == nil || !strings.Contains(err.Error(), "removed") {
		t.Fatalf("removal fence was bypassed: %v", err)
	}
	_ = first
}

func TestAttemptCompletionAPIKeyValidationAndRecordedResult(t *testing.T) {
	wl, _, _ := testWorkList(t, itemsFile(itemSpec{id: "a", instr: "do", dir: "./a"}), nil)
	store := NewMemoryAttemptStore()
	wl.WithAttemptStore(store)
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_api_completion_key"})
	if err != nil {
		t.Fatal(err)
	}
	srv := workListServer(t, wl, "operator-token")
	defer srv.Close()
	path := "/v1/attempts/" + attempt.AttemptID + "/completion"
	body := fmt.Sprintf(`{"attemptId":%q,"claim":%q,"status":"succeeded","result":"original"}`, attempt.AttemptID, attempt.ClaimID)
	key := expectedAttemptCompletionKey(attempt.AttemptID, attempt.ClaimID)
	code, raw := apiDoWithStartKey(t, srv, attempt.Credential, path, body, key)
	if code != http.StatusAccepted || !strings.Contains(raw, `"result":"original"`) {
		t.Fatalf("first keyed completion = %d: %s", code, raw)
	}
	code, raw = apiDoWithStartKey(t, srv, attempt.Credential, path, body, key)
	if code != http.StatusAccepted || !strings.Contains(raw, `"result":"original"`) {
		t.Fatalf("identical keyed retry = %d: %s", code, raw)
	}
	changed := strings.Replace(body, "original", "changed", 1)
	code, _ = apiDoWithStartKey(t, srv, attempt.Credential, path, changed, key)
	if code != http.StatusConflict {
		t.Fatalf("same key with changed body = %d, want 409", code)
	}
	code, _ = apiDoWithStartKey(t, srv, attempt.Credential, path, body, "wrong-key")
	if code != http.StatusConflict {
		t.Fatalf("wrong key = %d, want 409", code)
	}
	otherAttempt := strings.Replace(body, attempt.AttemptID, "att_other", 1)
	code, _ = apiDoWithStartKey(t, srv, attempt.Credential, path, otherAttempt, key)
	if code != http.StatusConflict {
		t.Fatalf("mismatched attempt identity = %d, want 409", code)
	}
	otherClaim := strings.Replace(body, attempt.ClaimID, "claim_other", 1)
	otherClaimKey := expectedAttemptCompletionKey(attempt.AttemptID, "claim_other")
	code, _ = apiDoWithStartKey(t, srv, attempt.Credential, path, otherClaim, otherClaimKey)
	if code != http.StatusConflict {
		t.Fatalf("mismatched claim identity = %d, want 409", code)
	}
	code, raw = apiDoWithStartKey(t, srv, attempt.Credential, path, body, "")
	if code != http.StatusBadRequest || !strings.Contains(raw, "Idempotency-Key") {
		t.Fatalf("missing key = %d: %s", code, raw)
	}
	record, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || record.Completion == nil || record.Completion.Result != "original" {
		t.Fatalf("rejected retries changed the recorded result: %+v, %v", record, err)
	}
}
