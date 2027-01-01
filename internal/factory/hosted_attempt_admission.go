package factory

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
)

// completeHostedAttempt keeps the store's completion transaction as the first
// step. AgentCore workflow chaining is a second, explicit admission through
// BeginAttempt; it is never a plain outbox write and is never acknowledged
// before that attempt and its running intent are durable.
func (s *DynamoDurableState) completeHostedAttempt(ctx context.Context, id, credential string, completion AttemptCompletion, key string, keyed bool) (AttemptRecord, error) {
	var record AttemptRecord
	var err error
	if keyed {
		record, err = s.attempts.CompleteAttemptWithIdempotencyKey(ctx, id, credential, completion, key)
	} else {
		record, err = s.attempts.CompleteAttempt(ctx, id, credential, completion)
	}
	if err != nil {
		if s.dispatch == DispatchAgentcore && isExpectedHostedCompletionReplayError(err) {
			// CompleteAttempt authenticates before its terminal conflict checks.
			// Check the supplied credential again at this trust boundary so a
			// replay can never turn an authorization failure into a success.
			if authErr := s.attempts.ValidateAttemptCredential(ctx, id, credential); authErr != nil {
				return record, authErr
			}
			if replay, replayed, replayErr := s.replayHostedCompletion(ctx, id, credential, completion, key, keyed); replayErr != nil {
				return record, errors.Join(err, replayErr)
			} else if replayed {
				return replay, nil
			}
		}
		// Authorization, validation and transport errors are never converted
		// into success by the hosted workflow replay path.
		return record, err
	}
	if attemptRemoteStopPending(record) {
		return record, &errConflict{msg: fmt.Sprintf("attempt %s is waiting for exact-session stop confirmation", id)}
	}
	if s.dispatch == DispatchAgentcore {
		if err := s.admitHostedWorkflowAttempt(ctx, record, "workflow:"+record.AttemptID); err != nil {
			return record, err
		}
	}
	return record, nil
}

// isExpectedHostedCompletionReplayError identifies the store conflicts for
// which an exact terminal replay is meaningful: a replacement won the race, or
// a conditional transaction changed the durable state. Other errors, including
// authorization, validation and transport failures, must be returned unchanged.
func isExpectedHostedCompletionReplayError(err error) bool {
	var unauthorized *errUnauthorized
	var invalid *errInvalid
	var missing *errMissing
	if errors.As(err, &unauthorized) || errors.As(err, &invalid) || errors.As(err, &missing) {
		return false
	}
	if isConditionalTransactionError(err) {
		return true
	}
	var conflict *errConflict
	if !errors.As(err, &conflict) {
		return false
	}
	message := conflict.msg
	return strings.Contains(message, "has been replaced by a newer attempt") ||
		strings.Contains(message, "durable factory state changed while the request was being applied") ||
		strings.Contains(message, "is no longer the active claimed dispatch")
}

