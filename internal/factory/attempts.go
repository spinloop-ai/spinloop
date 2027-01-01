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
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/spinloop-ai/spinloop/internal/workflowrepo"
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

	// InvocationCallState tracks the hosted dispatcher's local AWS call. It is
	// deliberately separate from InvocationState, which describes acceptance.
	// Empty remains the legacy ambiguous representation.
	AttemptInvocationCallNotAttempted = "not-attempted"
	AttemptInvocationCallAttempted    = "attempted"
	AttemptInvocationCallReturned     = "returned"
	AttemptInvocationCallAccepted     = "accepted"
	AttemptInvocationCallFailed       = "failed"

	// ExecutionState is independent of InvocationState. AgentCore acceptance
	// does not prove that a runtime process will execute the background task;
	// only the runtime's atomic execution claim authorizes workspace/agent work.
	AttemptExecutionUnclaimed = "unclaimed"
	AttemptExecutionRunning   = "running"

	// RemoteStopState records the durable part of a custom runtime stop. An
	// aborted attempt with a pending stop is still an admission fence: the
	// abort marker and the attempt row cannot be released until the remote
	// session has been confirmed stopped.
	AttemptRemoteStopPending     = "pending"
	AttemptRemoteStopConfirmed   = "confirmed"
	AttemptRemoteStopNotRequired = "not-required"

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
	// WorkspaceLocation names the immutable staged snapshot promoted by this
	// completion. It is separate from the final transcript's log location.
	WorkspaceLocation  string `json:"workspaceLocation,omitempty"`
	WorkspaceCommitted bool   `json:"workspaceCommitted,omitempty"`
	Error              string `json:"error,omitempty"`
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
	if c.ClaimID != "" && c.Claim != "" && c.ClaimID != c.Claim {
		return AttemptCompletion{}, &errInvalid{msg: "attempt completion has conflicting claimId and claim aliases"}
	}
	if c.ClaimID == "" {
		c.ClaimID = c.Claim
	}
	c.Claim = ""
	if c.ClaimID == "" {
		return AttemptCompletion{}, &errInvalid{msg: "attempt completion carries no claim id"}
	}
	if c.LogLocation != "" && c.LogURI != "" && c.LogLocation != c.LogURI {
		return AttemptCompletion{}, &errInvalid{msg: "attempt completion has conflicting logLocation and logUri aliases"}
	}
	c.LogLocation = c.location()
	c.LogURI = ""
	return c, nil
}

func (c AttemptCompletion) same(other AttemptCompletion) bool {
	if c.Status != other.Status || c.location() != other.location() || c.WorkspaceLocation != other.WorkspaceLocation || c.WorkspaceCommitted != other.WorkspaceCommitted || c.Error != other.Error {
		return false
	}
	left, leftErr := json.Marshal(c.Result)
	right, rightErr := json.Marshal(other.Result)
	return leftErr == nil && rightErr == nil && string(left) == string(right)
}

// expectedAttemptCompletionKey is the delivery identity emitted by the
// generated runtime. It is scoped to the durable attempt and claim, not to an
// HTTP delivery, so retries and recovery deliveries share one key.
func expectedAttemptCompletionKey(attemptID, claimID string) string {
	return attemptID + ":completion:" + claimID
}

