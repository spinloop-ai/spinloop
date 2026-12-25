package factory

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func setTestCompletionIdempotencyKey(req *http.Request, path, body string) {
	if !strings.HasSuffix(path, "/completion") {
		return
	}
	var payload struct {
		ClaimID string `json:"claimId"`
		Claim   string `json:"claim"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		return
	}
	claim := payload.ClaimID
	if claim == "" {
		claim = payload.Claim
	}
	attemptID := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/attempts/"), "/completion")
	if attemptID == "" || claim == "" {
		return
	}
	req.Header.Set("Idempotency-Key", expectedAttemptCompletionKey(attemptID, claim))
}

func apiDoWithStartKey(t *testing.T, srv *httptest.Server, token, path, body, key string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Idempotency-Key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(data)
}

func hostedRequestWithStartKey(t *testing.T, handler http.Handler, token, path, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Idempotency-Key", key)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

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

func (s *attemptHostedState) CompleteAttemptWithIdempotencyKey(ctx context.Context, id, credential string, completion AttemptCompletion, key string) (AttemptRecord, error) {
	return s.attempts.CompleteAttemptWithIdempotencyKey(ctx, id, credential, completion, key)
}

func (s *attemptHostedState) ValidateAttemptCredential(ctx context.Context, id, credential string) error {
	return s.attempts.ValidateAttemptCredential(ctx, id, credential)
}

func (s *attemptHostedState) StartAttempt(ctx context.Context, id, claimID, sessionID string) (AttemptStartResult, error) {
	return s.attempts.StartAttempt(ctx, id, claimID, sessionID)
}

func (s *attemptHostedState) StartAttemptWithIdempotencyKey(ctx context.Context, id, claimID, sessionID, key string) (AttemptStartResult, error) {
	return s.attempts.StartAttemptWithIdempotencyKey(ctx, id, claimID, sessionID, key)
}

func TestHostedAttemptRoutesRejectMissingCredentialBeforeStateInitialization(t *testing.T) {
	calls := 0
	handler := newLazyHostedHandler("operator-token", func(context.Context) (DurableState, error) {
		calls++
		return nil, errors.New("state must not be opened for a missing credential")
	}, nil)
	for _, action := range []string{"completion", "heartbeat", "start"} {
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

func TestHandlerAttemptStartIsSingleWinnerAndTerminalNoStart(t *testing.T) {
	wl, _, _ := testWorkList(t, itemsFile(itemSpec{id: "a", instr: "do", dir: "./a"}), nil)
	store := NewMemoryAttemptStore()
	wl.WithAttemptStore(store)
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_start"})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	srv := workListServer(t, wl, "operator-token")
	defer srv.Close()
	path := "/v1/attempts/" + attempt.AttemptID + "/start"
	body := `{"attemptId":"` + attempt.AttemptID + `","claim":"` + attempt.ClaimID + `","sessionId":"ses_start"}`
	code, raw := apiDoWithStartKey(t, srv, attempt.Credential, path, body, "delivery-single")
	if code != http.StatusAccepted || !strings.Contains(raw, `"started":true`) {
		t.Fatalf("first start = %d: %s", code, raw)
	}
	code, raw = apiDoWithStartKey(t, srv, attempt.Credential, path, body, "delivery-duplicate")
	if code != http.StatusAccepted || !strings.Contains(raw, `"started":false`) {
		t.Fatalf("duplicate start = %d: %s", code, raw)
	}
	code, _ = apiDoWithStartKey(t, srv, "wrong", path, body, "delivery-single")
	if code != http.StatusUnauthorized {
		t.Fatalf("wrong start credential = %d", code)
	}
	wrongClaim := strings.Replace(body, attempt.ClaimID, "wrong", 1)
	code, _ = apiDoWithStartKey(t, srv, attempt.Credential, path, wrongClaim, "delivery-single")
	if code != http.StatusConflict {
		t.Fatalf("wrong start claim = %d", code)
	}
	if _, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{ClaimID: attempt.ClaimID, Status: "done"}); err != nil {
		t.Fatal(err)
	}
	code, raw = apiDoWithStartKey(t, srv, attempt.Credential, path, body, "delivery-single")
	if code != http.StatusAccepted || !strings.Contains(raw, `"started":false`) || !strings.Contains(raw, `"status":"done"`) {
		t.Fatalf("terminal start = %d: %s", code, raw)
	}
}

func TestHandlerAttemptStartRequiresIdempotencyKey(t *testing.T) {
	wl, _, _ := testWorkList(t, itemsFile(itemSpec{id: "a", instr: "do", dir: "./a"}), nil)
	store := NewMemoryAttemptStore()
	wl.WithAttemptStore(store)
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_start_key_required"})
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
	srv := workListServer(t, wl, "operator-token")
	defer srv.Close()
	path := "/v1/attempts/" + attempt.AttemptID + "/start"
	body := `{"attemptId":"` + attempt.AttemptID + `","claim":"` + attempt.ClaimID + `","sessionId":"ses_start_key_required"}`
	code, raw := apiDo(t, srv, attempt.Credential, http.MethodPost, path, body)
	if code != http.StatusBadRequest || !strings.Contains(raw, "Idempotency-Key") {
		t.Fatalf("start without delivery key = %d: %s", code, raw)
	}
	record, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if record.Revision != before.Revision || record.ClaimExpiresAt != before.ClaimExpiresAt || normalizedAttemptExecutionState(record) != AttemptExecutionUnclaimed {
		t.Fatalf("missing-key request changed the attempt: before=%+v after=%+v", before, record)
	}
	code, raw = apiDoWithStartKey(t, srv, attempt.Credential, path, body, "delivery-after-rejection")
	if code != http.StatusAccepted || !strings.Contains(raw, `"started":true`) {
		t.Fatalf("keyed start after rejection = %d: %s", code, raw)
	}
}

func TestHandlerAttemptStartIdempotencyRecoversLostResponse(t *testing.T) {
	wl, _, _ := testWorkList(t, itemsFile(itemSpec{id: "a", instr: "do", dir: "./a"}), nil)
	store := NewMemoryAttemptStore()
	wl.WithAttemptStore(store)
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_start_retry"})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	srv := workListServer(t, wl, "operator-token")
	defer srv.Close()
	path := "/v1/attempts/" + attempt.AttemptID + "/start"
	body := `{"attemptId":"` + attempt.AttemptID + `","claim":"` + attempt.ClaimID + `","sessionId":"ses_start_retry"}`
	for _, key := range []string{"delivery-one", "delivery-one"} {
		code, raw := apiDoWithStartKey(t, srv, attempt.Credential, path, body, key)
		if code != http.StatusAccepted || !strings.Contains(raw, `"started":true`) {
			t.Fatalf("same-delivery start retry = %d: %s", code, raw)
		}
	}
	code, raw := apiDoWithStartKey(t, srv, attempt.Credential, path, body, "delivery-two")
	if code != http.StatusAccepted || !strings.Contains(raw, `"started":false`) {
		t.Fatalf("different-delivery duplicate = %d: %s", code, raw)
	}
	wrongSession := strings.Replace(body, "ses_start_retry", "ses_other", 1)
	code, _ = apiDoWithStartKey(t, srv, attempt.Credential, path, wrongSession, "delivery-one")
	if code != http.StatusConflict {
		t.Fatalf("same key with a different session = %d, want 409", code)
	}
}

func TestHostedHandlerAttemptStartIdempotencyRecoversLostResponse(t *testing.T) {
	attempts := NewMemoryAttemptStore()
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_hosted_start_retry"})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := attempts.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	state := &attemptHostedState{hostedStateFake: &hostedStateFake{}, attempts: attempts}
	handler := NewHostedHandler(state, "operator-token", nil)
	path := "/v1/attempts/" + attempt.AttemptID + "/start"
	body := `{"attemptId":"` + attempt.AttemptID + `","claim":"` + attempt.ClaimID + `","sessionId":"ses_hosted_start_retry"}`
	for _, key := range []string{"hosted-delivery", "hosted-delivery"} {
		rec := hostedRequestWithStartKey(t, handler, attempt.Credential, path, body, key)
		if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"started":true`) {
			t.Fatalf("hosted same-delivery retry = %d: %s", rec.Code, rec.Body.String())
		}
	}
	rec := hostedRequestWithStartKey(t, handler, attempt.Credential, path, body, "hosted-other")
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"started":false`) {
		t.Fatalf("hosted different-delivery duplicate = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHostedHandlerAttemptStartUsesDurableClaim(t *testing.T) {
	attempts := NewMemoryAttemptStore()
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_start"})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := attempts.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	state := &attemptHostedState{hostedStateFake: &hostedStateFake{}, attempts: attempts}
	handler := NewHostedHandler(state, "operator-token", nil)
	path := "/v1/attempts/" + attempt.AttemptID + "/start"
	body := `{"attemptId":"` + attempt.AttemptID + `","claim":"` + attempt.ClaimID + `","sessionId":"ses_start"}`
	rec := hostedRequestWithStartKey(t, handler, attempt.Credential, path, body, "hosted-start")
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"started":true`) {
		t.Fatalf("hosted start = %d: %s", rec.Code, rec.Body.String())
	}
	rec = hostedRequestWithStartKey(t, handler, attempt.Credential, path, body, "hosted-start-duplicate")
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"started":false`) {
		t.Fatalf("hosted duplicate start = %d: %s", rec.Code, rec.Body.String())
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
