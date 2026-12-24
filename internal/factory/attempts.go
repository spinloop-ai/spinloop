package factory

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Attempt statuses are deliberately separate from ItemState. An attempt is
// the durable identity of one runtime invocation; an item can move through
// several attempts, including workflow steps and retries.
const (
	AttemptStatusActive  = "active"
	AttemptStatusDone    = "done"
	AttemptStatusFailed  = "failed"
	AttemptStatusAborted = "aborted"
	AttemptStatusRemoved = "removed"
)

const (
	AttemptInvocationClaimed  = "claimed"
	AttemptInvocationInvoking = "invoking"
	AttemptInvocationAccepted = "accepted"

	// AttemptClaimLease bounds recovery after a runtime or factory disappears.
	// The runtime heartbeats while the agent or completion delivery is active;
	// an abandoned claim becomes eligible for reconciliation after this lease.
	AttemptClaimLease = 5 * time.Minute
)

// dynamoRowAttempt is the sort-key prefix for the durable attempt record.
// The record is separate from the outbox intent: the outbox says what work
// was requested, while this row carries the claim and the runtime's scoped
// completion credential verifier.
const dynamoRowAttempt = "attempt#"

// AttemptCompletion is the runtime's terminal report. Result is intentionally
// any JSON value: a runtime may return text, an object, or no result. LogLocation
// is the durable object or file the runtime wrote; LogURI is accepted as a
// wire alias for older runtime scaffolds.
type AttemptCompletion struct {
	AttemptID   string `json:"attemptId,omitempty"`
	ClaimID     string `json:"claimId,omitempty"`
	Claim       string `json:"claim,omitempty"`
	Status      string `json:"status"`
	Result      any    `json:"result,omitempty"`
	LogLocation string `json:"logLocation,omitempty"`
	LogURI      string `json:"logUri,omitempty"`
	Error       string `json:"error,omitempty"`
}

func (c AttemptCompletion) location() string {
	if c.LogLocation != "" {
		return c.LogLocation
	}
	return c.LogURI
}

func (c AttemptCompletion) normalized() (AttemptCompletion, error) {
	switch c.Status {
	case AttemptStatusDone, "completed", "succeeded":
		c.Status = AttemptStatusDone
	case AttemptStatusFailed, "error":
		c.Status = AttemptStatusFailed
	default:
		return AttemptCompletion{}, &errInvalid{msg: fmt.Sprintf("attempt completion has unknown terminal status %q", c.Status)}
	}
	if c.ClaimID == "" {
		c.ClaimID = c.Claim
	}
	c.Claim = ""
	if c.ClaimID == "" {
		return AttemptCompletion{}, &errInvalid{msg: "attempt completion carries no claim id"}
	}
	c.LogLocation = c.location()
	c.LogURI = ""
	return c, nil
}

func (c AttemptCompletion) same(other AttemptCompletion) bool {
	if c.Status != other.Status || c.location() != other.location() || c.Error != other.Error {
		return false
	}
	left, leftErr := json.Marshal(c.Result)
	right, rightErr := json.Marshal(other.Result)
	return leftErr == nil && rightErr == nil && string(left) == string(right)
}

// AttemptRecord is the durable state of one asynchronous dispatch. It contains
// no raw credential: CredentialHash is the only verifier persisted in the
// state table, and CredentialRef is a stable reference the runtime can use when
// it needs to identify the scoped secret without putting it in a project file.
type AttemptRecord struct {
	Version   int            `json:"version"`
	Namespace string         `json:"namespace"`
	ItemID    string         `json:"itemId"`
	AttemptID string         `json:"attemptId"`
	ClaimID   string         `json:"claimId"`
	SessionID string         `json:"sessionId"`
	Step      string         `json:"step,omitempty"`
	StepIndex *int           `json:"stepIndex,omitempty"`
	Dispatch  DispatchIntent `json:"dispatch"`
	State     ItemState      `json:"state"`
	Status    string         `json:"status"`
	// Revision is incremented for optimistic invocation/heartbeat updates. It
	// is stored beside the document as well as in it so a stale writer cannot
	// pass a condition when timestamps have coarse resolution.
	Revision int64 `json:"revision,omitempty"`
	// InvocationState distinguishes a durable claim from a runtime acceptance.
	// Recovery fails unconfirmed invocations instead of starting a duplicate;
	// accepted attempts are reattached to their durable completion watch.
	InvocationState string `json:"invocationState,omitempty"`
	// ClaimExpiresAt is extended by the runtime heartbeat while work is active.
	ClaimExpiresAt string             `json:"claimExpiresAt,omitempty"`
	CredentialHash string             `json:"credentialHash,omitempty"`
	CredentialRef  string             `json:"credentialRef,omitempty"`
	FactoryAPIURL  string             `json:"factoryApiUrl,omitempty"`
	LogKey         string             `json:"logKey,omitempty"`
	LogLocation    string             `json:"logLocation,omitempty"`
	CreatedAt      string             `json:"createdAt"`
	UpdatedAt      string             `json:"updatedAt"`
	CompletedAt    string             `json:"completedAt,omitempty"`
	Completion     *AttemptCompletion `json:"completion,omitempty"`
}

