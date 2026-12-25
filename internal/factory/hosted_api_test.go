package factory

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type hostedStateFake struct {
	views     []ItemView
	log       string
	ok        bool
	calls     []string
	removeErr error
}

func (f *hostedStateFake) List(context.Context) ([]ItemView, error) {
	f.calls = append(f.calls, "list")
	return f.views, nil
}
func (f *hostedStateFake) Log(_ context.Context, id string) (string, bool, error) {
	f.calls = append(f.calls, "log:"+id)
	return f.log, f.ok, nil
}
func (f *hostedStateFake) Add(_ context.Context, item Item) error {
	f.calls = append(f.calls, "add:"+item.ID)
	return nil
}
func (f *hostedStateFake) Remove(_ context.Context, id string) error {
	f.calls = append(f.calls, "remove:"+id)
	return f.removeErr
}
func (f *hostedStateFake) Abort(_ context.Context, id string) error {
	f.calls = append(f.calls, "abort:"+id)
	return nil
}
func (f *hostedStateFake) Retry(_ context.Context, id string) error {
	f.calls = append(f.calls, "retry:"+id)
	return nil
}
func (f *hostedStateFake) SetPriority(_ context.Context, id string, priority int) error {
	f.calls = append(f.calls, "priority:"+id)
	return nil
}

