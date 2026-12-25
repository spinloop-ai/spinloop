package factory

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// attemptIDFromCompletionPath recognizes exactly
// POST /v1/attempts/{attemptID}/completion. The method is checked by the
// caller so a GET or another action remains an ordinary unknown route.
func attemptIDFromActionPath(path, action string) string {
	rest, found := strings.CutPrefix(path, "/v1/attempts/")
	if !found {
		return ""
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] != action {
		return ""
	}
	return parts[0]
}

func attemptIDFromCompletionPath(path string) string {
	return attemptIDFromActionPath(path, "completion")
}

func attemptIDFromHeartbeatPath(path string) string {
	return attemptIDFromActionPath(path, "heartbeat")
}

func attemptIDFromStartPath(path string) string {
	return attemptIDFromActionPath(path, "start")
}

func bearerCredential(r *http.Request) string {
	const prefix = "Bearer "
	authorization := r.Header.Get("Authorization")
	if !strings.HasPrefix(authorization, prefix) {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(authorization, prefix))
}

func attemptCompletionHandler(store AttemptCompletionStore, attemptID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var completion AttemptCompletion
		data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			writeError(w, statusBadRequest, fmt.Errorf("reading the attempt completion: %v", err))
			return
		}
		if err := json.Unmarshal(data, &completion); err != nil {
			writeError(w, statusBadRequest, fmt.Errorf("the attempt completion is not JSON: %v", err))
			return
		}
		normalized, err := completion.normalized()
		if err != nil {
			writeError(w, statusBadRequest, err)
			return
		}
		if normalized.AttemptID != "" && normalized.AttemptID != attemptID {
			writeError(w, statusConflict, fmt.Errorf("the completion attempt identity does not match the path"))
			return
		}
		key := r.Header.Get("Idempotency-Key")
		if key == "" {
			writeError(w, statusBadRequest, fmt.Errorf("the attempt completion requires a nonempty Idempotency-Key header"))
			return
		}
		expectedKey := expectedAttemptCompletionKey(attemptID, normalized.ClaimID)
		if key != expectedKey {
			writeError(w, statusConflict, fmt.Errorf("the completion idempotency key does not match the attempt and claim"))
			return
		}
		keyed, ok := store.(AttemptCompletionIdempotencyStore)
		if !ok {
			writeError(w, statusInternalServerError, fmt.Errorf("the factory does not support idempotent attempt completion retries"))
			return
		}
		record, err := keyed.CompleteAttemptWithIdempotencyKey(r.Context(), attemptID, bearerCredential(r), normalized, key)
		if err != nil {
			writeError(w, apiStatus(err), err)
			return
		}
		response := map[string]any{
			"ok": true, "attemptId": record.AttemptID, "status": record.Status,
		}
		if record.Completion != nil {
			// A retry returns the recorded outcome, not a newly computed or
			// caller-supplied substitute.
			response["result"] = record.Completion.Result
		}
		writeJSON(w, http.StatusAccepted, response)
	}
}

func authenticateAttemptCompletion(store AttemptCredentialStore, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		attemptID := attemptIDFromCompletionPath(r.URL.Path)
		if attemptID == "" {
			attemptID = attemptIDFromHeartbeatPath(r.URL.Path)
		}
		if attemptID == "" {
			attemptID = attemptIDFromStartPath(r.URL.Path)
		}
		credential := bearerCredential(r)
		if attemptID == "" || credential == "" {
			writeError(w, http.StatusUnauthorized, fmt.Errorf("missing attempt-scoped credential"))
			return
		}
		if err := store.ValidateAttemptCredential(r.Context(), attemptID, credential); err != nil {
			writeError(w, apiStatus(err), err)
			return
		}
		next(w, r)
	}
}

func (h *Handler) attemptStore() AttemptCompletionStore {
	if h.wl == nil || h.wl.attempts == nil {
		return nil
	}
	store, _ := h.wl.attempts.(AttemptCompletionStore)
	return store
}