// replayHostedCompletion recognizes an identical terminal delivery after the
// next workflow attempt has already been admitted. The store's replacement
// fence still applies to every different completion; only the exact recorded
// body can replay the original acknowledgement.
func (s *DynamoDurableState) replayHostedCompletion(ctx context.Context, id, credential string, completion AttemptCompletion, key string, keyed bool) (AttemptRecord, bool, error) {
	// The HTTP route authenticates before dispatch, but this method is also the
	// durable factory-store boundary. A terminal retry must never become an
	// unauthenticated acknowledgement merely because the first completion
	// committed and the ordinary mutation now returns a replacement conflict.
	if err := s.attempts.ValidateAttemptCredential(ctx, id, credential); err != nil {
		return AttemptRecord{}, false, err
	}
	record, err := s.attempts.GetAttempt(ctx, id)
	if err != nil {
		return AttemptRecord{}, false, err
	}
	if record.Status != AttemptStatusDone || record.Completion == nil || attemptRemoteStopPending(record) {
		return AttemptRecord{}, false, nil
	}
	if completion.AttemptID != "" && completion.AttemptID != id {
		return AttemptRecord{}, false, nil
	}
	normalized, err := completion.normalized()
	if err != nil {
		return AttemptRecord{}, false, nil
	}
	normalized.AttemptID = id
	if normalized.Status != AttemptStatusDone || normalized.ClaimID != record.ClaimID {
		return AttemptRecord{}, false, nil
	}
	if record.Completion.AttemptID != "" && record.Completion.AttemptID != id ||
		record.Completion.ClaimID != "" && record.Completion.ClaimID != record.ClaimID ||
		record.Completion.Claim != "" && record.Completion.Claim != record.ClaimID {
		return AttemptRecord{}, false, nil
	}
	deliveryKey := expectedAttemptCompletionKey(id, record.ClaimID)
	if keyed && key != deliveryKey {
		return AttemptRecord{}, false, nil
	}
	digest, err := attemptCompletionDigest(normalized)
	if err != nil || recordedCompletionMatches(record, normalized, deliveryKey, digest) != nil {
		return AttemptRecord{}, false, nil
	}
	fenced, err := s.attempts.attemptFenced(ctx, record.ItemID)
	if err != nil {
		return AttemptRecord{}, false, err
	}
	if fenced {
		return AttemptRecord{}, false, nil
	}

	hasNextWorkflowStep := record.Dispatch.workflowOrDefault(s.defaultWorkflow) != "" && nextPendingIndex(record.State.Steps) >= 0
	if hasNextWorkflowStep {
		allowed, err := s.hostedWorkflowReplayChainAllowed(ctx, record)
		if err != nil {
			return AttemptRecord{}, false, err
		}
		if !allowed {
			return AttemptRecord{}, false, nil
		}
	}
	if !hasNextWorkflowStep {
		// Without the expected workflow child there is no reason to bypass the
		// store's replacement fence. An unrelated newer attempt must still make
		// this completion a stale conflict rather than an acknowledged replay.
		replaced, err := s.attempts.replacementAttemptExists(ctx, record)
		if err != nil {
			return AttemptRecord{}, false, err
		}
		if replaced {
			return AttemptRecord{}, false, nil
		}
	}

	// A workflow replay is an acknowledgement only when the deterministic next
	// admission is durable and has exactly the same authored item, effective
	// launch and step as the completed record. In particular, a session ID alone
	// is not proof: it must not make different work look like a committed replay.
	if hasNextWorkflowStep {
		sessionID := deterministicAgentcoreSessionID("workflow:" + record.AttemptID)
		existing, found, findErr := s.attempts.attemptForSession(ctx, record.ItemID, sessionID)
		if findErr != nil {
			return AttemptRecord{}, false, findErr
		}
		if found {
			// A done or failed child is a normal workflow outcome, not a
			// replacement. Aborted, removed and remotely stopped children remain
			// fences; the exact admission identity is checked below.
			if !hostedWorkflowReplayStatusAllowed(existing) {
				return AttemptRecord{}, false, nil
			}
			matches, matchErr := s.hostedWorkflowReplayMatches(record, existing)
			if matchErr != nil {
				return AttemptRecord{}, false, matchErr
			}
			if !matches {
				return AttemptRecord{}, false, &errConflict{msg: fmt.Sprintf("the deterministic workflow replay for attempt %s does not match its next admission", record.AttemptID)}
			}
			return record, true, nil
		}
		replaced, replaceErr := s.attempts.replacementAttemptExists(ctx, record)
		if replaceErr != nil {
			return AttemptRecord{}, false, replaceErr
		}
		if replaced {
			// A replacement without the exact deterministic next attempt is not
			// proof that this completion admitted its workflow successor.
			return AttemptRecord{}, false, &errConflict{msg: fmt.Sprintf("attempt %s was replaced before its workflow next admission", record.AttemptID)}
		}
		if err := s.admitHostedWorkflowAttempt(ctx, record, "workflow:"+record.AttemptID); err != nil {
			// Do not hide a lost response or another transport/validation error.
			// A later delivery can find the exact durable admission and replay it.
			return AttemptRecord{}, false, err
		}
		// BeginAttempt has committed the attempt. Verify its identity before
		// acknowledging the original completion rather than trusting a session
		// key alone.
		existing, found, findErr = s.attempts.attemptForSession(ctx, record.ItemID, sessionID)
		if findErr != nil {
			return AttemptRecord{}, false, findErr
		}
		if !found {
			return AttemptRecord{}, false, fmt.Errorf("the hosted workflow next attempt for %s was not durable", record.AttemptID)
		}
		if !hostedWorkflowReplayStatusAllowed(existing) {
			return AttemptRecord{}, false, nil
		}
		matches, matchErr := s.hostedWorkflowReplayMatches(record, existing)
		if matchErr != nil {
			return AttemptRecord{}, false, matchErr
		}
		if !matches {
			return AttemptRecord{}, false, &errConflict{msg: fmt.Sprintf("the hosted workflow next attempt for %s has a different admission identity", record.AttemptID)}
		}
	}
	return record, true, nil
}