// Attempt is a record together with the one-time credential returned to the
// launcher. The credential is never copied into AttemptRecord or its DynamoDB
// document.
type Attempt struct {
	AttemptRecord
	Credential string
	// Reused marks an admission replay that already has durable invocation
	// state. The launcher must watch it rather than invoke the runtime again.
	Reused bool
}

// AttemptRequest describes the work and the durable destinations for one
// attempt. Item is the authored item; Launch is the effective item or workflow
// step sent to the agent.
type AttemptRequest struct {
	Item          Item
	Launch        Item
	Step          string
	StepIndex     int
	SessionID     string
	LogKey        string
	LogLocation   string
	FactoryAPIURL string
	Workflows     map[string][]WorkflowStep
}

// sameAttemptAdmission reports whether a durable attempt is the same logical
// admission as the request. Session ID is the replay key; the authored item,
// effective launch and workflow step must also match so a reused session cannot
// substitute different work.
func sameAttemptAdmission(record AttemptRecord, req AttemptRequest, launch Item, step string, stepIndex int) bool {
	if record.Dispatch.Operation != OutboxOperationDispatch || record.ItemID != req.Item.ID || record.Step != step {
		return false
	}
	if step == "" {
		if record.StepIndex != nil {
			return false
		}
	} else if record.StepIndex == nil || *record.StepIndex != stepIndex {
		return false
	}
	if !sameDispatchLaunch(record.Dispatch.Item, dispatchItemFromItem(req.Item)) {
		return false
	}
	return record.Dispatch.Launch != nil && sameDispatchLaunch(*record.Dispatch.Launch, dispatchItemFromItem(launch))
}

// AttemptStore is the factory-side boundary between a launcher and durable
// attempt state. Implementations must commit BeginAttempt before returning an
// Attempt to a caller, and CompleteAttempt must be conditional on both the
// attempt identity and its current claim.
type AttemptStore interface {
	BeginAttempt(context.Context, AttemptRequest) (Attempt, error)
	GetAttempt(context.Context, string) (AttemptRecord, error)
	CompleteAttempt(context.Context, string, string, AttemptCompletion) (AttemptRecord, error)
	AbortAttempt(context.Context, string, string, string) error
	ActiveAttempts(context.Context) ([]AttemptRecord, error)
	ReadAttemptLog(context.Context, AttemptRecord) (string, bool, error)
}

// AttemptCompletionStore is the smaller interface the HTTP handlers need.
// Keeping it separate lets existing DurableState fakes remain valid while the
// completion endpoint is enabled only where attempt state is configured.
type AttemptCompletionStore interface {
	CompleteAttempt(context.Context, string, string, AttemptCompletion) (AttemptRecord, error)
	ValidateAttemptCredential(context.Context, string, string) error
}

// AttemptStoreProvider is implemented by state stores that can supply the
// attempt store belonging to their durable namespace.
type AttemptStoreProvider interface {
	AttemptStore() AttemptStore
}

// AttemptFencer is implemented by stores that can fail or abort an attempt
// without requiring the runtime's credential (the factory owns those paths).
type AttemptFencer interface {
	FailAttempt(context.Context, string, string, error) error
}

// AttemptExpiryFencer is implemented by stores that can fence an expired claim
// conditionally on the expiry and revision observed by recovery.
type AttemptExpiryFencer interface {
	FailExpiredAttempt(context.Context, string, string, error) error
}

// AttemptHeartbeatStore extends a claim's lease without changing its terminal
// state. The completion API and heartbeat endpoint share the same scoped
// credential and claim checks.
type AttemptHeartbeatStore interface {
	HeartbeatAttempt(context.Context, string, string, string) error
}