// attemptCompletionDigest canonicalizes the normalized completion body. The
// record identity is filled in by the store before hashing, so claim/log aliases
// remain compatible while any substantive result or evidence change is seen.
func attemptCompletionDigest(completion AttemptCompletion) (string, error) {
	data, err := json.Marshal(completion)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// recordedCompletionMatches verifies both the durable delivery key and the
// recorded body before an identical terminal retry is acknowledged.
func recordedCompletionMatches(record AttemptRecord, completion AttemptCompletion, key, digest string) error {
	if record.Completion == nil {
		return &errConflict{msg: fmt.Sprintf("attempt %s has no recorded completion", record.AttemptID)}
	}
	if record.CompletionKey != "" && record.CompletionKey != key {
		return &errConflict{msg: fmt.Sprintf("attempt %s completion idempotency key does not match", record.AttemptID)}
	}
	if record.CompletionHash != "" {
		if record.CompletionHash != digest {
			return &errConflict{msg: fmt.Sprintf("attempt %s completion body does not match the recorded completion", record.AttemptID)}
		}
		return nil
	}
	// Rows written before completion keys were persisted remain readable only
	// for the same normalized body. The deterministic attempt/claim key still
	// has to match whenever a key was supplied.
	if !record.Completion.same(completion) {
		return &errConflict{msg: fmt.Sprintf("attempt %s completion body does not match the recorded completion", record.AttemptID)}
	}
	return nil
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
	// InvocationCallState and its timestamps are written only by the hosted
	// dispatcher. They let abort and expiry recovery distinguish a live AWS
	// call from a claim which never reached InvokeAgentRuntime.
	InvocationCallState      string `json:"invocationCallState,omitempty"`
	InvocationCallStartedAt  string `json:"invocationCallStartedAt,omitempty"`
	InvocationCallExpiresAt  string `json:"invocationCallExpiresAt,omitempty"`
	InvocationCallReturnedAt string `json:"invocationCallReturnedAt,omitempty"`
	// InvocationCallOutcome records only accepted/failed, never an AWS error
	// string which could contain credential material.
	InvocationCallOutcome string `json:"invocationCallOutcome,omitempty"`
	// ExecutionState is the runtime's independent, atomic execution claim.
	// Empty values in older records mean AttemptExecutionUnclaimed.
	ExecutionState string `json:"executionState,omitempty"`
	// StartKey identifies one invocation delivery's execution-claim request.
	// It lets a retry recover that delivery's decision without letting a
	// different invocation take over an already-running execution.
	StartKey string `json:"startKey,omitempty"`
	// RemoteStopState is the durable stop intent written by AbortAttempt. It
	// is deliberately separate from Status: Status=aborted records the local
	// fence immediately, while a pending remote stop remains recoverable.
	RemoteStopState string `json:"remoteStopState,omitempty"`
	// ClaimExpiresAt is extended by the runtime heartbeat while work is active.
	ClaimExpiresAt string `json:"claimExpiresAt,omitempty"`
	CredentialHash string `json:"credentialHash,omitempty"`
	CredentialRef  string `json:"credentialRef,omitempty"`
	// CredentialVersion pins the Secrets Manager version whose value produced
	// CredentialHash. It is persisted beside the verifier and sent to the
	// runtime so rotation cannot change the credential under a live attempt.
	CredentialVersion string `json:"credentialVersion,omitempty"`
	FactoryAPIURL     string `json:"factoryApiUrl,omitempty"`
	LogKey            string `json:"logKey,omitempty"`
	LogLocation       string `json:"logLocation,omitempty"`
	// WorkspaceLocation is the immutable staged snapshot promoted by the
	// conditional completion transaction. WorkspaceCommitted is durable
	// evidence; a transcript flag alone is not sufficient for recovery.
	WorkspaceLocation  string             `json:"workspaceLocation,omitempty"`
	WorkspaceCommitted bool               `json:"workspaceCommitted,omitempty"`
	CreatedAt          string             `json:"createdAt"`
	UpdatedAt          string             `json:"updatedAt"`
	CompletedAt        string             `json:"completedAt,omitempty"`
	Completion         *AttemptCompletion `json:"completion,omitempty"`
	// CompletionKey and CompletionHash durably bind a terminal result to the
	// runtime's attempt/claim-scoped delivery key and its normalized body.
	CompletionKey  string `json:"completionKey,omitempty"`
	CompletionHash string `json:"completionHash,omitempty"`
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
	Item   Item
	Launch Item
	// AuthoredModel is the item row's model before default resolution. A
	// non-nil pointer preserves an explicitly empty authored model.
	AuthoredModel *string
	Step          string
	StepIndex     int
	SessionID     string
	LogKey        string
	LogLocation   string
	FactoryAPIURL string
	Workflows     map[string][]WorkflowStep

	ContextResolver ContextResolver

	// CreateItem is used by hosted admission when the authored backlog row and
	// the complete asynchronous attempt must commit atomically. ItemPosition is
	// the authored row's durable position. ClearRemoval permits the same
	// conditional tombstone replacement as an explicit hosted Add.
	CreateItem   bool
	ItemPosition int
	ClearRemoval bool
	// Retry admits a failed item through the same attempt transaction. RetryState
	// is the backlog/workflow state which replaces the failed state in that
	// transaction; ordinary foreground callers leave both fields unset.
	Retry      bool
	RetryState *ItemState
	// HostedAdmission preserves the effective launch model for hosted API and
	// workflow admission without changing the foreground BeginAttempt contract.
	HostedAdmission bool
}

func normalizeAttemptRequestAuthoredModel(req *AttemptRequest) {
	if req.AuthoredModel == nil {
		model := req.Item.Model
		req.AuthoredModel = &model
	}
}

// sameAttemptAdmission reports whether a durable attempt is the same logical
// admission as the request. Session ID is the replay key; the authored item,
// effective launch and workflow step must also match so a reused session cannot
// substitute different work.
func sameAttemptAdmission(record AttemptRecord, req AttemptRequest, launch Item, step string, stepIndex int) bool {
	// Attempts written before FactoryAPIURL was persisted have no stored
	// endpoint to compare. Once an endpoint is durable, both values must name
	// the same canonical endpoint; a missing request endpoint is not a match.
	if record.FactoryAPIURL != "" && !sameAgentcoreFactoryURL(record.FactoryAPIURL, req.FactoryAPIURL) {
		return false
	}
	if err := validateAttemptContext(req.Item, launch); err != nil {
		return false
	}
	if record.Dispatch.Launch != nil {
		if err := validateContextManifest(record.Dispatch.Launch.Context); err != nil {
			return false
		}
	}
	if record.Dispatch.Operation != OutboxOperationDispatch || record.ItemID != req.Item.ID || record.Step != step {
		return false
	}
	// New attempts fence the authored value even when default resolution makes
	// two different authored models have the same effective launch. Legacy
	// records without the field retain their previous admission comparison.
	if record.Dispatch.AuthoredModel != nil && req.AuthoredModel != nil && *record.Dispatch.AuthoredModel != *req.AuthoredModel {
		return false
	}
	if step == "" {
		if record.StepIndex != nil {
			return false
		}
	} else if record.StepIndex == nil || *record.StepIndex != stepIndex {
		return false
	}
	// The authored snapshot may omit a model which the run later supplies as a
	// default. The effective launch below remains an exact replay identity.
	if !sameDispatchLaunch(record.Dispatch.Item, authoredDispatchItemFromItem(req.Item)) {
		return false
	}
	return record.Dispatch.Launch != nil && sameDispatchLaunchExact(*record.Dispatch.Launch, dispatchItemFromItem(launch))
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

// AttemptContextHistoryStore exposes the effective launch manifests retained
// by attempt records. It is optional so existing embedders' attempt stores do
// not need a history query merely to launch work.
type AttemptContextHistoryStore interface {
	AttemptContextManifest(context.Context, string, string) (*ContextManifest, error)
}

const attemptOperationTimeout = 5 * time.Second

// attemptOperationContext bounds a durable store call while retaining its
// caller's cancellation. In particular, recovery and confirmation re-reads must
// not outlive Stop or a shutdown deadline.
func attemptOperationContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, attemptOperationTimeout)
}

// validateAttemptLifecycleRecord is the common fail-closed validation for the
// in-memory store's state machine. DynamoDB rows are validated while decoding;
// keeping the same rules here prevents a corrupt local row from becoming a
// silent no-start or an idempotent success.
func validateAttemptLifecycleRecord(record AttemptRecord) error {
	switch record.Status {
	case AttemptStatusActive, AttemptStatusDone, AttemptStatusFailed, AttemptStatusAborted, AttemptStatusRemoved:
	default:
		return &errConflict{msg: fmt.Sprintf("attempt %s has unknown status %q", record.AttemptID, record.Status)}
	}
	if record.InvocationState != "" && !validAttemptInvocationState(record.InvocationState) {
		return &errConflict{msg: fmt.Sprintf("attempt %s has unknown invocation state %q", record.AttemptID, record.InvocationState)}
	}
	switch record.InvocationCallState {
	case "", AttemptInvocationCallNotAttempted, AttemptInvocationCallAttempted, AttemptInvocationCallReturned:
	default:
		return &errConflict{msg: fmt.Sprintf("attempt %s has unknown invocation call state %q", record.AttemptID, record.InvocationCallState)}
	}
	switch record.InvocationCallOutcome {
	case "", AttemptInvocationCallAccepted, AttemptInvocationCallFailed:
	default:
		return &errConflict{msg: fmt.Sprintf("attempt %s has unknown invocation call outcome %q", record.AttemptID, record.InvocationCallOutcome)}
	}
	execution := normalizedAttemptExecutionState(record)
	if execution != AttemptExecutionUnclaimed && execution != AttemptExecutionRunning {
		return &errConflict{msg: fmt.Sprintf("attempt %s has unknown execution state %q", record.AttemptID, execution)}
	}
	switch record.RemoteStopState {
	case "", AttemptRemoteStopPending, AttemptRemoteStopConfirmed, AttemptRemoteStopNotRequired:
	default:
		return &errConflict{msg: fmt.Sprintf("attempt %s has unknown remote-stop state %q", record.AttemptID, record.RemoteStopState)}
	}
	if record.CompletionKey != "" && record.CompletionKey != expectedAttemptCompletionKey(record.AttemptID, record.ClaimID) {
		return &errConflict{msg: fmt.Sprintf("attempt %s has a completion key for a different attempt or claim", record.AttemptID)}
	}
	if record.CompletionHash != "" && record.Completion == nil {
		return &errConflict{msg: fmt.Sprintf("attempt %s has a completion hash without a recorded completion", record.AttemptID)}
	}
	return nil
}