func hostedRequest(t *testing.T, handler http.Handler, token, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	setTestCompletionIdempotencyKey(req, path, body)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestHostedHandler_AuthenticationAndApprovedSurface(t *testing.T) {
	state := &hostedStateFake{
		views: []ItemView{{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m", State: StateBacklog}},
		log:   "kept output", ok: true,
	}
	handler := NewHostedHandler(state, "secret", nil)

	for _, path := range []string{"/health", "/v1/items", "/v1/items/a/log", "/v1/items/a"} {
		rec := hostedRequest(t, handler, "", http.MethodGet, path, "")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("unauthenticated %s returned %d, want 401", path, rec.Code)
		}
	}
	rec := hostedRequest(t, handler, "wrong", http.MethodGet, "/health", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong bearer returned %d, want 401", rec.Code)
	}

	rec = hostedRequest(t, handler, "secret", http.MethodGet, "/health", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("health returned %d: %s", rec.Code, rec.Body.String())
	}
	rec = hostedRequest(t, handler, "secret", http.MethodGet, "/v1/items", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"a"`) {
		t.Fatalf("durable list returned %d: %s", rec.Code, rec.Body.String())
	}
	rec = hostedRequest(t, handler, "secret", http.MethodGet, "/v1/items/a/log", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "kept output") {
		t.Fatalf("durable log returned %d: %s", rec.Code, rec.Body.String())
	}

	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodPost, "/v1/items", `{"id":"b","instructions":"do","dir":"./b","model":"org/m"}`},
		{http.MethodPost, "/v1/items/a/abort", ""},
		{http.MethodPost, "/v1/items/a/retry", ""},
		{http.MethodPost, "/v1/items/a/priority", `{"priority":4}`},
		{http.MethodDelete, "/v1/items/a", ""},
	} {
		rec = hostedRequest(t, handler, "secret", tc.method, tc.path, tc.body)
		if rec.Code != http.StatusAccepted {
			t.Errorf("%s %s returned %d, want 202: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// An unserved method still names the complete hosted surface.
	rec = hostedRequest(t, handler, "secret", http.MethodDelete, "/v1/items/a/log", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("hosted DELETE log returned %d, want 404", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "DELETE") || !strings.Contains(rec.Body.String(), "/v1/items/{id}") {
		t.Fatalf("hosted 404 does not name the surface: %s", rec.Body.String())
	}
}

func TestHostedHandler_RemoveRefusalsKeepTheAPIStatus(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want int
		text string
	}{
		{name: "missing", err: &errMissing{msg: `the durable backlog carries no item with id "missing"`}, want: http.StatusNotFound, text: "missing"},
		{name: "running", err: &errConflict{msg: `item "busy" is running: abort it first, then remove it`}, want: http.StatusConflict, text: "abort it first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := &hostedStateFake{removeErr: tc.err}
			handler := NewHostedHandler(state, "secret", nil)
			id := "missing"
			if tc.name == "running" {
				id = "busy"
			}
			rec := hostedRequest(t, handler, "secret", http.MethodDelete, "/v1/items/"+id, "")
			if rec.Code != tc.want || !strings.Contains(rec.Body.String(), tc.text) {
				t.Fatalf("hosted DELETE = %d %s, want %d naming %q", rec.Code, rec.Body.String(), tc.want, tc.text)
			}
			if len(state.calls) != 1 || state.calls[0] != "remove:"+id {
				t.Fatalf("remove calls = %+v", state.calls)
			}
		})
	}
}

func TestHostedHandler_EmptyTokenNeverBypassesAuthentication(t *testing.T) {
	state := &hostedStateFake{}
	handler := NewHostedHandler(state, "", nil)
	for _, path := range []string{"/health", "/v1/items", "/not-served"} {
		rec := hostedRequest(t, handler, "", http.MethodGet, path, "")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("tokenless hosted %s returned %d, want 401", path, rec.Code)
		}
	}
	if len(state.calls) != 0 {
		t.Fatal("an unauthenticated request reached durable state")
	}
}

func TestHostedHandler_EmptyTokenRejectsAttemptRoutesBeforeTransition(t *testing.T) {
	attempts := NewMemoryAttemptStore()
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_empty_token"})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := attempts.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	state := &attemptHostedState{hostedStateFake: &hostedStateFake{}, attempts: attempts}
	handler := NewHostedHandler(state, "", nil)
	for _, tc := range []struct{ action, body string }{
		{"completion", `{"claim":"` + attempt.ClaimID + `","status":"done"}`},
		{"heartbeat", `{"claim":"` + attempt.ClaimID + `"}`},
		{"start", `{"attemptId":"` + attempt.AttemptID + `","claim":"` + attempt.ClaimID + `","sessionId":"ses_empty_token"}`},
	} {
		rec := hostedRequest(t, handler, attempt.Credential, http.MethodPost, "/v1/attempts/"+attempt.AttemptID+"/"+tc.action, tc.body)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("empty operator token for %s = %d, want 401: %s", tc.action, rec.Code, rec.Body.String())
		}
	}
	record, err := attempts.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != AttemptStatusActive || normalizedAttemptExecutionState(record) != AttemptExecutionUnclaimed {
		t.Fatalf("empty token changed the attempt: %+v", record)
	}
}

type recordingAttemptHostedState struct {
	*attemptHostedState
	completions int
}

func (s *recordingAttemptHostedState) CompleteAttempt(ctx context.Context, id, credential string, completion AttemptCompletion) (AttemptRecord, error) {
	s.completions++
	return s.attemptHostedState.CompleteAttempt(ctx, id, credential, completion)
}

func (s *recordingAttemptHostedState) CompleteAttemptWithIdempotencyKey(ctx context.Context, id, credential string, completion AttemptCompletion, key string) (AttemptRecord, error) {
	s.completions++
	return s.attemptHostedState.CompleteAttemptWithIdempotencyKey(ctx, id, credential, completion, key)
}

func TestHostedAttemptCompletionUsesMutationStateOnFirstRequest(t *testing.T) {
	attempts := NewMemoryAttemptStore()
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	base := &attemptHostedState{hostedStateFake: &hostedStateFake{}, attempts: attempts}
	readOnly := &recordingAttemptHostedState{attemptHostedState: base}
	mutation := &recordingAttemptHostedState{attemptHostedState: base}
	handler := newLazyHostedHandler("operator-token", func(context.Context) (DurableState, error) {
		return mutation, nil
	}, nil).withAttemptStateFactory(func(context.Context) (DurableState, error) {
		return readOnly, nil
	})
	body := `{"claim":"` + attempt.ClaimID + `","status":"done","logLocation":"s3://logs/final.json"}`
	rec := hostedRequest(t, handler, attempt.Credential, http.MethodPost, "/v1/attempts/"+attempt.AttemptID+"/completion", body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("first hosted completion = %d: %s", rec.Code, rec.Body.String())
	}
	if mutation.completions != 1 || readOnly.completions != 0 {
		t.Fatalf("completion state calls: mutation=%d read-only=%d", mutation.completions, readOnly.completions)
	}
}

func TestHostedHandler_HealthAndNotFoundDoNotRequireState(t *testing.T) {
	handler := NewHostedHandler(nil, "secret", nil)
	if rec := hostedRequest(t, handler, "secret", http.MethodGet, "/health", ""); rec.Code != http.StatusOK {
		t.Fatalf("health with no state returned %d, want 200", rec.Code)
	}
	if rec := hostedRequest(t, handler, "secret", http.MethodGet, "/not-served", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown path with no state returned %d, want 404", rec.Code)
	}
	if rec := hostedRequest(t, handler, "secret", http.MethodGet, "/v1/items", ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("list with no state returned %d, want 500", rec.Code)
	}
}

func TestHostedHandler_RequestValidation(t *testing.T) {
	state := &hostedStateFake{}
	handler := NewHostedHandler(state, "secret", nil)
	for _, tc := range []struct{ path, body string }{
		{"/v1/items", `not json`},
		{"/v1/items", `{"id":"a","workflow":"design","dir":"./a"}`},
		{"/v1/items/a/priority", `{"id":"a"}`},
	} {
		rec := hostedRequest(t, handler, "secret", http.MethodPost, tc.path, tc.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST %s with %q returned %d, want 400", tc.path, tc.body, rec.Code)
		}
	}
	var body map[string]any
	rec := hostedRequest(t, handler, "secret", http.MethodPost, "/v1/items", `{"id":"b","instructions":"do","dir":"./b","model":"org/m"}`)
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["id"] != "b" {
		t.Fatalf("accepted add did not retain the work API response shape: %v %s", err, rec.Body.String())
	}
}

func TestHostedHandler_LazyStateRetriesAfterFailure(t *testing.T) {
	calls := 0
	state := &hostedStateFake{}
	handler := newLazyHostedHandler("secret", func(context.Context) (DurableState, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("transient state failure")
		}
		return state, nil
	}, nil)
	if rec := hostedRequest(t, handler, "", http.MethodGet, "/v1/items", ""); rec.Code != http.StatusUnauthorized || calls != 0 {
		t.Fatalf("unauthenticated request initialised state: status=%d calls=%d", rec.Code, calls)
	}
	if rec := hostedRequest(t, handler, "secret", http.MethodGet, "/v1/items", ""); rec.Code != http.StatusInternalServerError || calls != 1 {
		t.Fatalf("first state failure was not returned: status=%d calls=%d", rec.Code, calls)
	}
	if rec := hostedRequest(t, handler, "secret", http.MethodGet, "/v1/items", ""); rec.Code != http.StatusOK || calls != 2 {
		t.Fatalf("lazy state did not retry: status=%d calls=%d", rec.Code, calls)
	}
}

func TestHostedHandler_LazyStateInitialisesOnceConcurrently(t *testing.T) {
	const callers = 8
	state := &hostedStateFake{}
	calls := 0
	started := make(chan struct{})
	release := make(chan struct{})
	handler := newLazyHostedHandler("secret", func(context.Context) (DurableState, error) {
		calls++
		close(started)
		<-release
		return state, nil
	}, nil)

	var ready sync.WaitGroup
	ready.Add(callers)
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		go func() {
			ready.Done()
			_, err := handler.stateForRequest(context.Background())
			errs <- err
		}()
	}
	ready.Wait()
	<-started
	close(release)
	for i := 0; i < callers; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("state factory called %d times, want one", calls)
	}
}