// AttemptInvocationStore records the transition from a durable claim to a
// runtime invocation and then to acceptance.
type AttemptInvocationStore interface {
	MarkAttemptInvoking(context.Context, string, string) error
	MarkAttemptAccepted(context.Context, string, string) error
}

// AttemptRecoveryStore can finish an active attempt from its durable final
// transcript. This is used when the runtime wrote its log but the completion
// response was lost and the runtime process has since disappeared.
type AttemptRecoveryStore interface {
	RecoverAttempt(context.Context, AttemptRecord) (AttemptRecord, bool, error)
}

// errUnauthorized is an attempt-scoped authentication refusal.
type errUnauthorized struct{ msg string }

func (e *errUnauthorized) Error() string { return e.msg }

func newAttemptCredential() (string, string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", "", fmt.Errorf("minting the attempt credential: %v", err)
	}
	credential := hex.EncodeToString(raw[:])
	return credential, attemptCredentialHash(credential), nil
}

func attemptCredentialMatches(wantHash, credential string) bool {
	if wantHash == "" || credential == "" {
		return false
	}
	sum := sha256.Sum256([]byte(credential))
	got := hex.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(got), []byte(wantHash)) == 1
}

// MemoryAttemptStore is a small attempt store for embedders and tests. It has
// the same identity, claim, credential and fencing semantics as the DynamoDB
// implementation, but is process-local and is not used by the remote runtime
// command path.
type MemoryAttemptStore struct {
	mu          sync.Mutex
	records     map[string]AttemptRecord
	logs        map[string]string
	credentials map[string]string
	now         func() time.Time
}

func NewMemoryAttemptStore() *MemoryAttemptStore {
	return &MemoryAttemptStore{records: map[string]AttemptRecord{}, logs: map[string]string{}, credentials: map[string]string{}, now: time.Now}
}

