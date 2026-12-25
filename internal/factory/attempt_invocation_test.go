package factory

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func TestAttemptAcceptanceRequiresInvokingState(t *testing.T) {
	store := NewMemoryAttemptStore()
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkAttemptAccepted(context.Background(), attempt.AttemptID, attempt.ClaimID); err == nil {
		t.Fatal("claimed attempt was accepted without an invocation")
	}
	if won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	if err := store.MarkAttemptAccepted(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkAttemptAccepted(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatalf("duplicate acceptance was not idempotent: %v", err)
	}
	if err := store.MarkAttemptAccepted(context.Background(), attempt.AttemptID, "att_wrong_claim"); err == nil {
		t.Fatal("acceptance with a different claim was accepted")
	}
}

func TestMemoryAttemptInvocationAndExecutionClaimsAreSingleWinner(t *testing.T) {
	store := NewMemoryAttemptStore()
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_claim"})
	if err != nil {
		t.Fatal(err)
	}
	const callers = 8
	var wg sync.WaitGroup
	winners := make(chan bool, callers)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID)
			if err != nil {
				t.Errorf("TryMarkAttemptInvoking: %v", err)
				return
			}
			winners <- won
		}()
	}
	wg.Wait()
	close(winners)
	wonCount := 0
	for won := range winners {
		if won {
			wonCount++
		}
	}
	if wonCount != 1 {
		t.Fatalf("invocation winners = %d, want 1", wonCount)
	}
	first, err := store.StartAttempt(context.Background(), attempt.AttemptID, attempt.ClaimID, attempt.SessionID)
	if err != nil || !first.Started {
		t.Fatalf("first execution claim = %+v, %v", first, err)
	}
	before, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := store.StartAttempt(context.Background(), attempt.AttemptID, attempt.ClaimID, attempt.SessionID)
	if err != nil || duplicate.Started {
		t.Fatalf("duplicate execution claim = %+v, %v", duplicate, err)
	}
	after, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Revision != before.Revision || after.ClaimExpiresAt != before.ClaimExpiresAt {
		t.Fatalf("duplicate renewed the claim: before=%+v after=%+v", before, after)
	}
	if _, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{ClaimID: attempt.ClaimID, Status: "done"}); err != nil {
		t.Fatal(err)
	}
	terminal, err := store.StartAttempt(context.Background(), attempt.AttemptID, attempt.ClaimID, attempt.SessionID)
	if err != nil || terminal.Started || terminal.Record.Status != AttemptStatusDone {
		t.Fatalf("terminal execution claim = %+v, %v", terminal, err)
	}
}

func TestDynamoAttemptExpiryFenceSupportsLegacyDocumentLease(t *testing.T) {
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
	delete(row, "claimExpiresAt")
	if err := tbl.put(context.Background(), "ns", dynamoRowAttempt+attempt.AttemptID, row); err != nil {
		t.Fatal(err)
	}
	store.now = func() time.Time { return time.Date(2026, 1, 2, 3, 10, 0, 0, time.UTC) }
	if err := store.FailExpiredAttempt(context.Background(), attempt.AttemptID, attempt.ClaimID, context.DeadlineExceeded); err != nil {
		t.Fatalf("legacy expiry fence: %v", err)
	}
	record, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || record.Status != AttemptStatusFailed {
		t.Fatalf("legacy attempt = %+v, %v", record, err)
	}
}

func TestDynamoAttemptHeartbeatAndAcceptanceHonorFences(t *testing.T) {
	for _, fence := range []string{"abort", "ownership"} {
		for _, action := range []string{"heartbeat", "accept"} {
			t.Run(fence+"/"+action, func(t *testing.T) {
				item := Item{ID: "a", Instructions: "do", Dir: "./a"}
				tbl, store := newAttemptTestStore(t, item, nil)
				attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_fenced_heartbeat"})
				if err != nil {
					t.Fatal(err)
				}
				if won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
					t.Fatalf("invocation claim = %v, %v", won, err)
				}
				before, err := store.GetAttempt(context.Background(), attempt.AttemptID)
				if err != nil {
					t.Fatal(err)
				}
				if fence == "abort" {
					if err := tbl.put(context.Background(), "ns", dynamoRowAbort+item.ID, map[string]types.AttributeValue{
						"id": sAttr(item.ID), "requestedAt": sAttr("2026-01-02T03:04:05Z"),
						"targetAttemptId": sAttr(attempt.AttemptID), "claimId": sAttr(attempt.ClaimID),
					}); err != nil {
						t.Fatal(err)
					}
				} else {
					row, found, err := tbl.get(context.Background(), "ns", dynamoRowState+item.ID)
					if err != nil || !found {
						t.Fatalf("state row = %v, %v", found, err)
					}
					var state ItemState
					if err := json.Unmarshal([]byte(attrStr(row, "doc")), &state); err != nil {
						t.Fatal(err)
					}
					state.AttemptID = "att_newer"
					state.ClaimID = "claim_newer"
					doc, err := json.Marshal(state)
					if err != nil {
						t.Fatal(err)
					}
					row["doc"] = sAttr(string(doc))
					delete(row, "attemptId")
					if err := tbl.put(context.Background(), "ns", dynamoRowState+item.ID, row); err != nil {
						t.Fatal(err)
					}
				}
				if action == "heartbeat" {
					err = store.HeartbeatAttempt(context.Background(), attempt.AttemptID, attempt.ClaimID, attempt.Credential)
				} else {
					err = store.MarkAttemptAccepted(context.Background(), attempt.AttemptID, attempt.ClaimID)
				}
				if err == nil {
					t.Fatal("heartbeat or acceptance bypassed its fence")
				}
				after, getErr := store.GetAttempt(context.Background(), attempt.AttemptID)
				if getErr != nil || after.Revision != before.Revision || after.ClaimExpiresAt != before.ClaimExpiresAt {
					t.Fatalf("fenced transition renewed the claim: before=%+v after=%+v err=%v", before, after, getErr)
				}
			})
		}
	}
}