// hostedWorkflowReplayChainAllowed proves that every later attempt belongs to
// the deterministic workflow successor chain. A failed child's explicit retry
// is not part of that chain and must fence an older parent completion replay.
func (s *DynamoDurableState) hostedWorkflowReplayChainAllowed(ctx context.Context, record AttemptRecord) (bool, error) {
	allowed := map[string]bool{record.AttemptID: true}
	current := record
	for i := 0; i < len(s.workflows)+1; i++ {
		sessionID := deterministicAgentcoreSessionID("workflow:" + current.AttemptID)
		next, found, err := s.attempts.attemptForSession(ctx, record.ItemID, sessionID)
		if err != nil {
			return false, err
		}
		if !found {
			break
		}
		if !hostedWorkflowReplayStatusAllowed(next) {
			return false, nil
		}
		matches, err := s.hostedWorkflowReplayMatches(current, next)
		if err != nil {
			return false, err
		}
		if !matches {
			return false, &errConflict{msg: fmt.Sprintf("the workflow replay for attempt %s does not match its next admission", current.AttemptID)}
		}
		allowed[next.AttemptID] = true
		current = next
		if current.Status != AttemptStatusDone {
			break
		}
	}

	stateRow, found, err := s.attempts.tbl.get(ctx, s.ns, dynamoRowState+record.ItemID)
	if err != nil {
		return false, err
	}
	if found {
		_, owner, _, err := decodeStateRow(stateRow, record.ItemID)
		if err != nil {
			return false, err
		}
		if owner != "" && !allowed[owner] {
			return false, nil
		}
	}

	attemptRows, err := s.attempts.tbl.queryPrefix(ctx, s.ns, dynamoRowAttempt)
	if err != nil {
		return false, err
	}
	for _, row := range attemptRows {
		other, err := s.attempts.decodeAttemptRow(row, attemptRowKey(row))
		if err != nil {
			return false, err
		}
		if other.ItemID != record.ItemID || allowed[other.AttemptID] {
			continue
		}
		if other.Status == AttemptStatusActive || attemptRemoteStopPending(other) || !IsAttemptTerminal(other.Status) ||
			attemptReplacementLater(other.CreatedAt, other.UpdatedAt, record.CreatedAt, record.UpdatedAt) {
			return false, nil
		}
	}

	outboxRows, err := s.attempts.tbl.queryPrefix(ctx, s.ns, dynamoRowOutbox)
	if err != nil {
		return false, err
	}
	for _, row := range outboxRows {
		intent, err := durableIntentFromRow(row)
		if err != nil {
			return false, err
		}
		if intent.ItemID != record.ItemID || intent.Operation != OutboxOperationDispatch || !intent.Dispatch || allowed[intent.AttemptID] {
			continue
		}
		status := attrStr(row, "status")
		switch status {
		case OutboxStatusPending, OutboxStatusRunning, OutboxStatusClaiming, OutboxStatusAborting:
			return false, nil
		case OutboxStatusDone, OutboxStatusFailed, OutboxStatusAborted, OutboxStatusRemoved:
			if attemptReplacementLater(intent.CreatedAt, attrStr(row, "updatedAt"), record.CreatedAt, record.UpdatedAt) {
				return false, nil
			}
		default:
			return false, fmt.Errorf("the outbox row for attempt %s has unknown status %q", intent.AttemptID, status)
		}
	}
	return true, nil
}

func hostedWorkflowReplayStatusAllowed(record AttemptRecord) bool {
	if attemptRemoteStopPending(record) {
		return false
	}
	switch record.Status {
	case AttemptStatusActive, AttemptStatusDone, AttemptStatusFailed:
		return true
	default:
		return false
	}
}

