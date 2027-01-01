package factory

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// updateAttemptInvocationCall performs one conditional hosted call-state
// transition. The revision and expected call state prevent a stale writer from
// overwriting a concurrent completion, abort, heartbeat or another call state.
func (s *DynamoAttemptStore) updateAttemptInvocationCall(
	ctx context.Context, id, claimID, expectedCall, expectedInvocation string,
	requireActive bool,
	eligible func(AttemptRecord, time.Time) (bool, error),
	mutate func(*AttemptRecord, time.Time),
) (AttemptRecord, bool, error) {
	const maxAttempts = 3
	for attempt := 0; attempt < maxAttempts; attempt++ {
		record, err := s.GetAttempt(ctx, id)
		if err != nil {
			return AttemptRecord{}, false, err
		}
		if claimID == "" || claimID != record.ClaimID {
			return AttemptRecord{}, false, &errConflict{msg: fmt.Sprintf("attempt %s claim does not match", id)}
		}
		if expectedCall == "" && record.InvocationCallState != "" ||
			expectedCall != "" && record.InvocationCallState != expectedCall {
			return record, false, nil
		}
		if expectedInvocation != "" && normalizedAttemptInvocationState(record) != expectedInvocation {
			return record, false, nil
		}
		if requireActive && record.Status != AttemptStatusActive {
			return record, false, nil
		}
		if requireActive {
			fenced, err := s.attemptFenced(ctx, record.ItemID)
			if err != nil {
				return AttemptRecord{}, false, err
			}
			if fenced {
				return record, false, nil
			}
		}
		now := s.now()
		if eligible != nil {
			allowed, err := eligible(record, now)
			if err != nil {
				return AttemptRecord{}, false, err
			}
			if !allowed {
				return record, false, nil
			}
		}

		next := record
		mutate(&next, now)
		next.Revision++
		next.UpdatedAt = now.UTC().Format(time.RFC3339Nano)
		attrs, err := attemptRecordRow(next)
		if err != nil {
			return AttemptRecord{}, false, err
		}
		write := durableWrite{
			kind: dynamoRowAttempt + id, attrs: attrs,
			condition: "#claim = :claim",
			names:     map[string]string{"#claim": "claimId"},
			values:    map[string]types.AttributeValue{":claim": sAttr(record.ClaimID)},
		}
		if expectedCall == "" {
			write.condition += " AND (attribute_not_exists(#callState) OR #callState = :empty)"
			write.names["#callState"] = "invocationCallState"
			write.values[":empty"] = sAttr("")
		} else {
			write.condition += " AND #callState = :callState"
			write.names["#callState"] = "invocationCallState"
			write.values[":callState"] = sAttr(expectedCall)
		}
		if expectedInvocation != "" {
			write.condition += " AND #invocation = :invocation"
			write.names["#invocation"] = "invocationState"
			write.values[":invocation"] = sAttr(expectedInvocation)
		}
		if requireActive {
			write.condition += " AND #status = :active"
			write.names["#status"] = "status"
			write.values[":active"] = sAttr(AttemptStatusActive)
		}
		if record.UpdatedAt != "" {
			write.condition += " AND #updated = :updated"
			write.names["#updated"] = "updatedAt"
			write.values[":updated"] = sAttr(record.UpdatedAt)
		}
		write.condition += " AND (attribute_not_exists(#revision) OR #revision = :revision)"
		write.names["#revision"] = "revision"
		write.values[":revision"] = nAttr(record.Revision)
		if eligible != nil {
			// Only lease-checked transitions pin expiry. ReturnAttemptInvocationCall
			// deliberately has no eligible callback and remains writable after a
			// fence or terminal completion so its outcome can be reconciled.
			if record.ClaimExpiresAt != "" {
				write.condition += " AND #claimExpiry = :claimExpiry"
				write.names["#claimExpiry"] = "claimExpiresAt"
				write.values[":claimExpiry"] = sAttr(record.ClaimExpiresAt)
			}
			if record.InvocationCallExpiresAt != "" {
				write.condition += " AND #callExpiry = :callExpiry"
				write.names["#callExpiry"] = "invocationCallExpiresAt"
				write.values[":callExpiry"] = sAttr(record.InvocationCallExpiresAt)
			}
		}
		tx, err := s.transactor()
		if err != nil {
			return AttemptRecord{}, false, err
		}
		writes := []durableWrite{write}
		if requireActive {
			writes = append(writes, durableAbortAbsentGuard(record.ItemID), durableRemovalGuard(record.ItemID))
		}
		err = tx.transact(ctx, s.ns, writes)
		if err == nil {
			return next, true, nil
		}
		var conflict *errConflict
		if !isConditionalTransactionError(err) && !errors.As(err, &conflict) {
			return AttemptRecord{}, false, err
		}
	}
	return AttemptRecord{}, false, &errConflict{msg: fmt.Sprintf("attempt %s call state changed repeatedly", id)}
}

