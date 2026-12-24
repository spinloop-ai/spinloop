package factory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// attemptRecordRow serialises the durable attempt identity and its completion
// verifier. The document is authoritative; the indexed attributes let the API
// and recovery code find an attempt without scanning every row.
func attemptRecordRow(record AttemptRecord) (map[string]types.AttributeValue, error) {
	doc, err := json.Marshal(record)
	if err != nil {
		return nil, fmt.Errorf("encoding attempt %s: %v", record.AttemptID, err)
	}
	attrs := map[string]types.AttributeValue{
		"id": sAttr(record.ItemID), "itemId": sAttr(record.ItemID),
		"attemptId": sAttr(record.AttemptID), "claimId": sAttr(record.ClaimID),
		"namespace": sAttr(record.Namespace), "status": sAttr(record.Status),
		"doc": sAttr(string(doc)), "createdAt": sAttr(record.CreatedAt),
		"updatedAt": sAttr(record.UpdatedAt), "revision": nAttr(record.Revision),
	}
	if record.ClaimExpiresAt != "" {
		attrs["claimExpiresAt"] = sAttr(record.ClaimExpiresAt)
	}
	if record.CredentialHash != "" {
		attrs["credentialHash"] = sAttr(record.CredentialHash)
	}
	if record.CredentialRef != "" {
		attrs["credentialRef"] = sAttr(record.CredentialRef)
	}
	if record.LogKey != "" {
		attrs["logKey"] = sAttr(record.LogKey)
	}
	if record.LogLocation != "" {
		attrs["logLocation"] = sAttr(record.LogLocation)
	}
	return attrs, nil
}

func attemptRecordFromRow(row map[string]types.AttributeValue) (AttemptRecord, error) {
	var record AttemptRecord
	doc := attrStr(row, "doc")
	if doc == "" {
		return record, fmt.Errorf("the attempt row for %q has no record document", attrStr(row, "attemptId"))
	}
	if err := json.Unmarshal([]byte(doc), &record); err != nil {
		return record, fmt.Errorf("the attempt row for %q is not a record: %v", attrStr(row, "attemptId"), err)
	}
	if attrStr(row, "attemptId") != "" && record.AttemptID != attrStr(row, "attemptId") {
		return record, fmt.Errorf("the attempt row identity does not match its document")
	}
	if attrStr(row, "itemId") != "" && record.ItemID != attrStr(row, "itemId") {
		return record, fmt.Errorf("the attempt row item identity does not match its document")
	}
	if record.AttemptID == "" {
		record.AttemptID = attrStr(row, "attemptId")
	}
	if record.ItemID == "" {
		record.ItemID = attrStr(row, "itemId")
	}
	if record.ClaimID == "" {
		record.ClaimID = attrStr(row, "claimId")
	}
	if record.Status == "" {
		record.Status = attrStr(row, "status")
	}
	if record.Revision == 0 {
		record.Revision = attrNum(row, "revision")
	}
	if record.ClaimExpiresAt == "" {
		record.ClaimExpiresAt = attrStr(row, "claimExpiresAt")
	}
	return record, nil
}

// DynamoAttemptStore implements asynchronous attempts on the same table and
// namespace as the shared factory state. All state transitions are conditional
// DynamoDB transactions; the runtime only ever sees the HTTP completion API.
type DynamoAttemptStore struct {
	tbl       dynamoTable
	ns        string
	objects   logObjectStore
	workflows map[string][]WorkflowStep

	now           func() time.Time
	attemptID     func() (string, error)
	newCredential func() (string, string, error)
	credentials   AttemptCredentialProvider
}

func NewDynamoAttemptStore(tbl dynamoTable, ns string, objects logObjectStore, workflows map[string][]WorkflowStep) *DynamoAttemptStore {
	return &DynamoAttemptStore{
		tbl: tbl, ns: ns, objects: objects, workflows: workflows,
		now: durableClock, attemptID: newDurableAttemptID, newCredential: newAttemptCredential,
	}
}

func (s *DynamoAttemptStore) WithWorkflows(workflows map[string][]WorkflowStep) *DynamoAttemptStore {
	s.workflows = workflows
	return s
}

// WithAttemptCredentialProvider supplies the deployment secret reference used
// to derive each attempt's bearer credential. It is required for DynamoDB
// admission; an unset provider fails before any durable claim is written.
func (s *DynamoAttemptStore) WithAttemptCredentialProvider(provider AttemptCredentialProvider) *DynamoAttemptStore {
	s.credentials = provider
	return s
}

func (s *DynamoAttemptStore) timestamp() string {
	return s.now().UTC().Format(time.RFC3339Nano)
}

