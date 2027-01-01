package factory

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/spinloop-ai/spinloop/internal/workflowrepo"
)

// hostedPathsServed is the complete authenticated hosted surface. It mirrors
// the foreground work-list operations, but all mutations use durable state.
var hostedPathsServed = []string{
	"/v1/items", "/v1/items/{id}", "/v1/items/{id}/log", "/v1/items/{id}/abort", "/v1/items/{id}/retry", "/v1/items/{id}/priority", "/v1/attempts/{attemptID}/completion", "/v1/attempts/{attemptID}/heartbeat", "/v1/attempts/{attemptID}/start", "/health",
}

// HostedHandler is the stateless factory API. It has no WorkList, run loop,
// listener, lease, or launch state; every operation is delegated to the
// durable state for that request.
type HostedHandler struct {
	state DurableState
	token string
	log   *slog.Logger

	// stateFactory is used by the Lambda environment entrypoint. It is invoked
	// only after authenticate has accepted the request, so a cold start cannot
	// open or mutate durable state for an unauthenticated caller.
	stateFactory         hostedStateFactory
	attemptStateFactory  hostedStateFactory
	recoveryStateFactory hostedStateFactory
	stateMu              sync.Mutex
	attemptState         DurableState
	attemptAuthState     DurableState
	recoveryState        DurableState
}

type hostedStateFactory func(context.Context) (DurableState, error)

// NewHostedHandler builds the hosted API over a DurableState. A non-empty
// token is mandatory in hosted mode. The empty-token case is retained only so
// tests and callers can construct a handler that refuses every request; the
// environment entrypoint rejects that configuration before constructing it.
func NewHostedHandler(state DurableState, token string, log *slog.Logger) *HostedHandler {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &HostedHandler{state: state, token: token, log: log}
}

// NewDurableHandler is an alias for NewHostedHandler for tests and integrations
// that use the durable-state terminology. It has the same mandatory-auth
// behavior and does not alter the foreground NewHandler constructor.
func NewDurableHandler(state DurableState, token string, log *slog.Logger) *HostedHandler {
	return NewHostedHandler(state, token, log)
}

// newLazyHostedHandler defers durable-state construction until an authenticated
// request needs it. The token and any configuration validation are still
// handled by the environment entrypoint before the Lambda adapter starts.
func newLazyHostedHandler(token string, factory hostedStateFactory, log *slog.Logger) *HostedHandler {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &HostedHandler{token: token, log: log, stateFactory: factory}
}

func (h *HostedHandler) withAttemptStateFactory(factory hostedStateFactory) *HostedHandler {
	h.attemptStateFactory = factory
	return h
}

func (h *HostedHandler) withRecoveryStateFactory(factory hostedStateFactory) *HostedHandler {
	h.recoveryStateFactory = factory
	return h
}

// recoveryStateForRequest opens evidence-enabled durable state without
// seeding the staged backlog. It is used only by the IAM-invoked internal
// recovery entrypoint, never by an unauthenticated public request.
func (h *HostedHandler) recoveryStateForRequest(ctx context.Context) (DurableState, error) {
	h.stateMu.Lock()
	defer h.stateMu.Unlock()
	if h.state != nil {
		return h.state, nil
	}
	if h.recoveryState != nil {
		return h.recoveryState, nil
	}
	factory := h.recoveryStateFactory
	if factory == nil {
		factory = h.stateFactory
	}
	if factory == nil {
		return nil, fmt.Errorf("the hosted factory recovery state is not configured")
	}
	state, err := factory(ctx)
	if err != nil {
		return nil, err
	}
	h.recoveryState = state
	return state, nil
}

func (h *HostedHandler) stateForRequest(ctx context.Context) (DurableState, error) {
	h.stateMu.Lock()
	defer h.stateMu.Unlock()
	if h.state != nil {
		return h.state, nil
	}
	if h.stateFactory == nil {
		return nil, fmt.Errorf("the hosted factory state is not configured")
	}
	state, err := h.stateFactory(ctx)
	if err != nil {
		// A transient AWS failure or a cancelled first request must not poison
		// every later request in this warm Lambda.
		return nil, err
	}
	h.state = state
	return h.state, nil
}