func (h *Handler) attemptCredentialStore() AttemptCredentialStore {
	if h.wl == nil || h.wl.attempts == nil {
		return nil
	}
	store, _ := h.wl.attempts.(AttemptCredentialStore)
	return store
}

func (h *Handler) attemptStartStore() AttemptStartStore {
	if h.wl == nil || h.wl.attempts == nil {
		return nil
	}
	store, _ := h.wl.attempts.(AttemptStartStore)
	return store
}

func (h *Handler) handleAttemptCompletion(attemptID string) http.HandlerFunc {
	store := h.attemptStore()
	if store == nil {
		return func(w http.ResponseWriter, _ *http.Request) {
			writeError(w, statusNotFound, fmt.Errorf("the factory does not carry asynchronous attempts"))
		}
	}
	return attemptCompletionHandler(store, attemptID)
}

func (h *Handler) authenticateAttemptCompletion(next http.HandlerFunc) http.HandlerFunc {
	store := h.attemptCredentialStore()
	if store == nil {
		return func(w http.ResponseWriter, _ *http.Request) {
			writeError(w, statusNotFound, fmt.Errorf("the factory does not carry asynchronous attempts"))
		}
	}
	return authenticateAttemptCompletion(store, next)
}

func attemptHeartbeatHandler(store AttemptHeartbeatStore, attemptID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			AttemptID string `json:"attemptId"`
			Claim     string `json:"claim"`
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			writeError(w, statusBadRequest, fmt.Errorf("reading the attempt heartbeat: %v", err))
			return
		}
		if err := json.Unmarshal(data, &body); err != nil {
			writeError(w, statusBadRequest, fmt.Errorf("the attempt heartbeat is not JSON: %v", err))
			return
		}
		if body.AttemptID != "" && body.AttemptID != attemptID || body.Claim == "" {
			writeError(w, statusBadRequest, fmt.Errorf("the heartbeat identity does not match the attempt"))
			return
		}
		if err := store.HeartbeatAttempt(r.Context(), attemptID, body.Claim, bearerCredential(r)); err != nil {
			writeError(w, apiStatus(err), err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "attemptId": attemptID})
	}
}

func (h *Handler) attemptHeartbeatStore() AttemptHeartbeatStore {
	if h.wl == nil || h.wl.attempts == nil {
		return nil
	}
	store, _ := h.wl.attempts.(AttemptHeartbeatStore)
	return store
}

func (h *Handler) handleAttemptHeartbeat(attemptID string) http.HandlerFunc {
	store := h.attemptHeartbeatStore()
	if store == nil {
		return func(w http.ResponseWriter, _ *http.Request) {
			writeError(w, statusNotFound, fmt.Errorf("the factory does not carry asynchronous attempts"))
		}
	}
	return attemptHeartbeatHandler(store, attemptID)
}

func attemptStartHandler(store AttemptStartStore, attemptID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			AttemptID string `json:"attemptId"`
			Claim     string `json:"claim"`
			SessionID string `json:"sessionId"`
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			writeError(w, statusBadRequest, fmt.Errorf("reading the attempt start: %v", err))
			return
		}
		if err := json.Unmarshal(data, &body); err != nil {
			writeError(w, statusBadRequest, fmt.Errorf("the attempt start is not JSON: %v", err))
			return
		}
		if body.AttemptID != attemptID {
			writeError(w, statusConflict, fmt.Errorf("the start attempt identity does not match the path"))
			return
		}
		if body.Claim == "" || body.SessionID == "" {
			writeError(w, statusBadRequest, fmt.Errorf("the start identity requires attempt, claim and session"))
			return
		}
		var result AttemptStartResult
		key := r.Header.Get("Idempotency-Key")
		if key == "" {
			writeError(w, statusBadRequest, fmt.Errorf("the attempt start requires a nonempty Idempotency-Key header"))
			return
		}
		if len(key) > 256 {
			writeError(w, statusBadRequest, fmt.Errorf("the attempt start idempotency key is too long"))
			return
		}
		idempotent, ok := store.(AttemptStartIdempotencyStore)
		if !ok {
			writeError(w, statusInternalServerError, fmt.Errorf("the factory does not support idempotent attempt start retries"))
			return
		}
		result, err = idempotent.StartAttemptWithIdempotencyKey(r.Context(), attemptID, body.Claim, body.SessionID, key)
		if err != nil {
			writeError(w, apiStatus(err), err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"started": result.Started, "duplicate": !result.Started,
			"attemptId": result.Record.AttemptID, "status": result.Record.Status,
			"executionState":    normalizedAttemptExecutionState(result.Record),
			"workspaceLocation": result.Record.State.WorkspaceLocation,
			"workspacePointer":  result.Record.State.WorkspacePointer,
		})
	}
}