// legacyAttemptStartKey gives pre-idempotency callers a stable delivery
// identity without inventing a new public header requirement. Keyed callers
// always use their own delivery key instead.
func legacyAttemptStartKey(record AttemptRecord) string {
	return "legacy:" + record.AttemptID + ":" + record.ClaimID
}

// AttemptCredentialStore is the authentication boundary shared by runtime
// attempt actions. Keeping it small lets existing DurableState fakes remain
// valid while only stores with the relevant action expose that action.
type AttemptCredentialStore interface {
	ValidateAttemptCredential(context.Context, string, string) error
}

// AttemptCompletionStore is the smaller interface the HTTP handlers need.
// Keeping it separate lets existing DurableState fakes remain valid while the
// completion endpoint is enabled only where attempt state is configured.
type AttemptCompletionStore interface {
	AttemptCredentialStore
	CompleteAttempt(context.Context, string, string, AttemptCompletion) (AttemptRecord, error)
}

// AttemptCompletionIdempotencyStore is the keyed HTTP completion boundary.
// The legacy CompleteAttempt method remains available to embedders; it derives
// the same deterministic key from the authenticated durable identity.
type AttemptCompletionIdempotencyStore interface {
	CompleteAttemptWithIdempotencyKey(context.Context, string, string, AttemptCompletion, string) (AttemptRecord, error)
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

// AttemptConditionalFencer fences only the exact claimed/unclaimed revision
// observed before invocation. A revision change means another launcher, a
// heartbeat, an abort or completion won and the caller must not fail it.
type AttemptConditionalFencer interface {
	FailAttemptIfClaimed(context.Context, string, string, int64, error) error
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
// runtime invocation and then to acceptance. TryMarkAttemptInvoking returns
// true only for the single caller that performs claimed -> invoking.
type AttemptInvocationStore interface {
	TryMarkAttemptInvoking(context.Context, string, string) (bool, error)
	MarkAttemptAccepted(context.Context, string, string) error
}

// AttemptInvocationCallStore is the hosted dispatcher's optional durable call
// lease. Foreground launchers do not require it and retain their watch behavior.
type AttemptInvocationCallStore interface {
	BeginAttemptInvocationCall(context.Context, string, string) (AttemptRecord, bool, error)
	MarkAttemptInvocationAttempted(context.Context, string, string) (AttemptRecord, bool, error)
	ReturnAttemptInvocationCall(context.Context, string, string, string) (AttemptRecord, error)
	RenewAttemptInvocationCall(context.Context, string, string) error
}

// AttemptStartResult is the durable decision returned to a runtime delivery.
// Started is true only for the execution-claim winner. A false result carries
// the latest record so the API can acknowledge a duplicate without side effects.
type AttemptStartResult struct {
	Started bool
	Record  AttemptRecord
}

// AttemptStartStore is the runtime execution-claim boundary. It deliberately
// uses the factory API credential rather than granting the runtime DynamoDB
// access.
type AttemptStartStore interface {
	AttemptCredentialStore
	StartAttempt(context.Context, string, string, string) (AttemptStartResult, error)
}

// AttemptStartIdempotencyStore is implemented by stores that can persist one
// invocation delivery's start key. The key is not a credential and is never
// used as a substitute for attempt, claim, or session identity checks.
type AttemptStartIdempotencyStore interface {
	StartAttemptWithIdempotencyKey(context.Context, string, string, string, string) (AttemptStartResult, error)
}

// AttemptRecoveryStore can finish an active attempt from its durable final
// transcript. This is used when the runtime wrote its log but the completion
// response was lost and the runtime process has since disappeared.
type AttemptRecoveryStore interface {
	RecoverAttempt(context.Context, AttemptRecord) (AttemptRecord, bool, error)
}

// AttemptStopRecoveryStore exposes aborted attempts whose remote termination
// has not been confirmed. ActiveAttempts deliberately remains the active-claim
// view used by the shared-state opener; pending stops have their own recovery
// view so a backlog/state row may already have returned to backlog.
type AttemptStopRecoveryStore interface {
	PendingAttemptStops(context.Context) ([]AttemptRecord, error)
}

// AttemptStopConfirmationStore commits the durable half of a remote stop
// confirmation. The remote call happens first; this conditional transition is
// what allows the abort marker and admission fence to be released afterwards.
type AttemptStopConfirmationStore interface {
	ConfirmAttemptStop(context.Context, string, string, string) (AttemptRecord, error)
}

// AttemptRemoteStopSkipStore closes a pending stop when the hosted dispatcher
// proves that its invocation was never attempted. It is not a substitute for
// ConfirmAttemptStop after an ambiguous or attempted remote call.
type AttemptRemoteStopSkipStore interface {
	SkipAttemptRemoteStop(context.Context, string, string, string) error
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

	trustedLocalLogRoot    string
	trustedLocalLogRootErr error
}

func NewMemoryAttemptStore() *MemoryAttemptStore {
	return &MemoryAttemptStore{records: map[string]AttemptRecord{}, logs: map[string]string{}, credentials: map[string]string{}, now: time.Now}
}

// WithTrustedLocalAttemptLogRoot explicitly opts a legacy embedder into
// reading local files below root. It does not make a completion-supplied local
// location valid: runtime evidence remains S3-only.
func (s *MemoryAttemptStore) WithTrustedLocalAttemptLogRoot(root string) *MemoryAttemptStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trustedLocalLogRoot = root
	s.trustedLocalLogRootErr = nil
	if root != "" {
		if _, err := filepath.Abs(root); err != nil {
			s.trustedLocalLogRootErr = err
		}
	}
	return s
}

// prepareAttemptLaunch resolves a memory attempt's workflow context without
// ever replacing an already recorded launch with a fresh resolver result.
// The caller holds s.mu.
func (s *MemoryAttemptStore) prepareAttemptLaunch(req AttemptRequest, launch Item) (Item, error) {
	if err := validateContextManifest(req.Item.Context); err != nil {
		return Item{}, &errInvalid{msg: fmt.Sprintf("authored context manifest is invalid: %v", err)}
	}
	if err := validateContextManifest(launch.Context); err != nil {
		return Item{}, &errInvalid{msg: fmt.Sprintf("effective context manifest is invalid: %v", err)}
	}
	workflow := req.Item.Workflow
	if workflow == "" {
		workflow = launch.Workflow
	}
	defs, hasDefs := req.Workflows[workflow]
	if hasDefs && req.Step == "" && workflowContextSelected(defs) {
		return Item{}, &errInvalid{msg: fmt.Sprintf("workflow %q context requires an explicit step", workflowrepo.SafeReferenceForError(workflow))}
	}
	var stepDef WorkflowStep
	if req.Step != "" && hasDefs {
		found := false
		for _, def := range defs {
			if def.Name == req.Step {
				stepDef, found = def, true
				break
			}
		}
		if !found {
			return Item{}, &errInvalid{msg: fmt.Sprintf("workflow %q has no step %q", workflowrepo.SafeReferenceForError(workflow), req.Step)}
		}
	}

	var replay, previous *AttemptRecord
	for _, record := range s.records {
		if record.ItemID != req.Item.ID {
			continue
		}
		copy := record
		if req.SessionID != "" && record.SessionID == req.SessionID {
			if replay != nil {
				return Item{}, &errConflict{msg: fmt.Sprintf("item %q has multiple attempts for session %q", req.Item.ID, req.SessionID)}
			}
			replay = &copy
		}
		if previous == nil || record.CreatedAt > previous.CreatedAt || record.CreatedAt == previous.CreatedAt && record.AttemptID > previous.AttemptID {
			previous = &copy
		}
	}
	progress := previous
	if replay != nil {
		progress = replay
	}
	if hasDefs && progress != nil && hasRecordedWorkflowProgress(&progress.State) && progress.State.ContextHash == "" && workflowProgressContextSelected(&progress.State, defs) {
		return Item{}, &errConflict{msg: "recorded workflow progress has no context hash; refusing to mix context versions"}
	}

	var recorded *ContextManifest
	recordedWorkflow := ""
	if replay != nil && replay.Dispatch.Launch != nil {
		recorded = replay.Dispatch.Launch.Context
		recordedWorkflow = replay.Dispatch.Launch.Workflow
	} else if previous != nil && previous.Dispatch.Launch != nil {
		recorded = previous.Dispatch.Launch.Context
		recordedWorkflow = previous.Dispatch.Launch.Workflow
	}
	if recorded != nil {
		if err := validateContextManifest(recorded); err != nil {
			return Item{}, &errConflict{msg: fmt.Sprintf("recorded attempt context is invalid: %v", err)}
		}
		if workflow != "" && recordedWorkflow != workflow {
			return Item{}, &errConflict{msg: "recorded attempt belongs to a different workflow"}
		}
		if stepDef.Name != "" && !sameContextIDs(recorded, stepDef.Context) {
			return Item{}, &errConflict{msg: "recorded attempt context selection does not match the workflow step"}
		}
		if launch.Context == nil {
			launch.Context = recorded
		}
	}
	if hasDefs && stepDef.Name != "" {
		if launch.Context != nil && !sameContextIDs(launch.Context, stepDef.Context) {
			return Item{}, &errConflict{msg: "effective context selection does not match the workflow step"}
		}
		if len(stepDef.Context) > 0 && launch.Context == nil {
			if req.ContextResolver == nil {
				return Item{}, &errInvalid{msg: fmt.Sprintf("context items %s require context.yaml", strings.Join(stepDef.Context, ", "))}
			}
			resolved, err := resolveDispatchContextManifest(req.ContextResolver, stepDef.Context)
			if err != nil {
				return Item{}, err
			}
			launch.Context = resolved
		}
	}
	if progress != nil && hasRecordedWorkflowProgress(&progress.State) && progress.State.ContextHash != "" && launch.Context != nil {
		hash, err := validatedContextHash(launch.Context)
		if err != nil {
			return Item{}, &errConflict{msg: fmt.Sprintf("effective context manifest is invalid: %v", err)}
		}
		if hash != progress.State.ContextHash {
			return Item{}, &errConflict{msg: "effective context no longer matches the recorded workflow progress"}
		}
	}
	if err := validateAttemptContext(req.Item, launch); err != nil {
		return Item{}, err
	}
	return launch, nil
}

func (s *MemoryAttemptStore) BeginAttempt(_ context.Context, req AttemptRequest) (Attempt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.Item.ID == "" {
		return Attempt{}, &errInvalid{msg: "an asynchronous attempt needs an item id"}
	}
	normalizeAttemptRequestAuthoredModel(&req)
	if req.LogLocation != "" {
		if strings.HasPrefix(req.LogLocation, "s3://") {
			if err := validateRuntimeAttemptLogLocation(req.LogLocation); err != nil {
				return Attempt{}, &errInvalid{msg: fmt.Sprintf("the attempt log location is not allowed: %v", err)}
			}
		} else {
			if s.trustedLocalLogRootErr != nil {
				return Attempt{}, &errInvalid{msg: fmt.Sprintf("the trusted local attempt log root is invalid: %v", s.trustedLocalLogRootErr)}
			}
			if _, err := trustedLocalAttemptLogPath(s.trustedLocalLogRoot, req.LogLocation); err != nil {
				return Attempt{}, &errInvalid{msg: fmt.Sprintf("the attempt log location is not allowed: %v", err)}
			}
		}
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
	if launch.ID != req.Item.ID || launch.Workflow != req.Item.Workflow && !(req.Item.Workflow == "" && launch.Workflow != "") {
		return Attempt{}, &errInvalid{msg: "the launch identity does not match the authored item"}
	}
	launch, err = s.prepareAttemptLaunch(req, launch)
	if err != nil {
		return Attempt{}, err
	}
	req.Launch = launch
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
		if record.ItemID == req.Item.ID && (record.Status == AttemptStatusActive || attemptRemoteStopPending(record) || !IsAttemptTerminal(record.Status)) {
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
		InvocationState: AttemptInvocationClaimed, ExecutionState: AttemptExecutionUnclaimed,
		ClaimExpiresAt: s.now().Add(AttemptClaimLease).UTC().Format(time.RFC3339Nano),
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
		Operation: OutboxOperationDispatch, Dispatch: true, Async: true, Item: authoredDispatchItemFromItem(req.Item),
		CreatedAt: now, Step: req.Step,
	}
	record.Dispatch = withAuthoredModel(record.Dispatch, *req.AuthoredModel)
	launchDispatch := dispatchItemFromItem(launch)
	record.Dispatch.Launch = &launchDispatch
	launchContextHash, err := validatedContextHash(launch.Context)
	if err != nil {
		return Attempt{}, &errInvalid{msg: fmt.Sprintf("effective context manifest is invalid: %v", err)}
	}
	state := ItemState{State: StateRunning, Session: req.SessionID, AttemptID: attemptID, ClaimID: claimID, ContextHash: launchContextHash}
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

func attemptRecordContextHash(record AttemptRecord) string {
	if record.State.ContextHash != "" {
		return record.State.ContextHash
	}
	if record.Dispatch.State != nil {
		return record.Dispatch.State.ContextHash
	}
	return ""
}

func attemptRecordNewer(candidate, current AttemptRecord) bool {
	if candidate.CreatedAt != current.CreatedAt {
		return candidate.CreatedAt > current.CreatedAt
	}
	return candidate.AttemptID > current.AttemptID
}

func selectAttemptContext(record AttemptRecord, itemID, hash string) bool {
	if record.ItemID != itemID || record.Dispatch.Launch == nil || record.Dispatch.Launch.Context == nil {
		return false
	}
	return hash == "" || attemptRecordContextHash(record) == hash
}

// AttemptContextManifest returns the newest recorded effective manifest for an
// item, optionally restricted to the hash carried by its workflow progress.
func (s *MemoryAttemptStore) AttemptContextManifest(_ context.Context, itemID, hash string) (*ContextManifest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var found AttemptRecord
	foundAny := false
	for _, record := range s.records {
		if !selectAttemptContext(record, itemID, hash) {
			continue
		}
		if !foundAny || attemptRecordNewer(record, found) {
			found, foundAny = record, true
		}
	}
	if !foundAny {
		return nil, nil
	}
	if err := validateContextManifest(found.Dispatch.Launch.Context); err != nil {
		return nil, &errConflict{msg: fmt.Sprintf("recorded attempt context is invalid: %v", err)}
	}
	return found.Dispatch.Launch.Context, nil
}

// AttemptContextManifest is the DynamoDB counterpart of the memory history
// query. It reads only attempt rows already owned by this namespace.
func (s *DynamoAttemptStore) AttemptContextManifest(ctx context.Context, itemID, hash string) (*ContextManifest, error) {
	rows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowAttempt)
	if err != nil {
		return nil, err
	}
	var found AttemptRecord
	foundAny := false
	for _, row := range rows {
		record, err := s.decodeAttemptRow(row, attemptRowKey(row))
		if err != nil {
			return nil, err
		}
		if !selectAttemptContext(record, itemID, hash) {
			continue
		}
		if !foundAny || attemptRecordNewer(record, found) {
			found, foundAny = record, true
		}
	}
	if !foundAny {
		return nil, nil
	}
	if err := validateContextManifest(found.Dispatch.Launch.Context); err != nil {
		return nil, &errConflict{msg: fmt.Sprintf("recorded attempt context is invalid: %v", err)}
	}
	return found.Dispatch.Launch.Context, nil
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

func normalizedAttemptInvocationState(record AttemptRecord) string {
	if record.InvocationState == "" {
		return AttemptInvocationClaimed
	}
	return record.InvocationState
}

func normalizedAttemptExecutionState(record AttemptRecord) string {
	if record.ExecutionState == "" {
		return AttemptExecutionUnclaimed
	}
	return record.ExecutionState
}

// attemptInvocationAmbiguous reports whether an invocation may have reached a
// remote runtime. Claimed/unclaimed is the only state in which no invocation
// was attempted; every other state needs remote-stop recovery.
func attemptInvocationAmbiguous(record AttemptRecord) bool {
	execution := normalizedAttemptExecutionState(record)
	if record.InvocationCallState == AttemptInvocationCallNotAttempted &&
		normalizedAttemptInvocationState(record) == AttemptInvocationInvoking && execution == AttemptExecutionUnclaimed {
		return false
	}
	return normalizedAttemptInvocationState(record) != AttemptInvocationClaimed ||
		execution != AttemptExecutionUnclaimed
}

// attemptRemoteStopRequired reports whether stopping this attempt must include
// StopRuntimeSession confirmation. The explicit durable state wins over the
// invocation snapshot, including for legacy aborted rows.
func attemptRemoteStopRequired(record AttemptRecord) bool {
	// An explicit pending intent is an admission fence even on a row whose
	// local status is already terminal (notably a removed or completed row
	// left by an older writer). Never let that status hide the remote stop.
	if record.RemoteStopState == AttemptRemoteStopPending {
		return true
	}
	if record.RemoteStopState == AttemptRemoteStopConfirmed || record.RemoteStopState == AttemptRemoteStopNotRequired {
		return false
	}
	if record.Status == AttemptStatusAborted {
		// Rows written before RemoteStopState was added fail closed when
		// their invocation was ambiguous.
		return attemptInvocationAmbiguous(record)
	}
	return attemptInvocationAmbiguous(record)
}

func attemptRemoteStopPending(record AttemptRecord) bool {
	if record.RemoteStopState == AttemptRemoteStopPending {
		return true
	}
	// Legacy aborted rows have no explicit state and need the invocation
	// snapshot to decide whether confirmation is required.
	return record.Status == AttemptStatusAborted && attemptRemoteStopRequired(record)
}

// attemptTerminal is the record-aware terminal predicate. IsAttemptTerminal
// remains useful to callers that only have a status, but must not be used to
// release an aborted attempt whose remote stop is still pending.
func attemptTerminal(record AttemptRecord) bool {
	return IsAttemptTerminal(record.Status) && !attemptRemoteStopPending(record)
}

func attemptLeaseExpired(record AttemptRecord, now time.Time) bool {
	if record.ClaimExpiresAt == "" {
		return false
	}
	expiry, err := time.Parse(time.RFC3339Nano, record.ClaimExpiresAt)
	return err != nil || !now.Before(expiry)
}

// attemptInvocationCallExpired applies only to an AWS call which has been
// attempted. The dispatcher renews this separate lease while the call is in
// flight; a crashed caller therefore becomes recoverable without treating a
// live paused call as returned merely because the runtime claim expired.
func attemptInvocationCallExpired(record AttemptRecord, now time.Time) bool {
	if record.InvocationCallState != AttemptInvocationCallAttempted {
		return false
	}
	if record.InvocationCallExpiresAt == "" {
		return attemptLeaseExpired(record, now)
	}
	expiry, err := time.Parse(time.RFC3339Nano, record.InvocationCallExpiresAt)
	return err != nil || !now.Before(expiry)
}

// attemptInvocationMayHaveReachedRuntime is conservative for legacy rows and
// explicit for hosted rows. A not-attempted hosted claim has no remote session
// to stop; attempted and returned calls may have one.
func attemptInvocationMayHaveReachedRuntime(record AttemptRecord) bool {
	switch record.InvocationCallState {
	case AttemptInvocationCallNotAttempted:
		return false
	case AttemptInvocationCallAttempted, AttemptInvocationCallReturned:
		return true
	default:
		return attemptInvocationAmbiguous(record)
	}
}

func validAttemptInvocationState(state string) bool {
	switch state {
	case AttemptInvocationClaimed, AttemptInvocationInvoking, AttemptInvocationAccepted:
		return true
	default:
		return false
	}
}

// transitionMemoryAttempt serialises the two new durable transitions. The
// caller supplies eligibility and the field mutation; the lease is renewed
// only when the transition actually wins. A mutation returning false denotes
// an idempotent replay of an already-winning decision, which must leave the
// record, lease and revision untouched.
func (s *MemoryAttemptStore) transitionMemoryAttempt(
	id, claimID, sessionID string,
	eligible func(AttemptRecord) (bool, error),
	mutate func(*AttemptRecord) bool,
) (AttemptStartResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[id]
	if !ok {
		return AttemptStartResult{}, &errMissing{msg: fmt.Sprintf("the factory carries no attempt with id %q", id)}
	}
	if err := validateAttemptLifecycleRecord(record); err != nil {
		return AttemptStartResult{}, err
	}
	if claimID == "" || claimID != record.ClaimID {
		return AttemptStartResult{}, &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", id)}
	}
	if sessionID != "" && record.SessionID != sessionID {
		return AttemptStartResult{}, &errConflict{msg: fmt.Sprintf("attempt %s session does not match", id)}
	}
	if record.Status != AttemptStatusActive {
		if IsAttemptTerminal(record.Status) {
			return AttemptStartResult{Record: record}, nil
		}
		return AttemptStartResult{}, &errConflict{msg: fmt.Sprintf("attempt %s has unknown status %q", id, record.Status)}
	}
	if record.State.State != "" && record.State.State != StateRunning {
		// A fenced attempt whose item row has already moved to backlog is a
		// no-start, not an ownership error or a lease renewal.
		return AttemptStartResult{Record: record}, nil
	}
	if record.State.AttemptID != "" && record.State.AttemptID != record.AttemptID || record.State.ClaimID != "" && record.State.ClaimID != record.ClaimID || record.State.State != "" && record.State.State != StateRunning {
		return AttemptStartResult{}, &errConflict{msg: fmt.Sprintf("attempt %s no longer owns its item state", id)}
	}
	allowed, err := eligible(record)
	if err != nil {
		return AttemptStartResult{}, err
	}
	if !allowed {
		return AttemptStartResult{Record: record}, nil
	}
	next := record
	if !mutate(&next) {
		return AttemptStartResult{Started: true, Record: record}, nil
	}
	next.Revision++
	next.ClaimExpiresAt = s.now().Add(AttemptClaimLease).UTC().Format(time.RFC3339Nano)
	next.UpdatedAt = s.now().UTC().Format(time.RFC3339Nano)
	s.records[id] = next
	return AttemptStartResult{Started: true, Record: next}, nil
}

func (s *MemoryAttemptStore) TryMarkAttemptInvoking(_ context.Context, id, claimID string) (bool, error) {
	result, err := s.transitionMemoryAttempt(id, claimID, "", func(record AttemptRecord) (bool, error) {
		execution := normalizedAttemptExecutionState(record)
		if execution == AttemptExecutionRunning {
			return false, nil
		}
		if execution != AttemptExecutionUnclaimed {
			return false, &errConflict{msg: fmt.Sprintf("attempt %s has unknown execution state %q", id, execution)}
		}
		if attemptLeaseExpired(record, s.now()) {
			return false, nil
		}
		invocation := normalizedAttemptInvocationState(record)
		if !validAttemptInvocationState(invocation) {
			return false, &errConflict{msg: fmt.Sprintf("attempt %s has unknown invocation state %q", id, invocation)}
		}
		return invocation == AttemptInvocationClaimed, nil
	}, func(record *AttemptRecord) bool {
		record.InvocationState = AttemptInvocationInvoking
		return true
	})
	return result.Started, err
}

// MarkAttemptInvoking retains the original signature for embedders and older
// tests, but has the same single-winner semantics as TryMarkAttemptInvoking.
func (s *MemoryAttemptStore) MarkAttemptInvoking(ctx context.Context, id, claimID string) error {
	won, err := s.TryMarkAttemptInvoking(ctx, id, claimID)
	if err != nil {
		return err
	}
	if !won {
		return &errConflict{msg: fmt.Sprintf("attempt %s invocation was already claimed or is no longer active", id)}
	}
	return nil
}

func (s *MemoryAttemptStore) StartAttempt(ctx context.Context, id, claimID, sessionID string) (AttemptStartResult, error) {
	return s.startAttempt(ctx, id, claimID, sessionID, "")
}

func (s *MemoryAttemptStore) StartAttemptWithIdempotencyKey(ctx context.Context, id, claimID, sessionID, key string) (AttemptStartResult, error) {
	if key == "" {
		return AttemptStartResult{}, &errInvalid{msg: "attempt start requires an idempotency key"}
	}
	return s.startAttempt(ctx, id, claimID, sessionID, key)
}

func (s *MemoryAttemptStore) startAttempt(_ context.Context, id, claimID, sessionID, key string) (AttemptStartResult, error) {
	if sessionID == "" {
		return AttemptStartResult{}, &errInvalid{msg: "attempt start requires a session identity"}
	}
	return s.transitionMemoryAttempt(id, claimID, sessionID, func(record AttemptRecord) (bool, error) {
		// Expiry precedes the running/start-key replay fast path: a lost
		// response must not renew an expired lease.
		if attemptLeaseExpired(record, s.now()) {
			return false, nil
		}
		execution := normalizedAttemptExecutionState(record)
		deliveryKey := key
		if deliveryKey == "" {
			deliveryKey = legacyAttemptStartKey(record)
		}
		if execution == AttemptExecutionRunning {
			// A retry of the same delivery recovers its original execution
			// decision. A different delivery is a duplicate and must not renew
			// the owner's lease or authorize another agent.
			if key == "" {
				// Legacy callers have no delivery identity to prove a lost
				// response replay. Report the duplicate without renewing the
				// lease; keyed callers use the persisted key below.
				return false, nil
			}
			return record.StartKey == deliveryKey, nil
		}
		if execution != AttemptExecutionUnclaimed {
			return false, &errConflict{msg: fmt.Sprintf("attempt %s has unknown execution state %q", id, execution)}
		}
		invocation := normalizedAttemptInvocationState(record)
		if !validAttemptInvocationState(invocation) {
			return false, &errConflict{msg: fmt.Sprintf("attempt %s has unknown invocation state %q", id, invocation)}
		}
		return invocation == AttemptInvocationInvoking || invocation == AttemptInvocationAccepted, nil
	}, func(record *AttemptRecord) bool {
		if key != "" && normalizedAttemptExecutionState(*record) == AttemptExecutionRunning && record.StartKey == key {
			return false
		}
		record.ExecutionState = AttemptExecutionRunning
		deliveryKey := key
		if deliveryKey == "" {
			deliveryKey = legacyAttemptStartKey(*record)
		}
		record.StartKey = deliveryKey
		return true
	})
}

func (s *MemoryAttemptStore) updateInvocation(id, claimID, state string, credential string, authenticate bool, expectedState ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[id]
	if !ok {
		return &errMissing{msg: fmt.Sprintf("the factory carries no attempt with id %q", id)}
	}
	if err := validateAttemptLifecycleRecord(record); err != nil {
		return err
	}
	if authenticate && !attemptCredentialMatches(record.CredentialHash, credential) {
		return &errUnauthorized{msg: "missing or invalid attempt-scoped credential"}
	}
	if claimID != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", id)}
	}
	if record.Status != AttemptStatusActive {
		if IsAttemptTerminal(record.Status) {
			return &errConflict{msg: fmt.Sprintf("attempt %s is already %s", id, record.Status)}
		}
		return &errConflict{msg: fmt.Sprintf("attempt %s has unknown status %q", id, record.Status)}
	}
	if record.State.State != "" && record.State.State != StateRunning ||
		record.State.AttemptID != "" && record.State.AttemptID != record.AttemptID ||
		record.State.ClaimID != "" && record.State.ClaimID != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s no longer owns its item state", id)}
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
	if len(expectedState) > 0 && currentState != expectedState[0] {
		return &errConflict{msg: fmt.Sprintf("attempt %s invocation state is %s, not %s", id, currentState, expectedState[0])}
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

func (s *MemoryAttemptStore) MarkAttemptAccepted(_ context.Context, id, claimID string) error {
	record, err := s.GetAttempt(context.Background(), id)
	if err != nil {
		return err
	}
	if err := validateAttemptLifecycleRecord(record); err != nil {
		return err
	}
	if claimID == "" || claimID != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", id)}
	}
	if record.Status != AttemptStatusActive {
		return &errConflict{msg: fmt.Sprintf("attempt %s is already %s", id, record.Status)}
	}
	if record.State.State != "" && record.State.State != StateRunning ||
		record.State.AttemptID != "" && record.State.AttemptID != record.AttemptID ||
		record.State.ClaimID != "" && record.State.ClaimID != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s no longer owns its item state", id)}
	}
	state := normalizedAttemptInvocationState(record)
	if state == AttemptInvocationAccepted {
		return nil
	}
	if state != AttemptInvocationInvoking {
		return &errConflict{msg: fmt.Sprintf("attempt %s cannot be accepted from %s", id, state)}
	}
	err = s.updateInvocation(id, claimID, AttemptInvocationAccepted, "", false, AttemptInvocationInvoking)
	if err != nil {
		latest, getErr := s.GetAttempt(context.Background(), id)
		if getErr == nil && normalizedAttemptInvocationState(latest) == AttemptInvocationAccepted {
			return nil
		}
	}
	return err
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
	return s.completeAttempt(id, credential, completion, "", false)
}

func (s *MemoryAttemptStore) CompleteAttemptWithIdempotencyKey(_ context.Context, id, credential string, completion AttemptCompletion, key string) (AttemptRecord, error) {
	if key == "" {
		return AttemptRecord{}, &errInvalid{msg: "attempt completion requires an idempotency key"}
	}
	return s.completeAttempt(id, credential, completion, key, true)
}

func (s *MemoryAttemptStore) completeAttempt(id, credential string, completion AttemptCompletion, key string, keyed bool) (AttemptRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[id]
	if !ok {
		return AttemptRecord{}, &errMissing{msg: fmt.Sprintf("the factory carries no attempt with id %q", id)}
	}
	if err := validateAttemptLifecycleRecord(record); err != nil {
		return AttemptRecord{}, err
	}
	if !attemptCredentialMatches(record.CredentialHash, credential) {
		return AttemptRecord{}, &errUnauthorized{msg: "missing or invalid attempt-scoped credential"}
	}
	normalized, err := completion.normalized()
	if err != nil {
		return AttemptRecord{}, err
	}
	if err := validateRuntimeAttemptLogLocation(normalized.location()); err != nil {
		return AttemptRecord{}, &errInvalid{msg: fmt.Sprintf("the attempt log location is not allowed: %v", err)}
	}
	if normalized.Status == AttemptStatusDone && normalized.WorkspaceLocation != "" && !normalized.WorkspaceCommitted {
		return AttemptRecord{}, &errInvalid{msg: "a successful completion with a staged workspace requires workspaceCommitted: true"}
	}
	if normalized.Status == AttemptStatusDone && normalized.WorkspaceCommitted && normalized.WorkspaceLocation == "" {
		return AttemptRecord{}, &errInvalid{msg: "workspaceCommitted: true requires an immutable staged workspace location"}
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
	normalized.AttemptID = id
	expectedKey := expectedAttemptCompletionKey(record.AttemptID, record.ClaimID)
	if keyed && key != expectedKey {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s completion idempotency key does not match its attempt and claim", id)}
	}
	if key == "" {
		// The non-HTTP legacy method has no caller-supplied delivery identity.
		// Deriving the deterministic key from the authenticated record is a
		// safe compatibility path and gives it the same durable dedup semantics.
		key = expectedKey
	}
	digest, err := attemptCompletionDigest(normalized)
	if err != nil {
		return AttemptRecord{}, &errInvalid{msg: fmt.Sprintf("the attempt completion cannot be canonicalized: %v", err)}
	}
	if record.Status != AttemptStatusActive {
		if record.Status == AttemptStatusDone || record.Status == AttemptStatusFailed {
			if err := recordedCompletionMatches(record, normalized, key, digest); err != nil {
				return AttemptRecord{}, err
			}
			for _, other := range s.records {
				if other.ItemID == record.ItemID && other.AttemptID != id &&
					(other.Status == AttemptStatusActive || attemptRemoteStopPending(other) || !IsAttemptTerminal(other.Status)) {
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
	record.CompletionKey = key
	record.CompletionHash = digest
	if normalized.Status == AttemptStatusDone && normalized.WorkspaceLocation != "" && normalized.WorkspaceCommitted {
		record.WorkspaceLocation = normalized.WorkspaceLocation
		record.WorkspaceCommitted = true
		record.State.WorkspaceLocation = normalized.WorkspaceLocation
		record.State.WorkspacePointer = true
	}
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

func (s *MemoryAttemptStore) FailAttemptIfClaimed(_ context.Context, id, claimID string, expectedRevision int64, runErr error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[id]
	if !ok {
		return &errMissing{msg: fmt.Sprintf("the factory carries no attempt with id %q", id)}
	}
	if claimID != record.ClaimID || record.Revision != expectedRevision || normalizedAttemptInvocationState(record) != AttemptInvocationClaimed || normalizedAttemptExecutionState(record) != AttemptExecutionUnclaimed {
		return &errConflict{msg: fmt.Sprintf("attempt %s changed before the pre-invocation fence", id)}
	}
	if record.Status == AttemptStatusFailed {
		// The launcher and WorkList may both observe the same pre-invocation
		// error. The second fence is an idempotent replay of the first exact
		// failure, not a reason to install a watcher behind a terminal item.
		return s.failAttemptLocked(id, claimID, runErr, false)
	}
	if record.Status != AttemptStatusActive {
		return &errConflict{msg: fmt.Sprintf("attempt %s changed before the pre-invocation fence", id)}
	}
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
	if err := validateAttemptLifecycleRecord(record); err != nil {
		return err
	}
	if claimID != "" && claimID != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", id)}
	}
	if runErr == nil {
		runErr = errors.New("the runtime dispatch failed")
	}
	if requireExpired {
		if (record.Status == AttemptStatusActive && attemptRemoteStopRequired(record)) || attemptRemoteStopPending(record) {
			return &errConflict{msg: fmt.Sprintf("attempt %s has a remote session that must be stopped before expiry recovery", id)}
		}
		if record.ClaimExpiresAt == "" {
			return &errConflict{msg: fmt.Sprintf("attempt %s has no claim expiry to fence", id)}
		}
		expiry, err := time.Parse(time.RFC3339Nano, record.ClaimExpiresAt)
		if err == nil && s.now().Before(expiry) {
			return &errConflict{msg: fmt.Sprintf("attempt %s claim was renewed", id)}
		}
	}
	completion := AttemptCompletion{AttemptID: id, ClaimID: record.ClaimID, Status: AttemptStatusFailed, Error: runErr.Error(), LogLocation: record.LogLocation}
	digest, digestErr := attemptCompletionDigest(completion)
	if digestErr != nil {
		return digestErr
	}
	key := expectedAttemptCompletionKey(record.AttemptID, record.ClaimID)
	if record.Status != AttemptStatusActive {
		if record.Status == AttemptStatusDone || record.Status == AttemptStatusFailed {
			if err := recordedCompletionMatches(record, completion, key, digest); err != nil {
				return err
			}
			return nil
		}
		return &errConflict{msg: fmt.Sprintf("attempt %s is already %s", id, record.Status)}
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	record.Status = AttemptStatusFailed
	record.CompletedAt = now
	record.UpdatedAt = now
	record.Completion = &completion
	record.CompletionKey = key
	record.CompletionHash = digest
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
	if err := validateAttemptLifecycleRecord(record); err != nil {
		return err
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
	if record.RemoteStopState != AttemptRemoteStopPending {
		record.RemoteStopState = AttemptRemoteStopNotRequired
		if attemptInvocationAmbiguous(record) {
			record.RemoteStopState = AttemptRemoteStopPending
		}
	}
	record.Revision++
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
		// Active and pending-stop views are disjoint. A pending stop is
		// recovered through PendingAttemptStops exactly once, even when an
		// older row also carries a nonterminal or explicit pending status.
		if attemptRemoteStopPending(record) {
			continue
		}
		if record.Status == AttemptStatusActive || !IsAttemptTerminal(record.Status) {
			out = append(out, record)
		}
	}
	return out, nil
}

// PendingAttemptStops returns aborted rows whose remote termination still
// needs confirmation. They remain visible to recovery even though their local
// abort status is terminal for completion purposes.
func (s *MemoryAttemptStore) PendingAttemptStops(context.Context) ([]AttemptRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]AttemptRecord, 0)
	for _, record := range s.records {
		if attemptRemoteStopPending(record) {
			out = append(out, record)
		}
	}
	return out, nil
}

// ConfirmAttemptStop conditionally completes the durable side of a remote
// stop. Repeating a confirmed transition is idempotent and never changes the
// attempt or claim identity.
func (s *MemoryAttemptStore) ConfirmAttemptStop(_ context.Context, itemID, attemptID, claimID string) (AttemptRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[attemptID]
	if !ok || record.ItemID != itemID {
		return AttemptRecord{}, &errMissing{msg: fmt.Sprintf("the factory carries no attempt with id %q", attemptID)}
	}
	if err := validateAttemptLifecycleRecord(record); err != nil {
		return AttemptRecord{}, err
	}
	if claimID == "" || claimID != record.ClaimID {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", attemptID)}
	}
	if record.RemoteStopState == AttemptRemoteStopConfirmed || record.RemoteStopState == AttemptRemoteStopNotRequired {
		return record, nil
	}
	if !attemptRemoteStopPending(record) {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s has no pending remote stop", attemptID)}
	}
	// Pending intent, rather than the local status, owns confirmation. This
	// also reconciles legacy removed/completed rows that still name a remote
	// stop as pending.
	record.RemoteStopState = AttemptRemoteStopConfirmed
	record.Revision++
	record.UpdatedAt = s.now().UTC().Format(time.RFC3339Nano)
	s.records[attemptID] = record
	return record, nil
}

func (s *MemoryAttemptStore) ReadAttemptLog(_ context.Context, record AttemptRecord) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if record.LogLocation != "" {
		// An S3 location is not a local path in the memory store. Do not fall
		// back to a stale relative key when the exact object is unavailable.
		if strings.HasPrefix(record.LogLocation, "s3://") {
			if body, ok := s.logs[record.LogLocation]; ok {
				return body, true, nil
			}
			return "", false, nil
		}
		if s.trustedLocalLogRootErr != nil {
			return "", false, s.trustedLocalLogRootErr
		}
		path, err := trustedLocalAttemptLogPath(s.trustedLocalLogRoot, record.LogLocation)
		if err != nil {
			return "", false, err
		}
		if body, ok := s.logs[record.LogLocation]; ok {
			return body, true, nil
		}
		data, err := os.ReadFile(path)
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