func (s *DynamoAttemptStore) transactor() (dynamoTransactor, error) {
	tx, ok := s.tbl.(dynamoTransactor)
	if !ok {
		return nil, fmt.Errorf("asynchronous factory attempts require DynamoDB transactions")
	}
	return tx, nil
}

func (s *DynamoAttemptStore) attemptForSession(ctx context.Context, itemID, sessionID string) (AttemptRecord, bool, error) {
	rows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowAttempt)
	if err != nil {
		return AttemptRecord{}, false, err
	}
	var found AttemptRecord
	foundAny := false
	for _, row := range rows {
		record, err := attemptRecordFromRow(row)
		if err != nil {
			return AttemptRecord{}, false, err
		}
		if record.ItemID != itemID || record.SessionID != sessionID {
			continue
		}
		if foundAny {
			return AttemptRecord{}, false, &errConflict{msg: fmt.Sprintf("item %q has multiple attempts for session %q", itemID, sessionID)}
		}
		found, foundAny = record, true
	}
	return found, foundAny, nil
}

// BeginAttempt writes a pending dispatch intent, then claims it and writes the
// running item/attempt records in one transaction. No runtime invocation is
// made until both transactions have committed.
func (s *DynamoAttemptStore) BeginAttempt(ctx context.Context, req AttemptRequest) (Attempt, error) {
	if req.Item.ID == "" {
		return Attempt{}, &errInvalid{msg: "an asynchronous attempt needs an item id"}
	}
	tx, err := s.transactor()
	if err != nil {
		return Attempt{}, err
	}
	workflows := req.Workflows
	if workflows == nil {
		workflows = s.workflows
	}
	ds := NewDynamoDurableState(nil, s.ns, s.objects, DurableStateOptions{Workflows: workflows})
	ds.now = s.now
	ds.attemptID = s.attemptID

	stateRow, hasState, err := s.tbl.get(ctx, s.ns, dynamoRowState+req.Item.ID)
	if err != nil {
		return Attempt{}, err
	}
	var current ItemState
	if hasState {
		if err := json.Unmarshal([]byte(attrStr(stateRow, "doc")), &current); err != nil {
			return Attempt{}, fmt.Errorf("reading the item record for %q: %v", req.Item.ID, err)
		}
	}
	if hasState && (current.State == StateDone || current.State == StateFailed) {
		return Attempt{}, &errConflict{msg: fmt.Sprintf("item %q is already %s and cannot be dispatched", req.Item.ID, current.State)}
	}

	launch := req.Launch
	if launch.ID == "" {
		launch = req.Item
	}
	step := req.Step
	stepIndex := req.StepIndex
	var launchPointer *DispatchItem
	if req.Item.Workflow != "" {
		canonicalLaunch, canonicalStep, canonicalIndex, _, err := ds.durableWorkflowLaunch(req.Item, statePointer(current, hasState))
		if err != nil {
			return Attempt{}, err
		}
		if canonicalLaunch.ID == "" || canonicalIndex < 0 {
			return Attempt{}, &errConflict{msg: fmt.Sprintf("item %q has no pending workflow step", req.Item.ID)}
		}
		if step != "" && step != canonicalStep || stepIndex != canonicalIndex && req.Step != "" {
			return Attempt{}, &errConflict{msg: fmt.Sprintf("item %q attempt names a stale workflow step", req.Item.ID)}
		}
		launch = canonicalLaunch.item()
		step = canonicalStep
		stepIndex = canonicalIndex
		launchDispatch := dispatchItemFromItem(launch)
		launchPointer = &launchDispatch
	} else {
		step = ""
		stepIndex = -1
		if launch.ID != "" && launch.ID != req.Item.ID {
			return Attempt{}, &errInvalid{msg: fmt.Sprintf("launch item %q does not match authored item %q", launch.ID, req.Item.ID)}
		}
		if launch.Workflow != "" && launch.Workflow != req.Item.Workflow {
			return Attempt{}, &errInvalid{msg: fmt.Sprintf("launch workflow %q does not match authored item %q", launch.Workflow, req.Item.Workflow)}
		}
		// Keep the authored item as the stale-intent fence. The effective
		// launch (including an AgentCore model override) is carried separately
		// and is never substituted for the authored row.
		launchDispatch := dispatchItemFromItem(launch)
		launchPointer = &launchDispatch
	}

	if req.SessionID != "" {
		existing, found, err := s.attemptForSession(ctx, req.Item.ID, req.SessionID)
		if err != nil {
			return Attempt{}, err
		}
		if found {
			if !sameAttemptAdmission(existing, req, launch, step, stepIndex) {
				return Attempt{}, &errConflict{msg: fmt.Sprintf("session %q was already used for different work on item %q", req.SessionID, req.Item.ID)}
			}
			if existing.Status != AttemptStatusActive {
				return Attempt{}, &errConflict{msg: fmt.Sprintf("attempt %s for session %q is already %s", existing.AttemptID, req.SessionID, existing.Status)}
			}
			if s.credentials == nil {
				return Attempt{}, fmt.Errorf("the asynchronous attempt credential provider is not configured; redeploy the custom runtime and restart the factory")
			}
			credential, credentialRef, err := s.credentials.Credential(ctx, existing.AttemptID)
			if err != nil {
				return Attempt{}, fmt.Errorf("providing the attempt credential: %v", err)
			}
			if credential == "" || credentialRef == "" {
				return Attempt{}, fmt.Errorf("the attempt credential provider returned an incomplete credential")
			}
			return Attempt{AttemptRecord: existing, Credential: credential, Reused: true}, nil
		}
	}

	intent, err := ds.newIntent(req.Item, OutboxOperationDispatch, "", statePointer(current, hasState), launchPointer)
	if err != nil {
		return Attempt{}, err
	}
	intent.Async = true
	intent.Step = step
	if step != "" {
		intent.StepIndex = &stepIndex
	}
	now := intent.CreatedAt
	if req.SessionID == "" {
		req.SessionID, err = newAgentcoreSessionID()
		if err != nil {
			return Attempt{}, err
		}
	}
	if s.credentials == nil {
		return Attempt{}, fmt.Errorf("the asynchronous attempt credential provider is not configured; redeploy the custom runtime and restart the factory")
	}
	credential, credentialRef, err := s.credentials.Credential(ctx, intent.AttemptID)
	if err != nil {
		return Attempt{}, fmt.Errorf("providing the attempt credential: %v", err)
	}
	if credential == "" || credentialRef == "" {
		return Attempt{}, fmt.Errorf("the attempt credential provider returned an incomplete credential")
	}
	hash := attemptCredentialHash(credential)
	logKey := req.LogKey
	if logKey == "" {
		// The Runtime V2 scaffold writes one transcript per attempt under the
		// configured log prefix. logObjectStore already carries that prefix, so
		// the durable key is relative to it.
		logKey = "attempts/" + url.PathEscape(intent.AttemptID) + "/transcript.json"
	}
	record := AttemptRecord{
		Version: 1, Namespace: s.ns, ItemID: req.Item.ID, AttemptID: intent.AttemptID,
		SessionID: req.SessionID, Step: step, Dispatch: intent,
		Status: AttemptStatusActive, Revision: 1, InvocationState: AttemptInvocationClaimed,
		ClaimExpiresAt: s.now().Add(AttemptClaimLease).UTC().Format(time.RFC3339Nano),
		CredentialHash: hash, CredentialRef: credentialRef,
		FactoryAPIURL: req.FactoryAPIURL, LogKey: logKey, LogLocation: req.LogLocation,
		CreatedAt: now, UpdatedAt: now,
	}
	if step != "" {
		record.StepIndex = &stepIndex
	}
	// There is no pending-row transaction before this one. The running
	// outbox intent, item record, claim and attempt record commit together,
	// so a stream consumer can never observe an async intent that Fargate
	// could start before the custom runtime has been invoked.
	spec := fargateLaunchSpec{
		ItemID: req.Item.ID, AttemptID: intent.AttemptID, SessionID: req.SessionID,
		AttemptRecord: &record, CreateIntent: true,
	}
	run, err := beginHostedFargateRun(ctx, tx, s.tbl, s.ns, intent, spec, workflows)
	if err != nil {
		return Attempt{}, err
	}
	record.ClaimID = run.claimID
	record.State = run.state
	record.UpdatedAt = now
	return Attempt{AttemptRecord: record, Credential: credential}, nil
}