// BeginAttemptInvocationCall marks the single hosted invocation claim as not
// yet attempted and starts its bounded call lease. A false result means another
// delivery, abort, completion or expiry won the transition.
func (s *DynamoAttemptStore) BeginAttemptInvocationCall(ctx context.Context, id, claimID string) (AttemptRecord, bool, error) {
	return s.updateAttemptInvocationCall(ctx, id, claimID, "", AttemptInvocationInvoking, true,
		func(record AttemptRecord, now time.Time) (bool, error) {
			return !attemptLeaseExpired(record, now) && !attemptInvocationCallExpired(record, now), nil
		},
		func(record *AttemptRecord, now time.Time) {
			now = now.UTC()
			record.InvocationCallState = AttemptInvocationCallNotAttempted
			record.InvocationCallStartedAt = now.Format(time.RFC3339Nano)
			record.InvocationCallExpiresAt = now.Add(agentcoreInvokeTimeout).Format(time.RFC3339Nano)
			record.InvocationCallReturnedAt = ""
			record.InvocationCallOutcome = ""
		})
}

// MarkAttemptInvocationAttempted is the single-winner transition immediately
// before InvokeAgentRuntime. Once it wins, recovery must treat the session as
// potentially remote even if the process dies before the AWS call returns.
func (s *DynamoAttemptStore) MarkAttemptInvocationAttempted(ctx context.Context, id, claimID string) (AttemptRecord, bool, error) {
	return s.updateAttemptInvocationCall(ctx, id, claimID, AttemptInvocationCallNotAttempted, AttemptInvocationInvoking, true,
		func(record AttemptRecord, now time.Time) (bool, error) {
			return !attemptLeaseExpired(record, now) && !attemptInvocationCallExpired(record, now), nil
		},
		func(record *AttemptRecord, now time.Time) {
			now = now.UTC()
			record.InvocationCallState = AttemptInvocationCallAttempted
			record.InvocationCallExpiresAt = now.Add(agentcoreInvokeTimeout).Format(time.RFC3339Nano)
			record.InvocationCallOutcome = ""
		})
}

// ReturnAttemptInvocationCall records that the local AWS call returned. It is
// allowed after abort or terminal completion so reconciliation can still finish.
func (s *DynamoAttemptStore) ReturnAttemptInvocationCall(ctx context.Context, id, claimID, outcome string) (AttemptRecord, error) {
	if outcome != AttemptInvocationCallAccepted && outcome != AttemptInvocationCallFailed {
		return AttemptRecord{}, &errConflict{msg: fmt.Sprintf("attempt %s has invalid invocation call outcome %q", id, outcome)}
	}
	record, changed, err := s.updateAttemptInvocationCall(ctx, id, claimID, AttemptInvocationCallAttempted, "", false, nil,
		func(record *AttemptRecord, now time.Time) {
			record.InvocationCallState = AttemptInvocationCallReturned
			record.InvocationCallReturnedAt = now.UTC().Format(time.RFC3339Nano)
			record.InvocationCallOutcome = outcome
		})
	if err != nil {
		return AttemptRecord{}, err
	}
	if changed {
		return record, nil
	}
	if record.InvocationCallState == AttemptInvocationCallReturned && record.InvocationCallOutcome == outcome {
		return record, nil
	}
	return record, &errConflict{msg: fmt.Sprintf("attempt %s invocation call is not in the expected state", id)}
}