func (h *HostedHandler) attemptStateForRequest(ctx context.Context) (DurableState, error) {
	h.stateMu.Lock()
	defer h.stateMu.Unlock()
	if h.state != nil {
		return h.state, nil
	}
	if h.attemptState != nil {
		return h.attemptState, nil
	}
	// Mutation handlers always use the fully configured state factory. The
	// attemptStateFactory is reserved for read-only credential authentication;
	// using it here would cache a state with no log object store.
	factory := h.stateFactory
	if factory == nil {
		factory = h.attemptStateFactory
	}
	if factory == nil {
		return nil, fmt.Errorf("the hosted factory state is not configured")
	}
	state, err := factory(ctx)
	if err != nil {
		return nil, err
	}
	h.attemptState = state
	return state, nil
}

func (h *HostedHandler) attemptCredentialStateForRequest(ctx context.Context) (DurableState, error) {
	h.stateMu.Lock()
	defer h.stateMu.Unlock()
	if h.state != nil {
		return h.state, nil
	}
	if h.attemptAuthState != nil {
		return h.attemptAuthState, nil
	}
	factory := h.attemptStateFactory
	if factory == nil {
		factory = h.stateFactory
	}
	if factory == nil {
		return nil, fmt.Errorf("the hosted factory state is not configured")
	}
	state, err := factory(ctx)
	if err != nil {
		return nil, err
	}
	h.attemptAuthState = state
	return state, nil
}

// withState resolves lazy state inside the authenticated handler, never while
// routes are being selected or the Lambda adapter is being constructed.
func (h *HostedHandler) withState(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		state, err := h.stateForRequest(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		hostedHandler(state, next)(w, r)
	}
}

// ServeHTTP serves health and the hosted list, log, add, remove, abort, retry
// and priority operations. Every route, including an unknown route, is behind
// the bearer check. Accepted mutations return 202: the durable transaction has
// committed, but no agent has been started or finished by this handler.
func (h *HostedHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var handler http.HandlerFunc
	needsState := false
	attemptRoute := false
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/health":
		handler = h.handleHealth
	case r.Method == http.MethodGet && r.URL.Path == "/v1/items":
		handler, needsState = h.handleList, true
	case r.Method == http.MethodPost && r.URL.Path == "/v1/items":
		handler, needsState = h.handleAdd, true
	case r.Method == http.MethodPost && attemptIDFromCompletionPath(r.URL.Path) != "":
		attemptID := attemptIDFromCompletionPath(r.URL.Path)
		handler = h.handleAttemptCompletion(attemptID)
		attemptRoute = true
	case r.Method == http.MethodPost && attemptIDFromHeartbeatPath(r.URL.Path) != "":
		attemptID := attemptIDFromHeartbeatPath(r.URL.Path)
		handler = h.handleAttemptHeartbeat(attemptID)
		attemptRoute = true
	case r.Method == http.MethodPost && attemptIDFromStartPath(r.URL.Path) != "":
		attemptID := attemptIDFromStartPath(r.URL.Path)
		handler = h.handleAttemptStart(attemptID)
		attemptRoute = true
	default:
		id, action, ok := itemPath(r.URL.Path)
		switch {
		case ok && action == "" && r.Method == http.MethodDelete:
			handler, needsState = h.handleRemove(id), true
		case ok && action == "log" && r.Method == http.MethodGet:
			handler, needsState = h.handleLog(id), true
		case ok && action == "abort" && r.Method == http.MethodPost:
			handler, needsState = h.handleAbort(id), true
		case ok && action == "retry" && r.Method == http.MethodPost:
			handler, needsState = h.handleRetry(id), true
		case ok && action == "priority" && r.Method == http.MethodPost:
			handler, needsState = h.handlePriority(id), true
		default:
			handler = h.notFound(r)
		}
	}
	if needsState {
		handler = h.withState(handler)
	}

	start := time.Now()
	rec := &statusRecorder{ResponseWriter: w}
	if attemptRoute {
		// Attempt credentials are scoped credentials, not a replacement for the
		// hosted handler's mandatory operator-token configuration. An empty
		// configured token must refuse every route, including attempt actions.
		if h.token == "" {
			writeError(rec, http.StatusUnauthorized, fmt.Errorf("missing or invalid bearer token"))
		} else {
			h.authenticateAttemptCompletion(handler)(rec, r)
		}
	} else {
		h.authenticate(handler)(rec, r)
	}
	status := rec.status
	if status == 0 {
		status = http.StatusOK
	}
	h.log.Log(r.Context(), levelForStatus(status), "hosted api call",
		slog.String("method", r.Method),
		slog.String("path", r.URL.RequestURI()),
		slog.Int("status", status),
		slog.Duration("duration", time.Since(start)),
		slog.String("remote", r.RemoteAddr),
	)
}