// cleanupPending removes only a pending row that this begin did not claim. If
// another recovery claimed it first, the condition fails and the row is left
// alone; this is what makes a lost response safe to retry.
func (s *DynamoAttemptStore) cleanupPending(ctx context.Context, tx dynamoTransactor, attemptID string) error {
	write := durableWrite{
		delete: true, kind: dynamoRowOutbox + attemptID,
		condition: "#s = :pending", names: map[string]string{"#s": "status"},
		values: map[string]types.AttributeValue{":pending": sAttr(OutboxStatusPending)},
	}
	if err := tx.transact(ctx, s.ns, []durableWrite{write}); err != nil {
		return durableConditionalConflict(err)
	}
	return nil
}

func (s *DynamoAttemptStore) beginFailure(ctx context.Context, tx dynamoTransactor, attemptID string, cause error) error {
	if cleanupErr := s.cleanupPending(ctx, tx, attemptID); cleanupErr != nil {
		return errors.Join(cause, cleanupErr)
	}
	return cause
}

func (s *DynamoAttemptStore) GetAttempt(ctx context.Context, id string) (AttemptRecord, error) {
	row, found, err := s.tbl.get(ctx, s.ns, dynamoRowAttempt+id)
	if err != nil {
		return AttemptRecord{}, err
	}
	if !found {
		return AttemptRecord{}, &errMissing{msg: fmt.Sprintf("the factory carries no attempt with id %q", id)}
	}
	return attemptRecordFromRow(row)
}

