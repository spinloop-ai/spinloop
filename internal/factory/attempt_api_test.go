package factory

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestHandlerAttemptCompletionAuthenticationAndIdempotency(t *testing.T) {
	wl, _, _ := testWorkList(t, itemsFile(itemSpec{id: "a", instr: "do", dir: "./a"}), nil)
	store := NewMemoryAttemptStore()
	wl.WithAttemptStore(store)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{
		Item: Item{ID: "a", Instructions: "do", Dir: "./a"}, Launch: Item{ID: "a", Instructions: "do", Dir: "./a"},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := workListServer(t, wl, "operator-token")
	defer srv.Close()
	path := "/v1/attempts/" + attempt.AttemptID + "/completion"
	body := `{"attemptId":"` + attempt.AttemptID + `","claim":"` + attempt.ClaimID + `","status":"succeeded","result":"answer","logLocation":"s3://logs/a.log"}`

	code, raw := apiDo(t, srv, attempt.Credential, http.MethodPost, path, body)
	if code != http.StatusAccepted {
		t.Fatalf("valid completion = %d: %s", code, raw)
	}
	code, raw = apiDo(t, srv, attempt.Credential, http.MethodPost, path, body)
	if code != http.StatusAccepted {
		t.Fatalf("duplicate completion = %d: %s", code, raw)
	}
	code, _ = apiDo(t, srv, "wrong", http.MethodPost, path, body)
	if code != http.StatusUnauthorized {
		t.Fatalf("wrong credential = %d, want 401", code)
	}
	code, _ = apiDo(t, srv, "", http.MethodPost, path, body)
	if code != http.StatusUnauthorized {
		t.Fatalf("missing credential = %d, want 401", code)
	}
	code, _ = apiDo(t, srv, attempt.Credential, http.MethodPost, "/v1/attempts/att_unknown/completion", body)
	if code != http.StatusNotFound {
		t.Fatalf("unknown attempt = %d, want 404", code)
	}
	stale := strings.Replace(body, attempt.ClaimID, "att_stale", 1)
	code, _ = apiDo(t, srv, attempt.Credential, http.MethodPost, path, stale)
	if code != http.StatusConflict {
		t.Fatalf("stale claim = %d, want 409", code)
	}
}

func TestHandlerAttemptHeartbeatExtendsLeaseWithAttemptCredential(t *testing.T) {
	wl, _, _ := testWorkList(t, itemsFile(itemSpec{id: "a", instr: "do", dir: "./a"}), nil)
	store := NewMemoryAttemptStore()
	wl.WithAttemptStore(store)
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{
		Item: Item{ID: "a", Instructions: "do", Dir: "./a"}, Launch: Item{ID: "a", Instructions: "do", Dir: "./a"},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := workListServer(t, wl, "operator-token")
	defer srv.Close()
	path := "/v1/attempts/" + attempt.AttemptID + "/heartbeat"
	heartbeatBody := `{"attemptId":"` + attempt.AttemptID + `","claim":"` + attempt.ClaimID + `"}`
	code, raw := apiDo(t, srv, attempt.Credential, http.MethodPost, path, heartbeatBody)
	if code != http.StatusAccepted {
		t.Fatalf("heartbeat = %d: %s", code, raw)
	}
	code, _ = apiDo(t, srv, "wrong", http.MethodPost, path, heartbeatBody)
	if code != http.StatusUnauthorized {
		t.Fatalf("wrong heartbeat credential = %d", code)
	}
	code, _ = apiDo(t, srv, attempt.Credential, http.MethodPost, path, `{"claim":"wrong"}`)
	if code != http.StatusConflict {
		t.Fatalf("wrong heartbeat claim = %d", code)
	}
	attempt.ClaimExpiresAt = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	store.mu.Lock()
	store.records[attempt.AttemptID] = attempt.AttemptRecord
	store.mu.Unlock()
	code, _ = apiDo(t, srv, attempt.Credential, http.MethodPost, path, heartbeatBody)
	if code != http.StatusConflict {
		t.Fatalf("expired heartbeat = %d", code)
	}
	code, _ = apiDo(t, srv, attempt.Credential, http.MethodPost, "/v1/attempts/att_unknown/heartbeat", `{"claim":"claim"}`)
	if code != http.StatusNotFound {
		t.Fatalf("unknown heartbeat = %d", code)
	}
}

type attemptHostedState struct {
	*hostedStateFake
	attempts *MemoryAttemptStore
}

func (s *attemptHostedState) CompleteAttempt(ctx context.Context, id, credential string, completion AttemptCompletion) (AttemptRecord, error) {
	return s.attempts.CompleteAttempt(ctx, id, credential, completion)
}

func (s *attemptHostedState) ValidateAttemptCredential(ctx context.Context, id, credential string) error {
	return s.attempts.ValidateAttemptCredential(ctx, id, credential)
}

func TestHostedAttemptRoutesRejectMissingCredentialBeforeStateInitialization(t *testing.T) {
	calls := 0
	handler := newLazyHostedHandler("operator-token", func(context.Context) (DurableState, error) {
		calls++
		return nil, errors.New("state must not be opened for a missing credential")
	}, nil)
	for _, action := range []string{"completion", "heartbeat"} {
		path := "/v1/attempts/att_test/" + action
		rec := hostedRequest(t, handler, "", http.MethodPost, path, `{}`)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("missing credential for %s = %d, want 401: %s", action, rec.Code, rec.Body.String())
		}
	}
	if calls != 0 {
		t.Fatalf("state factory called %d times for unauthenticated requests", calls)
	}
}

func TestHostedHandlerAttemptCompletionUsesAttemptCredential(t *testing.T) {
	attempts := NewMemoryAttemptStore()
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: Item{ID: "a", Instructions: "do", Dir: "./a"}, Launch: Item{ID: "a", Instructions: "do", Dir: "./a"},
	})
	if err != nil {
		t.Fatal(err)
	}
	state := &attemptHostedState{hostedStateFake: &hostedStateFake{}, attempts: attempts}
	handler := NewHostedHandler(state, "operator-token", nil)
	path := "/v1/attempts/" + attempt.AttemptID + "/completion"
	body := `{"claim":"` + attempt.ClaimID + `","status":"done"}`
	rec := hostedRequest(t, handler, attempt.Credential, http.MethodPost, path, body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("hosted completion = %d: %s", rec.Code, rec.Body.String())
	}
	rec = hostedRequest(t, handler, "operator-token", http.MethodPost, path, body)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("operator token bypassed attempt credential: %d", rec.Code)
	}
}