type attemptStartReplayStore interface {
	AttemptStore
	AttemptInvocationStore
	StartAttemptWithIdempotencyKey(context.Context, string, string, string, string) (AttemptStartResult, error)
}

func checkAttemptStartReplayDoesNotRenew(t *testing.T, store attemptStartReplayStore, now *time.Time) {
	t.Helper()
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_replay"})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	first, err := store.StartAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.ClaimID, attempt.SessionID, "delivery-one")
	if err != nil || !first.Started {
		t.Fatalf("first start = %+v, %v", first, err)
	}
	before, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := store.StartAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.ClaimID, attempt.SessionID, "delivery-two")
	if err != nil || duplicate.Started {
		t.Fatalf("different delivery = %+v, %v", duplicate, err)
	}
	afterDuplicate, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if afterDuplicate.Revision != before.Revision || afterDuplicate.ClaimExpiresAt != before.ClaimExpiresAt {
		t.Fatalf("different delivery renewed the claim: before=%+v after=%+v", before, afterDuplicate)
	}
	*now = now.Add(time.Minute)
	replay, err := store.StartAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.ClaimID, attempt.SessionID, "delivery-one")
	if err != nil || !replay.Started {
		t.Fatalf("same delivery replay = %+v, %v", replay, err)
	}
	afterReplay, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if afterReplay.Revision != before.Revision || afterReplay.ClaimExpiresAt != before.ClaimExpiresAt || afterReplay.UpdatedAt != before.UpdatedAt {
		t.Fatalf("same delivery replay renewed the claim: before=%+v after=%+v", before, afterReplay)
	}
}

func TestAttemptStartSameKeyReplayDoesNotRenew(t *testing.T) {
	t.Run("memory", func(t *testing.T) {
		now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		store := NewMemoryAttemptStore()
		store.now = func() time.Time { return now }
		checkAttemptStartReplayDoesNotRenew(t, store, &now)
	})
	t.Run("dynamo", func(t *testing.T) {
		_, store := newAttemptTestStore(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
		now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		store.now = func() time.Time { return now }
		checkAttemptStartReplayDoesNotRenew(t, store, &now)
	})
}

func TestDynamoAttemptStartIdempotencyAndDeliveryFencing(t *testing.T) {
	_, store := newAttemptTestStore(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: Item{ID: "a", Instructions: "do", Dir: "./a"}, Launch: Item{ID: "a", Instructions: "do", Dir: "./a"}, SessionID: "ses_idempotent"})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	first, err := store.StartAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.ClaimID, attempt.SessionID, "delivery-one")
	if err != nil || !first.Started {
		t.Fatalf("first idempotent start = %+v, %v", first, err)
	}
	replay, err := store.StartAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.ClaimID, attempt.SessionID, "delivery-one")
	if err != nil || !replay.Started {
		t.Fatalf("same-delivery replay = %+v, %v", replay, err)
	}
	duplicate, err := store.StartAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.ClaimID, attempt.SessionID, "delivery-two")
	if err != nil || duplicate.Started {
		t.Fatalf("different-delivery duplicate = %+v, %v", duplicate, err)
	}
	record, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || record.StartKey != "delivery-one" {
		t.Fatalf("persisted start key = %+v, %v", record, err)
	}
	if _, err := store.StartAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.ClaimID, "ses_wrong", "delivery-one"); err == nil {
		t.Fatal("an idempotency key bypassed session identity")
	}
}

func TestDynamoAttemptStartDifferentDeliveriesHaveOneWinner(t *testing.T) {
	_, store := newAttemptTestStore(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_concurrent_start"})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	const callers = 8
	results := make(chan AttemptStartResult, callers)
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		go func(i int) {
			result, err := store.StartAttemptWithIdempotencyKey(context.Background(), attempt.AttemptID, attempt.ClaimID, attempt.SessionID, fmt.Sprintf("delivery-%d", i))
			if err != nil {
				errs <- err
				return
			}
			results <- result
		}(i)
	}
	winners := 0
	for i := 0; i < callers; i++ {
		select {
		case err := <-errs:
			t.Fatalf("concurrent start: %v", err)
		case result := <-results:
			if result.Started {
				winners++
			}
		}
	}
	if winners != 1 {
		t.Fatalf("execution winners = %d, want 1", winners)
	}
}

func TestDynamoAttemptInvocationAndExecutionClaimsAreSingleWinner(t *testing.T) {
	_, store := newAttemptTestStore(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: Item{ID: "a", Instructions: "do", Dir: "./a"}, Launch: Item{ID: "a", Instructions: "do", Dir: "./a"}, SessionID: "ses_claim"})
	if err != nil {
		t.Fatal(err)
	}
	won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID)
	if err != nil || !won {
		t.Fatalf("first invocation claim = %v, %v", won, err)
	}
	won, err = store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID)
	if err != nil || won {
		t.Fatalf("second invocation claim = %v, %v", won, err)
	}
	started, err := store.StartAttempt(context.Background(), attempt.AttemptID, attempt.ClaimID, attempt.SessionID)
	if err != nil || !started.Started {
		t.Fatalf("execution claim = %+v, %v", started, err)
	}
	duplicate, err := store.StartAttempt(context.Background(), attempt.AttemptID, attempt.ClaimID, attempt.SessionID)
	if err != nil || duplicate.Started {
		t.Fatalf("duplicate execution claim = %+v, %v", duplicate, err)
	}
}