func (s *DynamoAttemptStore) ValidateAttemptCredential(ctx context.Context, id, credential string) error {
	record, err := s.GetAttempt(ctx, id)
	if err != nil {
		return err
	}
	if !attemptCredentialMatches(record.CredentialHash, credential) {
		return &errUnauthorized{msg: "missing or invalid attempt-scoped credential"}
	}
	return nil
}

func (s *DynamoAttemptStore) updateInvocation(ctx context.Context, id, claimID, state, credential string, authenticate bool) error {
	record, err := s.GetAttempt(ctx, id)
	if err != nil {
		return err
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
	previousUpdatedAt := record.UpdatedAt
	previousRevision := record.Revision
	record.Revision = previousRevision + 1
	record.InvocationState = state
	record.ClaimExpiresAt = s.now().Add(AttemptClaimLease).UTC().Format(time.RFC3339Nano)
	record.UpdatedAt = s.timestamp()
	attrs, err := attemptRecordRow(record)
	if err != nil {
		return err
	}
	tx, err := s.transactor()
	if err != nil {
		return err
	}
	write := durableWrite{
		kind: dynamoRowAttempt + id, attrs: attrs,
		condition: "#s = :active AND #claim = :claim",
		names:     map[string]string{"#s": "status", "#claim": "claimId"},
		values: map[string]types.AttributeValue{
			":active": sAttr(AttemptStatusActive), ":claim": sAttr(record.ClaimID),
		},
	}
	if previousUpdatedAt != "" {
		write.condition += " AND #updated = :updated"
		write.names["#updated"] = "updatedAt"
		write.values[":updated"] = sAttr(previousUpdatedAt)
	}
	// The revision is the optimistic-concurrency token. The attribute_not_exists
	// branch admits pre-revision rows once; after the first writer commits, a
	// stale writer cannot pass with the same coarse timestamp.
	write.condition += " AND (attribute_not_exists(#revision) OR #revision = :revision)"
	write.names["#revision"] = "revision"
	write.values[":revision"] = nAttr(previousRevision)
	if err := tx.transact(ctx, s.ns, []durableWrite{write}); err != nil {
		return durableConditionalConflict(err)
	}
	return nil
}

func (s *DynamoAttemptStore) MarkAttemptInvoking(ctx context.Context, id, claimID string) error {
	return s.updateInvocation(ctx, id, claimID, AttemptInvocationInvoking, "", false)
}

func (s *DynamoAttemptStore) MarkAttemptAccepted(ctx context.Context, id, claimID string) error {
	return s.updateInvocation(ctx, id, claimID, AttemptInvocationAccepted, "", false)
}

func (s *DynamoAttemptStore) HeartbeatAttempt(ctx context.Context, id, claimID, credential string) error {
	record, err := s.GetAttempt(ctx, id)
	if err != nil {
		return err
	}
	if claimID == "" || claimID != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", id)}
	}
	return s.updateInvocation(ctx, id, claimID, record.InvocationState, credential, true)
}

func (s *DynamoAttemptStore) replacementAttemptExists(ctx context.Context, record AttemptRecord) (bool, error) {
	stateRow, found, err := s.tbl.get(ctx, s.ns, dynamoRowState+record.ItemID)
	if err != nil {
		return false, err
	}
	if found && attrStr(stateRow, "attemptId") != "" && attrStr(stateRow, "attemptId") != record.AttemptID {
		return true, nil
	}
	rows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowOutbox)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		intent, err := durableIntentFromRow(row)
		if err != nil {
			return false, err
		}
		if intent.ItemID != record.ItemID || intent.Operation != OutboxOperationDispatch || !intent.Dispatch {
			// Priority and abort-control intents are not replacement attempts.
			continue
		}
		attemptID := intent.AttemptID
		if attemptID == "" || attemptID == record.AttemptID {
			continue
		}
		switch attrStr(row, "status") {
		case OutboxStatusPending, OutboxStatusRunning, OutboxStatusClaiming, OutboxStatusAborting:
			return true, nil
		}
	}
	return false, nil
}

func (s *DynamoAttemptStore) CompleteAttempt(ctx context.Context, id, credential string, completion AttemptCompletion) (AttemptRecord, error) {
	return s.complete(ctx, id, credential, completion, true)
}

