package factory

import (
	"context"
	"fmt"
)

// invocationFence rechecks the durable state which authorised an invocation.
// Expiry is checked only before a new call; a live post-call lease is not proof
// that the call returned.
func (d *AgentcoreDispatcher) invocationFence(ctx context.Context, record AttemptRecord) (bool, error) {
	return d.invocationFenceAt(ctx, record, true)
}

// invocationReturnedFence checks fences after the client returns. It deliberately
// ignores lease expiry because the returned marker, not the lease, describes the
// local call outcome.
func (d *AgentcoreDispatcher) invocationReturnedFence(ctx context.Context, record AttemptRecord) (bool, error) {
	return d.invocationFenceAt(ctx, record, false)
}

func (d *AgentcoreDispatcher) invocationFenceAt(ctx context.Context, record AttemptRecord, checkExpiry bool) (bool, error) {
	if d == nil || d.attempts == nil || d.table == nil || d.config.State == nil {
		return false, fmt.Errorf("the AgentCore dispatcher is not configured")
	}
	latest, err := d.attempts.GetAttempt(ctx, record.AttemptID)
	if err != nil {
		return false, err
	}
	if latest.AttemptID != record.AttemptID || latest.ClaimID != record.ClaimID || latest.ItemID != record.ItemID {
		return true, nil
	}
	drained, err := agentcoreDrainMarkerPresent(ctx, d.table, d.config.State.Namespace)
	if err != nil {
		return false, err
	}
	if drained {
		return true, nil
	}
	if latest.Status == AttemptStatusDone || latest.Status == AttemptStatusFailed {
		fenced, err := d.agentcoreAttemptFenced(ctx, latest.ItemID)
		if err != nil {
			return false, err
		}
		return fenced || attemptRemoteStopPending(latest), nil
	}
	if latest.Status != AttemptStatusActive {
		return true, nil
	}
	fenced, err := d.agentcoreAttemptFenced(ctx, latest.ItemID)
	if err != nil {
		return false, err
	}
	if fenced {
		return true, nil
	}
	stateRow, found, err := d.table.get(ctx, d.config.State.Namespace, dynamoRowState+latest.ItemID)
	if err != nil {
		return false, err
	}
	if !found {
		return true, nil
	}
	current, owner, claim, err := decodeStateRow(stateRow, latest.ItemID)
	if err != nil {
		return false, err
	}
	if owner != latest.AttemptID || claim != "" && claim != latest.ClaimID || current.State != StateRunning {
		return true, nil
	}
	replaced, err := d.agentcoreAttemptReplaced(ctx, latest)
	if err != nil || replaced {
		return replaced, err
	}
	if checkExpiry && (attemptLeaseExpired(latest, d.nowTime()) || attemptInvocationCallExpired(latest, d.nowTime())) {
		return true, nil
	}
	return false, nil
}