func (s *MemoryAttemptStore) BeginAttempt(_ context.Context, req AttemptRequest) (Attempt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.Item.ID == "" {
		return Attempt{}, &errInvalid{msg: "an asynchronous attempt needs an item id"}
	}
	attemptID, err := newDurableAttemptID()
	if err != nil {
		return Attempt{}, err
	}
	claimID, err := newDurableAttemptID()
	if err != nil {
		return Attempt{}, err
	}
	credential, hash, err := newAttemptCredential()
	if err != nil {
		return Attempt{}, err
	}
	if req.SessionID == "" {
		req.SessionID, err = newAgentcoreSessionID()
		if err != nil {
			return Attempt{}, err
		}
	}
	launch := req.Launch
	if launch.ID == "" {
		launch = req.Item
	}
	if launch.ID != req.Item.ID || launch.Workflow != req.Item.Workflow {
		return Attempt{}, &errInvalid{msg: "the launch identity does not match the authored item"}
	}
	if req.SessionID != "" {
		var existing AttemptRecord
		found := false
		for _, record := range s.records {
			if record.ItemID != req.Item.ID || record.SessionID != req.SessionID {
				continue
			}
			if found {
				return Attempt{}, &errConflict{msg: fmt.Sprintf("item %q has multiple attempts for session %q", req.Item.ID, req.SessionID)}
			}
			existing, found = record, true
		}
		if found {
			if !sameAttemptAdmission(existing, req, launch, req.Step, req.StepIndex) {
				return Attempt{}, &errConflict{msg: fmt.Sprintf("session %q was already used for different work on item %q", req.SessionID, req.Item.ID)}
			}
			if existing.Status != AttemptStatusActive {
				return Attempt{}, &errConflict{msg: fmt.Sprintf("attempt %s for session %q is already %s", existing.AttemptID, req.SessionID, existing.Status)}
			}
			credential := s.credentials[existing.AttemptID]
			if credential == "" {
				return Attempt{}, fmt.Errorf("the memory attempt store has no credential for attempt %s", existing.AttemptID)
			}
			return Attempt{AttemptRecord: existing, Credential: credential, Reused: true}, nil
		}
	}
	for _, record := range s.records {
		if record.ItemID == req.Item.ID && record.Status == AttemptStatusActive {
			return Attempt{}, &errConflict{msg: fmt.Sprintf("item %q is still running under attempt %s", req.Item.ID, record.AttemptID)}
		}
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	logKey := req.LogKey
	if logKey == "" {
		logKey = "attempts/" + url.PathEscape(attemptID) + "/transcript.json"
	}
	record := AttemptRecord{
		Version: 1, Namespace: "memory", ItemID: req.Item.ID, AttemptID: attemptID,
		ClaimID: claimID, SessionID: req.SessionID, Step: req.Step, Status: AttemptStatusActive, Revision: 1,
		InvocationState: AttemptInvocationClaimed, ClaimExpiresAt: s.now().Add(AttemptClaimLease).UTC().Format(time.RFC3339Nano),
		CredentialHash: hash, CredentialRef: "memory://attempts/" + attemptID + "/completion",
		FactoryAPIURL: req.FactoryAPIURL, LogKey: logKey, LogLocation: req.LogLocation,
		CreatedAt: now, UpdatedAt: now,
	}
	if req.Step != "" {
		index := req.StepIndex
		record.StepIndex = &index
	}
	record.Dispatch = DispatchIntent{
		Version: 1, Namespace: "memory", ItemID: req.Item.ID, AttemptID: attemptID,
		Operation: OutboxOperationDispatch, Dispatch: true, Async: true, Item: dispatchItemFromItem(req.Item),
		CreatedAt: now, Step: req.Step,
	}
	launchDispatch := dispatchItemFromItem(launch)
	record.Dispatch.Launch = &launchDispatch
	state := ItemState{State: StateRunning, Session: req.SessionID, AttemptID: attemptID, ClaimID: claimID}
	if req.Step != "" {
		state.Step = req.Step
		state.Steps = []StepState{{Name: req.Step, State: StepRunning, StartedAt: now}}
	}
	record.State = state
	s.records[attemptID] = record
	s.credentials[attemptID] = credential
	return Attempt{AttemptRecord: record, Credential: credential}, nil
}

func (s *MemoryAttemptStore) GetAttempt(_ context.Context, id string) (AttemptRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[id]
	if !ok {
		return AttemptRecord{}, &errMissing{msg: fmt.Sprintf("the factory carries no attempt with id %q", id)}
	}
	return record, nil
}

func (s *MemoryAttemptStore) ValidateAttemptCredential(_ context.Context, id, credential string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[id]
	if !ok {
		return &errMissing{msg: fmt.Sprintf("the factory carries no attempt with id %q", id)}
	}
	if !attemptCredentialMatches(record.CredentialHash, credential) {
		return &errUnauthorized{msg: "missing or invalid attempt-scoped credential"}
	}
	return nil
}

func (s *MemoryAttemptStore) updateInvocation(id, claimID, state string, credential string, authenticate bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[id]
	if !ok {
		return &errMissing{msg: fmt.Sprintf("the factory carries no attempt with id %q", id)}
	}
	if authenticate && !attemptCredentialMatches(record.CredentialHash, credential) {
		return &errUnauthorized{msg: "missing or invalid attempt-scoped credential"}
	}
	if claimID != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", id)}
	}
	if IsAttemptTerminal(record.Status) {
		return &errConflict{msg: fmt.Sprintf("attempt %s is already %s", id, record.Status)}
	}
	if record.ClaimExpiresAt != "" {
		expiry, err := time.Parse(time.RFC3339Nano, record.ClaimExpiresAt)
		if err != nil || !s.now().Before(expiry) {
			return &errConflict{msg: fmt.Sprintf("attempt %s claim has expired", id)}
		}
	}
	if state == "" {
		state = record.InvocationState
	}
	if state == "" {
		state = AttemptInvocationClaimed
	}
	stateRank := map[string]int{AttemptInvocationClaimed: 0, AttemptInvocationInvoking: 1, AttemptInvocationAccepted: 2}
	currentState := record.InvocationState
	if currentState == "" {
		currentState = AttemptInvocationClaimed
	}
	currentRank, currentKnown := stateRank[currentState]
	nextRank, nextKnown := stateRank[state]
	if !currentKnown || !nextKnown || nextRank < currentRank {
		return &errConflict{msg: fmt.Sprintf("attempt %s invocation state cannot move backwards", id)}
	}
	record.Revision++
	record.InvocationState = state
	record.ClaimExpiresAt = s.now().Add(AttemptClaimLease).UTC().Format(time.RFC3339Nano)
	record.UpdatedAt = s.now().UTC().Format(time.RFC3339Nano)
	s.records[id] = record
	return nil
}