// hostedHandler turns a nil state into a 500 rather than a panic. Authentication
// still happens first, so an unauthenticated request never touches state.
func hostedHandler(state DurableState, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if state == nil {
			writeError(w, http.StatusInternalServerError, fmt.Errorf("the hosted factory state is not configured"))
			return
		}
		next(w, r)
	}
}

// authenticate is stricter than the foreground loopback exception: hosted
// mode never permits a tokenless request, even when the token is empty.
func (h *HostedHandler) authenticate(next http.HandlerFunc) http.HandlerFunc {
	want := []byte("Bearer " + h.token)
	return func(w http.ResponseWriter, r *http.Request) {
		if h.token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			writeError(w, http.StatusUnauthorized, fmt.Errorf("missing or invalid bearer token"))
			return
		}
		next(w, r)
	}
}

func (h *HostedHandler) notFound(r *http.Request) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, statusNotFound, fmt.Errorf(
			"the hosted factory serves %s, not %s %s", strings.Join(hostedPathsServed, ", "), r.Method, r.URL.Path))
	}
}

func (h *HostedHandler) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *HostedHandler) handleList(w http.ResponseWriter, r *http.Request) {
	items, err := h.state.List(r.Context())
	if err != nil {
		writeError(w, apiStatus(err), err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": items})
}

func (h *HostedHandler) handleAdd(w http.ResponseWriter, r *http.Request) {
	var body addItemBody
	data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, statusBadRequest, fmt.Errorf("reading the request: %v", err))
		return
	}
	if err := json.Unmarshal(data, &body); err != nil {
		writeError(w, statusBadRequest, fmt.Errorf("the request is not a JSON item: %v", err))
		return
	}
	if body.Workflow != "" {
		writeError(w, statusBadRequest, fmt.Errorf("an item naming the workflow %q enters through the items file: the add path carries plain items", workflowrepo.SafeReferenceForError(body.Workflow)))
		return
	}
	item := Item{
		ID: body.ID, Prompt: body.Prompt, Dir: body.Dir,
		Model: body.Model, Tags: body.Tags, Priority: body.Priority,
	}
	if err := h.state.Add(r.Context(), item); err != nil {
		writeError(w, apiStatus(err), err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"object": "item", "id": item.ID})
}

func (h *HostedHandler) handleRemove(id string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := h.state.Remove(r.Context(), id); err != nil {
			writeError(w, apiStatus(err), err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "id": id})
	}
}

func (h *HostedHandler) handleLog(id string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out, ok, err := h.state.Log(r.Context(), id)
		if err != nil {
			writeError(w, apiStatus(err), err)
			return
		}
		var body any
		if ok {
			body = out
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "log": body})
	}
}

func (h *HostedHandler) handleAbort(id string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := h.state.Abort(r.Context(), id); err != nil {
			writeError(w, apiStatus(err), err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "id": id})
	}
}

func (h *HostedHandler) handleRetry(id string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := h.state.Retry(r.Context(), id); err != nil {
			writeError(w, apiStatus(err), err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "id": id})
	}
}

func (h *HostedHandler) handlePriority(id string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body priorityItemBody
		data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			writeError(w, statusBadRequest, fmt.Errorf("reading the request: %v", err))
			return
		}
		if err := json.Unmarshal(data, &body); err != nil {
			writeError(w, statusBadRequest, fmt.Errorf("the request is not a JSON item: %v", err))
			return
		}
		if body.Priority == nil {
			writeError(w, statusBadRequest, fmt.Errorf("the request carries no priority"))
			return
		}
		if err := h.state.SetPriority(r.Context(), id, *body.Priority); err != nil {
			writeError(w, apiStatus(err), err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "id": id, "priority": *body.Priority})
	}
}