// hostedWorkflowReplayMatches reconstructs the next admission from the
// completed record's durable workflow snapshot. It deliberately uses that
// snapshot rather than the item's current state, which may already have advanced
// to a later step when an old completion is replayed.
func (s *DynamoDurableState) hostedWorkflowReplayMatches(record, existing AttemptRecord) (bool, error) {
	authored := record.Dispatch.Item.item()
	if authored.ID == "" {
		authored.ID = record.ItemID
	}
	launch := authored
	if record.Dispatch.Launch != nil {
		launch = record.Dispatch.Launch.item()
	}
	workflowItem := authored
	workflowItem.Context = launch.Context
	if workflowItem.Workflow == "" && launch.Workflow != "" {
		workflowItem.Workflow = launch.Workflow
	}
	if workflowItem.DefinitionSnapshot == nil && launch.DefinitionSnapshot != nil {
		workflowItem.DefinitionSnapshot = cloneWorkflowDefinitionSnapshotPtr(launch.DefinitionSnapshot)
	}
	ds := NewDynamoDurableState(nil, s.ns, s.objects, DurableStateOptions{
		Workflows: s.workflows, WorkflowResolver: s.workflowResolver, ContextResolver: s.contextResolver, DefaultWorkflow: s.defaultWorkflow,
	})
	ds.now = s.now
	nextLaunch, step, stepIndex, _, err := ds.durableWorkflowLaunch(workflowItem, statePointer(record.State, true))
	if err != nil {
		return false, err
	}
	if nextLaunch.ID == "" || stepIndex < 0 {
		return false, fmt.Errorf("the hosted workflow replay for attempt %s has no next admission", record.AttemptID)
	}
	// Hosted admission preserves the effective model from the recorded launch;
	// retain that same rule when reconstructing the expected next launch.
	if launch.Model != "" {
		nextLaunch.Model = launch.Model
	}
	factoryURL := record.FactoryAPIURL
	if factoryURL == "" {
		factoryURL = s.factoryAPIURL
	}
	req := AttemptRequest{
		Item: authored, Launch: nextLaunch.item(), Step: step, StepIndex: stepIndex,
		SessionID:     deterministicAgentcoreSessionID("workflow:" + record.AttemptID),
		FactoryAPIURL: factoryURL, Workflows: s.workflows, ContextResolver: s.contextResolver, HostedAdmission: true,
	}
	if existing.AttemptID == "" || existing.SessionID != req.SessionID ||
		!existing.Dispatch.Async || !existing.Dispatch.Dispatch ||
		!sameAttemptAdmission(existing, req, req.Launch, step, stepIndex) {
		return false, nil
	}
	return true, nil
}

// deterministicAgentcoreSessionID gives hosted workflow chaining a stable
// replay key. If a response is lost after BeginAttempt commits, the next
// delivery reuses the same durable attempt instead of creating a sibling.
func deterministicAgentcoreSessionID(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	b := sum[:16]
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// admitHostedWorkflowAttempt admits only the next pending workflow step after
// a successful custom attempt. Abort deliberately leaves the item in backlog;
// it does not admit another attempt.
func (s *DynamoDurableState) admitHostedWorkflowAttempt(ctx context.Context, record AttemptRecord, seed string) error {
	if record.Status != AttemptStatusDone {
		return nil
	}
	if record.Dispatch.workflowOrDefault(s.defaultWorkflow) == "" || nextPendingIndex(record.State.Steps) < 0 {
		return nil
	}
	authored := record.Dispatch.Item.item()
	if authored.ID == "" {
		authored.ID = record.ItemID
	}
	launch := authored
	if record.Dispatch.Launch != nil {
		launch = record.Dispatch.Launch.item()
	}
	factoryURL := record.FactoryAPIURL
	if factoryURL == "" {
		factoryURL = s.factoryAPIURL
	}
	_, err := s.attempts.BeginAttempt(ctx, AttemptRequest{
		Item: authored, Launch: launch, SessionID: deterministicAgentcoreSessionID(seed),
		FactoryAPIURL: factoryURL, Workflows: s.workflows, ContextResolver: s.contextResolver, HostedAdmission: true,
	})
	return err
}