func (s *MemoryAttemptStore) MarkAttemptInvoking(_ context.Context, id, claimID string) error {
	return s.updateInvocation(id, claimID, AttemptInvocationInvoking, "", false)
}

func (s *MemoryAttemptStore) MarkAttemptAccepted(_ context.Context, id, claimID string) error {
	return s.updateInvocation(id, claimID, AttemptInvocationAccepted, "", false)
}

func (s *MemoryAttemptStore) HeartbeatAttempt(_ context.Context, id, claimID, credential string) error {
	record, err := s.GetAttempt(context.Background(), id)
	if err != nil {
		return err
	}
	if claimID == "" || claimID != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", id)}
	}
	return s.updateInvocation(id, claimID, record.InvocationState, credential, true)
}

func (s *MemoryAttemptStore) CompleteAttempt(_ context.Context, id, credential string, completion AttemptCompletion) (AttemptRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[id]
	if !ok {
		return AttemptRecord{}, &errMissing{msg: fmt.Sprintf("the factory carries no attempt with id %q", id)}
	}
	if !attemptCredentialMatches(record.CredentialHash, credential) {
		return AttemptRecord{}, &errUnauthorized{msg: "missing or invalid attempt-scoped credential"}
	}
	normalized, err := completion.normalized()
	if err != nil {
		return AttemptRecord{}, err
	}
	if normalized.Status == AttemptStatusFailed && normalized.Error == "" {
		if message, ok := normalized.Result.(string); ok {
			normalized.Error = message
		}
	}
	if completion.AttemptID != "" && completion.AttemptID != id {
		return AttemptRecord{}, &errInvalid{msg: fmt.Sprintf("completion attempt id %q does not match %q", completion.AttemptID, id)}
	}
	if normalized.ClaimID != record.ClaimID {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s claim does not match the active claim", id)}
	}
	if record.Status != AttemptStatusActive {
		if (record.Status == AttemptStatusDone || record.Status == AttemptStatusFailed) && record.Completion != nil && record.Completion.same(normalized) {
			for _, other := range s.records {
				if other.ItemID == record.ItemID && other.AttemptID != id && other.Status == AttemptStatusActive {
					return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s has been replaced by a newer attempt", id)}
				}
			}
			return record, nil
		}
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s is already %s", id, record.Status)}
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	record.Status = normalized.Status
	record.CompletedAt = now
	record.UpdatedAt = now
	record.Completion = &normalized
	if location := normalized.location(); location != "" {
		// Preserve the final object under its exact location before dropping
		// the relative key. A late read must never prefer stale original content.
		if body, ok := s.logs[record.LogKey]; ok {
			s.logs[location] = body
		}
		record.LogKey = ""
		record.LogLocation = location
	}
	if normalized.Error != "" {
		record.State.Why = normalized.Error
	}
	record.State.State = StateDone
	record.State.EndedAt = now
	if normalized.Status == AttemptStatusFailed {
		record.State.State = StateFailed
		record.State.Why = normalized.Error
		if record.State.Why == "" {
			record.State.Why = "the runtime attempt failed"
		}
	}
	s.records[id] = record
	return record, nil
}

func (s *MemoryAttemptStore) FailAttempt(_ context.Context, id, claimID string, runErr error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failAttemptLocked(id, claimID, runErr, false)
}

func (s *MemoryAttemptStore) FailExpiredAttempt(_ context.Context, id, claimID string, runErr error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failAttemptLocked(id, claimID, runErr, true)
}

func (s *MemoryAttemptStore) failAttemptLocked(id, claimID string, runErr error, requireExpired bool) error {
	record, ok := s.records[id]
	if !ok {
		return &errMissing{msg: fmt.Sprintf("the factory carries no attempt with id %q", id)}
	}
	if claimID != "" && claimID != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", id)}
	}
	if runErr == nil {
		runErr = errors.New("the runtime dispatch failed")
	}
	if requireExpired {
		if record.ClaimExpiresAt == "" {
			return &errConflict{msg: fmt.Sprintf("attempt %s has no claim expiry to fence", id)}
		}
		expiry, err := time.Parse(time.RFC3339Nano, record.ClaimExpiresAt)
		if err == nil && s.now().Before(expiry) {
			return &errConflict{msg: fmt.Sprintf("attempt %s claim was renewed", id)}
		}
	}
	completion := AttemptCompletion{ClaimID: record.ClaimID, Status: AttemptStatusFailed, Error: runErr.Error(), LogLocation: record.LogLocation}
	if record.Status != AttemptStatusActive {
		if (record.Status == AttemptStatusDone || record.Status == AttemptStatusFailed) && record.Completion != nil && record.Completion.same(completion) {
			return nil
		}
		return &errConflict{msg: fmt.Sprintf("attempt %s is already %s", id, record.Status)}
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	record.Status = AttemptStatusFailed
	record.CompletedAt = now
	record.UpdatedAt = now
	record.Completion = &completion
	if record.LogLocation != "" {
		if body, ok := s.logs[record.LogKey]; ok {
			s.logs[record.LogLocation] = body
		}
		record.LogKey = ""
	}
	record.State.State = StateFailed
	record.State.Why = runErr.Error()
	record.State.EndedAt = now
	s.records[id] = record
	return nil
}

func (s *MemoryAttemptStore) AbortAttempt(_ context.Context, itemID, attemptID, claimID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[attemptID]
	if !ok || record.ItemID != itemID {
		return &errMissing{msg: fmt.Sprintf("the factory carries no attempt with id %q", attemptID)}
	}
	if claimID != "" && claimID != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", attemptID)}
	}
	if record.Status != AttemptStatusActive {
		if record.Status == AttemptStatusAborted || record.Status == AttemptStatusRemoved {
			return nil
		}
		return &errConflict{msg: fmt.Sprintf("attempt %s is already %s", attemptID, record.Status)}
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	record.Status = AttemptStatusAborted
	record.UpdatedAt = now
	record.CompletedAt = now
	record.State.State = StateBacklog
	record.State.Session = ""
	record.State.AttemptID = ""
	record.State.ClaimID = ""
	s.records[attemptID] = record
	return nil
}

func (s *MemoryAttemptStore) ActiveAttempts(context.Context) ([]AttemptRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]AttemptRecord, 0)
	for _, record := range s.records {
		if record.Status == AttemptStatusActive {
			out = append(out, record)
		}
	}
	return out, nil
}