func (h *Handler) handleAttemptStart(attemptID string) http.HandlerFunc {
	store := h.attemptStartStore()
	if store == nil {
		return func(w http.ResponseWriter, _ *http.Request) {
			writeError(w, statusNotFound, fmt.Errorf("the factory does not carry asynchronous attempts"))
		}
	}
	return attemptStartHandler(store, attemptID)
}

func (h *HostedHandler) attemptStoreForRequest(r *http.Request) (AttemptCompletionStore, error) {
	state, err := h.attemptStateForRequest(r.Context())
	if err != nil {
		return nil, err
	}
	store, _ := state.(AttemptCompletionStore)
	return store, nil
}

func (h *HostedHandler) attemptCredentialStoreForRequest(r *http.Request) (AttemptCredentialStore, error) {
	state, err := h.attemptCredentialStateForRequest(r.Context())
	if err != nil {
		return nil, err
	}
	store, _ := state.(AttemptCredentialStore)
	return store, nil
}

func (h *HostedHandler) attemptStartStoreForRequest(r *http.Request) (AttemptStartStore, error) {
	state, err := h.attemptStateForRequest(r.Context())
	if err != nil {
		return nil, err
	}
	store, _ := state.(AttemptStartStore)
	return store, nil
}

func (h *HostedHandler) handleAttemptCompletion(attemptID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		store, err := h.attemptStoreForRequest(r)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if store == nil {
			writeError(w, statusNotFound, fmt.Errorf("the hosted factory does not carry asynchronous attempts"))
			return
		}
		attemptCompletionHandler(store, attemptID)(w, r)
	}
}

func (h *HostedHandler) authenticateAttemptCompletion(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Reject a missing attempt credential before resolving lazy state. State
		// construction can perform AWS reads (and the normal factory can seed
		// rows), so it must not turn an unauthenticated request into a 500 or
		// cause side effects.
		attemptID := attemptIDFromCompletionPath(r.URL.Path)
		if attemptID == "" {
			attemptID = attemptIDFromHeartbeatPath(r.URL.Path)
		}
		if attemptID == "" {
			attemptID = attemptIDFromStartPath(r.URL.Path)
		}
		if attemptID == "" || bearerCredential(r) == "" {
			writeError(w, http.StatusUnauthorized, fmt.Errorf("missing attempt-scoped credential"))
			return
		}
		store, err := h.attemptCredentialStoreForRequest(r)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if store == nil {
			writeError(w, statusNotFound, fmt.Errorf("the hosted factory does not carry asynchronous attempts"))
			return
		}
		authenticateAttemptCompletion(store, next)(w, r)
	}
}

func (h *HostedHandler) handleAttemptHeartbeat(attemptID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		state, err := h.attemptStateForRequest(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		store, _ := state.(AttemptHeartbeatStore)
		if store == nil {
			writeError(w, statusNotFound, fmt.Errorf("the hosted factory does not carry asynchronous attempts"))
			return
		}
		attemptHeartbeatHandler(store, attemptID)(w, r)
	}
}

func (h *HostedHandler) handleAttemptStart(attemptID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		store, err := h.attemptStartStoreForRequest(r)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if store == nil {
			writeError(w, statusNotFound, fmt.Errorf("the hosted factory does not carry asynchronous attempts"))
			return
		}
		attemptStartHandler(store, attemptID)(w, r)
	}
}