func (s *DynamoAttemptStore) FailAttempt(ctx context.Context, id, claimID string, runErr error) error {
	if runErr == nil {
		runErr = errors.New("the runtime dispatch failed")
	}
	_, err := s.complete(ctx, id, "", AttemptCompletion{
		ClaimID: claimID, Status: AttemptStatusFailed, Error: runErr.Error(),
	}, false)
	return err
}

// FailExpiredAttempt is the recovery-only fence for an expired claim. The
// caller supplies the expiry it observed; the transaction must still match both
// that expiry and its revision, so a concurrent heartbeat makes recovery retry.
func (s *DynamoAttemptStore) FailExpiredAttempt(ctx context.Context, id, claimID string, runErr error) error {
	record, err := s.GetAttempt(ctx, id)
	if err != nil {
		return err
	}
	if claimID != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", id)}
	}
	if record.ClaimExpiresAt == "" {
		return &errConflict{msg: fmt.Sprintf("attempt %s has no claim expiry to fence", id)}
	}
	expiry, parseErr := time.Parse(time.RFC3339Nano, record.ClaimExpiresAt)
	if parseErr == nil && s.now().Before(expiry) {
		return &errConflict{msg: fmt.Sprintf("attempt %s claim was renewed", id)}
	}
	if runErr == nil {
		runErr = errors.New("the attempt claim expired before completion")
	}
	revision := record.Revision
	_, err = s.completeWithOptions(ctx, id, "", AttemptCompletion{
		ClaimID: claimID, Status: AttemptStatusFailed, Error: runErr.Error(),
	}, false, attemptCompletionOptions{expectedAttemptRevision: &revision, expectedClaimExpiry: record.ClaimExpiresAt})
	return err
}

type attemptCompletionOptions struct {
	expectedAttemptRevision *int64
	expectedClaimExpiry     string
}

func (s *DynamoAttemptStore) complete(ctx context.Context, id, credential string, completion AttemptCompletion, authenticate bool) (AttemptRecord, error) {
	return s.completeWithOptions(ctx, id, credential, completion, authenticate, attemptCompletionOptions{})
}