func (s *MemoryAttemptStore) ReadAttemptLog(_ context.Context, record AttemptRecord) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if record.LogLocation != "" {
		if body, ok := s.logs[record.LogLocation]; ok {
			return body, true, nil
		}
		// An S3 location is not a local path in the memory store. Do not fall
		// back to a stale relative key when the exact object is unavailable.
		if strings.HasPrefix(record.LogLocation, "s3://") {
			return "", false, nil
		}
		data, err := os.ReadFile(record.LogLocation)
		if err != nil {
			if os.IsNotExist(err) {
				return "", false, nil
			}
			return "", false, err
		}
		return string(data), true, nil
	}
	if record.LogKey != "" {
		if body, ok := s.logs[record.LogKey]; ok {
			return body, true, nil
		}
	}
	return "", false, nil
}

// PutAttemptLog is a test/embedder seam for a runtime that has already written
// a log object. It is not part of the runtime API; production runtimes write
// S3 directly and completion only names the object.
func (s *MemoryAttemptStore) PutAttemptLog(attemptID, key, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logs[key] = body
	if record, ok := s.records[attemptID]; ok {
		if record.LogLocation != "" {
			s.logs[record.LogLocation] = body
		} else {
			record.LogKey = key
		}
		s.records[attemptID] = record
	}
}

// AttemptStoreFor returns the attempt store carried by a state store, if any.
func AttemptStoreFor(store Store) AttemptStore {
	if provider, ok := store.(AttemptStoreProvider); ok {
		return provider.AttemptStore()
	}
	return nil
}

// IsAttemptTerminal reports whether a record can no longer accept a new
// completion or be resumed.
func IsAttemptTerminal(status string) bool {
	switch status {
	case AttemptStatusDone, AttemptStatusFailed, AttemptStatusAborted, AttemptStatusRemoved:
		return true
	default:
		return false
	}
}

// AttemptError is a convenient error for a terminal attempt that is not a
// successful completion.
func AttemptError(record AttemptRecord) error {
	if record.Status == AttemptStatusDone {
		return nil
	}
	if record.Completion != nil && record.Completion.Error != "" {
		return errors.New(record.Completion.Error)
	}
	return fmt.Errorf("attempt %s ended %s", record.AttemptID, record.Status)
}