// RenewAttemptInvocationCall keeps a live hosted AWS call ahead of expiry. A
// returned, terminal, fenced or expired call is not renewed.
// SkipAttemptRemoteStop confirms that a hosted claim was never attempted. The
// conditional revision and pending-state checks make a lost response retryable
// without allowing a confirmed stop to be reopened.
func (s *DynamoAttemptStore) SkipAttemptRemoteStop(ctx context.Context, itemID, attemptID, claimID string) error {
	record, err := s.GetAttempt(ctx, attemptID)
	if err != nil {
		return err
	}
	if record.ItemID != itemID || claimID == "" || claimID != record.ClaimID {
		return &errConflict{msg: fmt.Sprintf("attempt %s identity does not match", attemptID)}
	}
	if record.RemoteStopState == AttemptRemoteStopConfirmed || record.RemoteStopState == AttemptRemoteStopNotRequired {
		return nil
	}
	if !attemptRemoteStopPending(record) {
		return &errConflict{msg: fmt.Sprintf("attempt %s has no pending remote stop", attemptID)}
	}
	previousRevision := record.Revision
	previousUpdatedAt := record.UpdatedAt
	previousRemoteStopState := record.RemoteStopState
	record.RemoteStopState = AttemptRemoteStopNotRequired
	record.Revision++
	record.UpdatedAt = s.timestamp()
	attrs, err := attemptRecordRow(record)
	if err != nil {
		return err
	}
	remoteCondition := "#remote = :pending"
	values := map[string]types.AttributeValue{
		":claim": sAttr(claimID), ":revision": nAttr(previousRevision), ":pending": sAttr(AttemptRemoteStopPending),
	}
	if previousRemoteStopState == "" {
		remoteCondition = "(attribute_not_exists(#remote) OR #remote = :empty)"
		values[":empty"] = sAttr("")
	}
	write := durableWrite{
		kind: dynamoRowAttempt + attemptID, attrs: attrs,
		condition: "#claim = :claim AND " + remoteCondition + " AND (attribute_not_exists(#revision) OR #revision = :revision)",
		names:     map[string]string{"#claim": "claimId", "#remote": "remoteStopState", "#revision": "revision"},
		values:    values,
	}
	if previousUpdatedAt != "" {
		write.condition += " AND #updated = :updated"
		write.names["#updated"] = "updatedAt"
		write.values[":updated"] = sAttr(previousUpdatedAt)
	}
	tx, err := s.transactor()
	if err != nil {
		return err
	}
	if err := tx.transact(ctx, s.ns, []durableWrite{write}); err != nil {
		readCtx, cancel := attemptOperationContext(ctx)
		defer cancel()
		latest, getErr := s.GetAttempt(readCtx, attemptID)
		if getErr == nil && !attemptRemoteStopPending(latest) {
			return nil
		}
		return err
	}
	return nil
}

func (s *DynamoAttemptStore) RenewAttemptInvocationCall(ctx context.Context, id, claimID string) error {
	record, _, err := s.updateAttemptInvocationCall(ctx, id, claimID, AttemptInvocationCallAttempted, "", true,
		func(record AttemptRecord, now time.Time) (bool, error) {
			return !attemptInvocationCallExpired(record, now), nil
		},
		func(record *AttemptRecord, now time.Time) {
			record.InvocationCallExpiresAt = now.UTC().Add(agentcoreInvokeTimeout).Format(time.RFC3339Nano)
		})
	if err != nil {
		return err
	}
	if record.InvocationCallState != AttemptInvocationCallAttempted || record.Status != AttemptStatusActive {
		return nil
	}
	if attemptInvocationCallExpired(record, s.now()) {
		return &errConflict{msg: fmt.Sprintf("attempt %s invocation call lease has expired", id)}
	}
	fenced, err := s.attemptFenced(ctx, record.ItemID)
	if err != nil {
		return err
	}
	if fenced {
		return &errConflict{msg: fmt.Sprintf("attempt %s is fenced during invocation", id)}
	}
	return nil
}