func (s *DynamoAttemptStore) completeWithOptions(ctx context.Context, id, credential string, completion AttemptCompletion, authenticate bool, opts attemptCompletionOptions) (AttemptRecord, error) {
	record, err := s.GetAttempt(ctx, id)
	if err != nil {
		return AttemptRecord{}, err
	}
	if authenticate && !attemptCredentialMatches(record.CredentialHash, credential) {
		return AttemptRecord{}, &errUnauthorized{msg: "missing or invalid attempt-scoped credential"}
	}
	if opts.expectedAttemptRevision == nil {
		revision := record.Revision
		opts.expectedAttemptRevision = &revision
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

	// Removal and abort are fences even when the completion is a retry of a
	// response whose first transaction committed.
	if _, found, err := s.tbl.get(ctx, s.ns, dynamoRowRemoval+record.ItemID); err != nil {
		return AttemptRecord{}, err
	} else if found {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s belongs to a removed item", id)}
	}
	if _, found, err := s.tbl.get(ctx, s.ns, dynamoRowAbort+record.ItemID); err != nil {
		return AttemptRecord{}, err
	} else if found {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s belongs to an item with a pending abort", id)}
	}
	if IsAttemptTerminal(record.Status) {
		if (record.Status == AttemptStatusDone || record.Status == AttemptStatusFailed) && record.Completion != nil && record.Completion.same(normalized) {
			replaced, err := s.replacementAttemptExists(ctx, record)
			if err != nil {
				return AttemptRecord{}, err
			}
			if replaced {
				return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s has been replaced by a newer attempt", id)}
			}
			return record, nil
		}
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s is already %s", id, record.Status)}
	}

	outboxRow, found, err := s.tbl.get(ctx, s.ns, dynamoRowOutbox+id)
	if err != nil {
		return AttemptRecord{}, err
	}
	if !found || attrStr(outboxRow, "status") != OutboxStatusRunning || attrStr(outboxRow, "claimId") != record.ClaimID {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s is no longer the active claimed dispatch", id)}
	}
	stateRow, stateFound, err := s.tbl.get(ctx, s.ns, dynamoRowState+record.ItemID)
	if err != nil {
		return AttemptRecord{}, err
	}
	if !stateFound || attrStr(stateRow, "attemptId") != id {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s no longer owns item %q", id, record.ItemID)}
	}
	var current ItemState
	if err := json.Unmarshal([]byte(attrStr(stateRow, "doc")), &current); err != nil {
		return AttemptRecord{}, fmt.Errorf("reading the item record for %q: %v", record.ItemID, err)
	}
	if current.State != StateRunning {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s cannot complete item %q from state %s", id, record.ItemID, current.State)}
	}
	if current.ClaimID != "" && current.ClaimID != record.ClaimID {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s claim does not match the item's current claim", id)}
	}
	stepIndex := -1
	if record.StepIndex != nil {
		stepIndex = *record.StepIndex
	}
	startedAt := attrStr(stateRow, "updatedAt")
	if startedAt == "" {
		startedAt = record.UpdatedAt
	}
	tx, err := s.transactor()
	if err != nil {
		return AttemptRecord{}, err
	}
	run := &hostedFargateRun{
		intent: record.Dispatch, claimID: record.ClaimID, state: current,
		stateRow: stateRow, hasState: true, stepIndex: stepIndex, startedAt: startedAt,
		workflows: s.workflows, attemptRecord: &record, completion: &normalized,
		expectedAttemptRevision: opts.expectedAttemptRevision, expectedClaimExpiry: opts.expectedClaimExpiry,
	}
	if err := finishHostedFargateRun(ctx, tx, run, completionError(normalized)); err != nil {
		// A lost transaction response is safe to retry: if the same completion
		// is visible, return its recorded success rather than applying it again.
		latest, getErr := s.GetAttempt(context.WithoutCancel(ctx), id)
		if getErr == nil && latest.Completion != nil && latest.Completion.same(normalized) {
			replaced, replacementErr := s.replacementAttemptExists(context.WithoutCancel(ctx), latest)
			if replacementErr != nil {
				return AttemptRecord{}, replacementErr
			}
			if !replaced {
				return latest, nil
			}
		}
		return AttemptRecord{}, durableConditionalConflict(err)
	}
	return s.GetAttempt(context.WithoutCancel(ctx), id)
}

func completionError(completion AttemptCompletion) error {
	if completion.Status != AttemptStatusFailed {
		return nil
	}
	if completion.Error != "" {
		return errors.New(completion.Error)
	}
	return errors.New("the runtime attempt failed")
}

// AbortAttempt writes the abort marker, abort intent, target outbox fence and
// item transition atomically. It does not attempt to terminate a remote agent;
// the durable fence is what prevents a late completion from reviving the item.
func (s *DynamoAttemptStore) AbortAttempt(ctx context.Context, itemID, attemptID, claimID string) error {
	record, err := s.GetAttempt(ctx, attemptID)
	if err != nil {
		return err
	}
	if record.ItemID != itemID {
		return &errMissing{msg: fmt.Sprintf("attempt %s does not belong to item %q", attemptID, itemID)}
	}
	if claimID != "" && claimID != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", attemptID)}
	}
	if IsAttemptTerminal(record.Status) {
		if record.Status == AttemptStatusAborted || record.Status == AttemptStatusRemoved {
			return nil
		}
		return &errConflict{msg: fmt.Sprintf("attempt %s is already %s", attemptID, record.Status)}
	}
	tx, err := s.transactor()
	if err != nil {
		return err
	}
	outboxRow, found, err := s.tbl.get(ctx, s.ns, dynamoRowOutbox+attemptID)
	if err != nil {
		return err
	}
	if !found || attrStr(outboxRow, "status") != OutboxStatusRunning || attrStr(outboxRow, "claimId") != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s is not an active claimed dispatch", attemptID)}
	}
	if _, found, err := s.tbl.get(ctx, s.ns, dynamoRowRemoval+itemID); err != nil {
		return err
	} else if found {
		return &errConflict{msg: fmt.Sprintf("item %q has already been removed", itemID)}
	}
	stateRow, hasState, err := s.tbl.get(ctx, s.ns, dynamoRowState+itemID)
	if err != nil {
		return err
	}
	var current ItemState
	if hasState {
		if err := json.Unmarshal([]byte(attrStr(stateRow, "doc")), &current); err != nil {
			return err
		}
		if currentAttempt := attrStr(stateRow, "attemptId"); currentAttempt != "" && currentAttempt != attemptID {
			return &errConflict{msg: fmt.Sprintf("item %q now belongs to attempt %s", itemID, currentAttempt)}
		}
	}
	controlID, err := s.attemptID()
	if err != nil {
		return err
	}
	now := s.timestamp()
	nextState := cloneItemState(current)
	if hasState && current.State == StateRunning {
		if record.Dispatch.Item.Workflow != "" {
			nextState = backToBacklogLocked(current, record.Step)
		} else {
			nextState = ItemState{}
		}
	}
	record.Status = AttemptStatusAborted
	record.UpdatedAt = now
	record.CompletedAt = now
	record.State = nextState
	record.Completion = &AttemptCompletion{ClaimID: record.ClaimID, Status: AttemptStatusFailed, Error: "the attempt was aborted", LogLocation: record.LogLocation}
	attemptAttrs, err := attemptRecordRow(record)
	if err != nil {
		return err
	}
	attemptWrite := durableWrite{
		kind: dynamoRowAttempt + attemptID, attrs: attemptAttrs,
		condition: "#s = :active AND #claim = :claim",
		names:     map[string]string{"#s": "status", "#claim": "claimId"},
		values:    map[string]types.AttributeValue{":active": sAttr(AttemptStatusActive), ":claim": sAttr(record.ClaimID)},
	}
	targetAttrs := make(map[string]types.AttributeValue, len(outboxRow)+2)
	for name, value := range outboxRow {
		targetAttrs[name] = value
	}
	targetAttrs["status"] = sAttr(OutboxStatusAborted)
	targetAttrs["updatedAt"] = sAttr(now)
	targetAttrs["abortAttemptId"] = sAttr(controlID)
	targetWrite := durableWrite{
		kind: dynamoRowOutbox + attemptID, attrs: targetAttrs,
		condition: "#s = :running AND #claim = :claim",
		names:     map[string]string{"#s": "status", "#claim": "claimId"},
		values:    map[string]types.AttributeValue{":running": sAttr(OutboxStatusRunning), ":claim": sAttr(record.ClaimID)},
	}
	markerAttrs := map[string]types.AttributeValue{
		"id": sAttr(itemID), "requestedAt": sAttr(now), "attemptId": sAttr(controlID),
		"targetAttemptId": sAttr(attemptID),
	}
	condition, names, values := durablePutIfAbsent()
	markerWrite := durableWrite{kind: dynamoRowAbort + itemID, attrs: markerAttrs, condition: condition, names: names, values: values}
	abortIntent := DispatchIntent{
		Version: 1, Namespace: s.ns, ItemID: itemID, AttemptID: controlID,
		TargetAttemptID: attemptID, Operation: OutboxOperationAbort, Dispatch: true,
		Async: record.Dispatch.Async,
		Item:  record.Dispatch.Item, State: statePointer(current, hasState), CreatedAt: now,
	}
	abortAttrs, err := durableIntentRow(abortIntent, OutboxStatusPending)
	if err != nil {
		return err
	}
	condition, names, values = durablePutIfAbsent()
	abortWrite := durableWrite{kind: dynamoRowOutbox + controlID, attrs: abortAttrs, condition: condition, names: names, values: values}
	writes := []durableWrite{attemptWrite, targetWrite, markerWrite, abortWrite, durableRemovalGuard(itemID)}
	if hasState && attrStr(stateRow, "attemptId") == attemptID && current.State == StateRunning {
		if record.Dispatch.Item.Workflow != "" {
			attrs, err := durableStateAttrsPreservingRow(itemID, nextState, now, stateRow)
			if err != nil {
				return err
			}
			stateWrite := durablePutWrite(dynamoRowState+itemID, attrs, stateRow, true)
			durableAttemptCondition(&stateWrite, attemptID)
			writes = append(writes, stateWrite)
		} else {
			stateWrite := durableDeleteWrite(dynamoRowState+itemID, stateRow, true)
			durableAttemptCondition(&stateWrite, attemptID)
			writes = append(writes, stateWrite)
		}
	}
	if err := tx.transact(ctx, s.ns, writes); err != nil {
		return durableConditionalConflict(err)
	}
	return nil
}

