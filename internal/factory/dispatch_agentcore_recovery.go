package factory

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
)

// decodeHostedRecoveryResult accepts only the non-secret result shape emitted
// by the internal factory recovery entrypoint.
func decodeHostedRecoveryResult(payload []byte) (HostedRecoveryResult, error) {
	var result HostedRecoveryResult
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&result); err != nil {
		return HostedRecoveryResult{}, fmt.Errorf("decoding the factory recovery response: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return HostedRecoveryResult{}, fmt.Errorf("decoding the factory recovery response: trailing JSON")
	}
	return result, nil
}

// validateHostedRecoveryResult prevents a stale or forged acknowledgement from
// releasing an expired attempt. Recovery may commit the row before its response
// is lost, so the current row, rather than the dispatcher's original snapshot,
// is authoritative.
func (d *AgentcoreDispatcher) validateHostedRecoveryResult(ctx context.Context, original AttemptRecord, result HostedRecoveryResult) error {
	if d.attempts == nil {
		return fmt.Errorf("the AgentCore dispatcher has no durable attempt store")
	}
	latest, err := d.attempts.GetAttempt(ctx, original.AttemptID)
	if err != nil {
		return err
	}
	if latest.AttemptID != original.AttemptID || latest.ClaimID != original.ClaimID {
		return fmt.Errorf("the factory recovery response names a different attempt claim")
	}
	if result.Revision != latest.Revision || result.Status != latest.Status {
		return fmt.Errorf("the factory recovery response is stale for attempt %s", original.AttemptID)
	}
	expectedTerminal := IsAttemptTerminal(latest.Status) && !attemptRemoteStopPending(latest)
	if result.Terminal != expectedTerminal {
		return fmt.Errorf("the factory recovery response does not match the durable stop state")
	}
	if result.Recovered && !result.Terminal {
		return fmt.Errorf("the factory recovery response has an inconsistent outcome")
	}
	return nil
}

// localHostedRecoveryState gives package fixtures the same evidence-enabled,
// non-seeding recovery boundary as the Lambda entrypoint. Production dispatchers
// use the IAM-invoked function instead; this branch is only for stores that
// already possess the evidence and credential permissions.
func (d *AgentcoreDispatcher) localHostedRecoveryState() (*DynamoDurableState, error) {
	if d.attempts == nil || d.table == nil || d.config.State == nil {
		return nil, fmt.Errorf("the AgentCore dispatcher is not configured for recovery")
	}
	opts := DurableStateOptions{
		Workflows:                 d.attempts.workflows,
		WorkflowResolver:          d.attempts.workflowResolver,
		ContextResolver:           d.attempts.contextResolver,
		DefaultWorkflow:           d.attempts.defaultWorkflow,
		Dispatch:                  d.config.Dispatch,
		FactoryAPIURL:             d.config.DispatchAgentcoreFactoryAPIURL,
		AttemptCredentialProvider: d.attempts.credentials,
	}
	if d.config.Workspace != nil {
		opts.WorkspaceBucket = d.config.Workspace.Bucket
		opts.WorkspacePrefix = d.config.Workspace.Prefix
	}
	state := NewDynamoDurableState(d.table, d.config.State.Namespace, d.attempts.objects, opts)
	state.attempts = d.attempts
	state.now = d.attempts.now
	if state.now == nil {
		state.now = durableClock
	}
	return state, nil
}

// agentcoreWorkflowReplayNeeded reports whether a terminal successful attempt
// still lacks its deterministic next workflow admission. An existing child is
// enough for an idempotent duplicate; a missing child must be replayed through
// the factory recovery boundary rather than acknowledged and stranded.
func (d *AgentcoreDispatcher) agentcoreWorkflowReplayNeeded(ctx context.Context, record AttemptRecord) (bool, error) {
	if record.Status != AttemptStatusDone || record.Completion == nil || attemptRemoteStopPending(record) {
		return false, nil
	}
	if d.attempts == nil {
		return false, fmt.Errorf("the AgentCore dispatcher has no durable attempt store")
	}
	defaultWorkflow := d.attempts.defaultWorkflow
	if record.Dispatch.workflowOrDefault(defaultWorkflow) == "" || nextPendingIndex(record.State.Steps) < 0 {
		return false, nil
	}
	sessionID := deterministicAgentcoreSessionID("workflow:" + record.AttemptID)
	existing, found, err := d.attempts.attemptForSession(ctx, record.ItemID, sessionID)
	if err != nil {
		return false, err
	}
	if !found {
		return true, nil
	}
	// Aborted, removed and pending-stop children are intentional fences, not
	// missing work to replay. Active/done/failed children must still match the
	// recorded admission; a session ID alone is not proof of valid evidence.
	if !hostedWorkflowReplayStatusAllowed(existing) {
		return false, nil
	}
	state, err := d.localHostedRecoveryState()
	if err != nil {
		return false, err
	}
	matches, err := state.hostedWorkflowReplayMatches(record, existing)
	if err != nil {
		return false, err
	}
	return !matches, nil
}

// reconcileTerminalAgentcoreDelivery finishes the second, explicit workflow
// admission step before acknowledging a terminal duplicate. Recovery is
// idempotent: if the child was already committed, the next check observes it
// and returns without creating a sibling.
func (d *AgentcoreDispatcher) reconcileTerminalAgentcoreDelivery(ctx context.Context, record AttemptRecord) error {
	needed, err := d.agentcoreWorkflowReplayNeeded(ctx, record)
	if err != nil || !needed {
		return err
	}
	if _, err := d.recoverAttemptFromFactory(ctx, record); err != nil {
		return err
	}
	latest, err := d.attempts.GetAttempt(ctx, record.AttemptID)
	if err != nil {
		return err
	}
	if latest.ClaimID != record.ClaimID {
		return fmt.Errorf("the AgentCore attempt claim changed during terminal recovery")
	}
	if attemptRemoteStopPending(latest) {
		return d.reconcileAgentcoreInvocation(ctx, latest, false, nil)
	}
	if !attemptTerminal(latest) {
		return fmt.Errorf("factory recovery did not preserve the terminal AgentCore attempt")
	}
	needed, err = d.agentcoreWorkflowReplayNeeded(ctx, latest)
	if err != nil {
		return err
	}
	if needed {
		return fmt.Errorf("factory recovery did not admit the next workflow attempt for %s", record.AttemptID)
	}
	return nil
}