// reconcileAgentcoreInvocation handles a fence or an invocation/acceptance
// error. The durable abort transition is persisted before any remote stop. A
// proven not-attempted call uses the conditional no-remote-stop transition;
// every attempted or legacy ambiguous call uses the exact-session stop path.
func (d *AgentcoreDispatcher) reconcileAgentcoreInvocation(ctx context.Context, record AttemptRecord, invokeCalled bool, cause error) error {
	latest, err := d.attempts.GetAttempt(ctx, record.AttemptID)
	if err != nil {
		return err
	}
	fenced, err := d.invocationReturnedFence(ctx, latest)
	if err != nil {
		return err
	}
	if fenced && (latest.Status == AttemptStatusActive || attemptRemoteStopPending(latest)) {
		if d.launcher != nil && d.launcher.invocationOutstanding(latest) {
			return fmt.Errorf("the AgentCore invocation for %s is still in flight; retry the abort control", latest.AttemptID)
		}
		if latest.InvocationCallState == AttemptInvocationCallAttempted && !attemptInvocationCallExpired(latest, d.nowTime()) ||
			latest.InvocationCallState == "" && normalizedAttemptInvocationState(latest) == AttemptInvocationInvoking && !attemptLeaseExpired(latest, d.nowTime()) {
			return fmt.Errorf("the AgentCore invocation for %s is still in flight; retry the abort control", latest.AttemptID)
		}
	}
	if !fenced {
		if latest.Status == AttemptStatusDone {
			return d.reconcileTerminalAgentcoreDelivery(ctx, latest)
		}
		if latest.Status == AttemptStatusFailed {
			return nil
		}
		if latest.Status != AttemptStatusActive {
			return nil
		}
		if attemptLeaseExpired(latest, d.nowTime()) || attemptInvocationCallExpired(latest, d.nowTime()) {
			return d.recoverExpiredAgentcoreAttempt(ctx, latest)
		}
		if latest.InvocationCallState == AttemptInvocationCallReturned &&
			latest.InvocationCallOutcome == AttemptInvocationCallAccepted &&
			normalizedAttemptInvocationState(latest) == AttemptInvocationInvoking {
			return d.attempts.MarkAttemptAccepted(ctx, latest.AttemptID, latest.ClaimID)
		}
		if cause != nil {
			return cause
		}
		if latest.InvocationCallState == AttemptInvocationCallReturned && latest.InvocationCallOutcome == AttemptInvocationCallFailed {
			return fmt.Errorf("the AgentCore invocation for %s has an unresolved outcome: the invocation returned a failure", latest.AttemptID)
		}
		if latest.InvocationCallState == AttemptInvocationCallAttempted ||
			normalizedAttemptInvocationState(latest) == AttemptInvocationInvoking && latest.InvocationCallState != AttemptInvocationCallReturned {
			return fmt.Errorf("the AgentCore invocation for %s has an unresolved outcome; retaining the delivery for recovery", latest.AttemptID)
		}
		return nil
	}

	mayReachRuntime := invokeCalled || attemptInvocationMayHaveReachedRuntime(latest)
	if mayReachRuntime {
		if d.launcher == nil {
			return fmt.Errorf("the AgentCore stop client is not configured")
		}
		// stopAttempt writes AbortAttempt before StopRuntimeSession and confirms
		// only the exact attempt/claim/session after the remote response.
		if err := d.launcher.stopAttempt(ctx, latest, latest); err != nil {
			return err
		}
	} else {
		if latest.Status == AttemptStatusActive {
			if err := d.attempts.AbortAttempt(ctx, latest.ItemID, latest.AttemptID, latest.ClaimID); err != nil {
				current, getErr := d.attempts.GetAttempt(ctx, latest.AttemptID)
				if getErr != nil || current.Status == AttemptStatusActive {
					return err
				}
			}
		}
		latest, err = d.attempts.GetAttempt(ctx, latest.AttemptID)
		if err != nil {
			return err
		}
		if attemptRemoteStopPending(latest) {
			if err := d.attempts.SkipAttemptRemoteStop(ctx, latest.ItemID, latest.AttemptID, latest.ClaimID); err != nil {
				return err
			}
		}
	}
	latest, err = d.attempts.GetAttempt(ctx, latest.AttemptID)
	if err != nil {
		return err
	}
	if attemptRemoteStopPending(latest) {
		if _, err := d.attempts.ConfirmAttemptStop(ctx, latest.ItemID, latest.AttemptID, latest.ClaimID); err != nil {
			current, getErr := d.attempts.GetAttempt(ctx, latest.AttemptID)
			if getErr != nil || attemptRemoteStopPending(current) {
				return err
			}
		}
		latest, err = d.attempts.GetAttempt(ctx, latest.AttemptID)
		if err != nil {
			return err
		}
	}
	return d.finishAgentcoreAbortForAttempt(ctx, latest)
}

// finishAgentcoreAbortForAttempt closes the control row associated with the
// item's current abort marker after exact-session confirmation or a proven
// not-attempted skip.
func (d *AgentcoreDispatcher) finishAgentcoreAbortForAttempt(ctx context.Context, record AttemptRecord) error {
	markerRow, found, err := d.table.get(ctx, d.config.State.Namespace, dynamoRowAbort+record.ItemID)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	controlID := attrStr(markerRow, "attemptId")
	if controlID == "" {
		return fmt.Errorf("the AgentCore abort marker for %s has no control identity", record.ItemID)
	}
	controlRow, found, err := d.table.get(ctx, d.config.State.Namespace, dynamoRowOutbox+controlID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("the AgentCore abort control row %s is not present", controlID)
	}
	intent, err := durableIntentFromRow(controlRow)
	if err != nil {
		return err
	}
	if intent.TargetAttemptID != record.AttemptID {
		return fmt.Errorf("the AgentCore abort control %s names a different target", controlID)
	}
	return d.finishAgentcoreAbort(ctx, intent, controlRow)
}