// RecoverPending fails custom async intents that were written but never
// claimed. A pending row has not reached InvokeAgentRuntime, so failing it
// cannot duplicate an agent; a concurrent claim wins the conditional write or
// leaves an attempt row for the normal recovery path.
func (s *DynamoAttemptStore) RecoverPending(ctx context.Context) error {
	rows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowOutbox)
	if err != nil {
		return err
	}
	var tx dynamoTransactor
	for _, row := range rows {
		if attrStr(row, "status") != OutboxStatusPending {
			continue
		}
		intent, err := durableIntentFromRow(row)
		if err != nil {
			return err
		}
		if !intent.Async || intent.Operation != OutboxOperationDispatch {
			continue
		}
		if _, found, err := s.tbl.get(ctx, s.ns, dynamoRowAttempt+intent.AttemptID); err != nil {
			return err
		} else if found {
			continue
		}
		attrs, err := durableIntentRow(intent, OutboxStatusFailed)
		if err != nil {
			return err
		}
		attrs["updatedAt"] = sAttr(s.timestamp())
		write := durableWrite{
			kind: dynamoRowOutbox + intent.AttemptID, attrs: attrs,
			condition: "#s = :pending", names: map[string]string{"#s": "status"},
			values: map[string]types.AttributeValue{":pending": sAttr(OutboxStatusPending)},
		}
		if tx == nil {
			tx, err = s.transactor()
			if err != nil {
				return err
			}
		}
		if err := tx.transact(ctx, s.ns, []durableWrite{write}); err != nil {
			if _, conflict := err.(*errConflict); conflict || isConditionalTransactionError(err) {
				continue
			}
			return err
		}
	}
	return nil
}

func (s *DynamoAttemptStore) ActiveAttempts(ctx context.Context) ([]AttemptRecord, error) {
	rows, err := s.tbl.queryPrefix(ctx, s.ns, dynamoRowAttempt)
	if err != nil {
		return nil, err
	}
	out := make([]AttemptRecord, 0)
	for _, row := range rows {
		record, err := attemptRecordFromRow(row)
		if err != nil {
			return nil, err
		}
		if record.Status == AttemptStatusActive {
			// Return every active row, including one whose item/outbox row is
			// inconsistent. Recovery must reconcile it rather than making it
			// invisible and allowing a second invocation.
			out = append(out, record)
		}
	}
	return out, nil
}

func (s *DynamoAttemptStore) ReadAttemptLog(ctx context.Context, record AttemptRecord) (string, bool, error) {
	if record.LogLocation != "" {
		if s.objects != nil {
			if objects, ok := s.objects.(logLocationObjectStore); ok {
				return objects.fetchLocation(ctx, record.LogLocation)
			}
		}
		// A remote exact location cannot be read as a local file. Never fall
		// back to a stale relative key when that exact object is unavailable.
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
	if s.objects != nil && record.LogKey != "" {
		body, ok, err := s.objects.fetch(ctx, record.LogKey)
		if err != nil || ok {
			return body, ok, err
		}
	}
	return "", false, nil
}

// runtimeAttemptLog is the durable final object written by the generated
// runtime. It deliberately contains no credential; the factory derives the
// same attempt credential from its deployment secret when recovering delivery.
type runtimeAttemptLog struct {
	AttemptID          string          `json:"attemptId"`
	Claim              string          `json:"claim"`
	Status             string          `json:"status"`
	Result             json.RawMessage `json:"result"`
	LogLocation        string          `json:"logLocation"`
	WorkspaceCommitted bool            `json:"workspaceCommitted"`
}

// RecoverAttempt completes an attempt whose final transcript exists but whose
// completion request was lost. The log key is attempt-scoped, and both identities
// are checked before the normal conditional completion transaction runs.
func (s *DynamoAttemptStore) RecoverAttempt(ctx context.Context, record AttemptRecord) (AttemptRecord, bool, error) {
	if IsAttemptTerminal(record.Status) || s.credentials == nil {
		return record, false, nil
	}
	body, ok, err := s.ReadAttemptLog(ctx, record)
	if err != nil || !ok {
		return record, false, err
	}
	var log runtimeAttemptLog
	if json.Unmarshal([]byte(body), &log) != nil || log.Status == "" {
		// A non-runtime object at the key is not evidence of completion.
		return record, false, nil
	}
	if log.Status == "staged" || (log.Status == "succeeded" || log.Status == "done" || log.Status == "completed") && !log.WorkspaceCommitted {
		// A pre-sync or otherwise uncommitted transcript is not a final result.
		return record, false, nil
	}
	if log.AttemptID != record.AttemptID || log.Claim != record.ClaimID {
		// Recovery evidence must name the exact attempt and claim. Do not let a
		// malformed or stale object acquire identity from the record.
		return record, false, &errConflict{msg: fmt.Sprintf("attempt %s final log identity does not match", record.AttemptID)}
	}
	location := log.LogLocation
	if location == "" {
		location = record.LogLocation
	}
	if record.LogLocation != "" && location != record.LogLocation {
		return record, false, &errConflict{msg: fmt.Sprintf("attempt %s final log location does not match", record.AttemptID)}
	}
	if location == "" {
		return record, false, nil
	}
	var result any
	if len(log.Result) > 0 {
		if err := json.Unmarshal(log.Result, &result); err != nil {
			return record, false, nil
		}
	}
	completion := AttemptCompletion{
		AttemptID: record.AttemptID, ClaimID: record.ClaimID, Status: log.Status,
		Result: result, LogLocation: location,
	}
	if completion.Status == AttemptStatusFailed {
		if message, ok := result.(string); ok {
			completion.Error = message
		}
	}
	if _, err := completion.normalized(); err != nil {
		return record, false, nil
	}
	credential, _, err := s.credentials.Credential(ctx, record.AttemptID)
	if err != nil {
		return record, false, err
	}
	completed, err := s.complete(ctx, record.AttemptID, credential, completion, true)
	if err != nil {
		return record, false, err
	}
	return completed, true, nil
}
