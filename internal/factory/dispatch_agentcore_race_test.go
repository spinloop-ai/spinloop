package factory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func hostedWaitSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for hosted dispatch interleaving")
	}
}

func hostedWaitError(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for hosted dispatch to return")
		return nil
	}
}

func TestHostedAgentcoreAbortDuringInvocationStopsExactSessionAfterReturn(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	started := make(chan struct{})
	release := make(chan struct{})
	var invocations atomic.Int32
	f.launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		if invocations.Add(1) == 1 {
			close(started)
		}
		<-release
		return agentcoreRuntimeAcceptance{StatusCode: 202}, nil
	}
	var stops atomic.Int32
	f.launcher.stop = func(_ context.Context, inv agentcoreRuntimeStopInvocation) error {
		stops.Add(1)
		if inv.sessionID != f.attempt.SessionID || inv.clientToken != agentcoreStopClientToken(f.attempt.AttemptID, f.attempt.ClaimID) {
			return fmt.Errorf("wrong exact-session stop: %+v", inv)
		}
		return nil
	}

	dispatchDone := make(chan error, 1)
	go func() {
		dispatchDone <- f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID))
	}()
	hostedWaitSignal(t, started)

	if err := f.store.AbortAttempt(context.Background(), f.attempt.ItemID, f.attempt.AttemptID, f.attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	marker, _, _ := f.tbl.get(context.Background(), "ns", dynamoRowAbort+f.attempt.ItemID)
	controlID := attrStr(marker, "attemptId")
	if controlID == "" {
		t.Fatal("abort did not write a control identity")
	}
	if err := f.dispatch.HandleEvent(context.Background(), f.event(controlID)); err == nil || !strings.Contains(err.Error(), "in flight") {
		t.Fatalf("abort control confirmed during invocation: %v", err)
	}
	if stops.Load() != 0 {
		t.Fatalf("stop ran before the invocation returned %d times", stops.Load())
	}

	close(release)
	if err := hostedWaitError(t, dispatchDone); err != nil {
		t.Fatalf("dispatch did not reconcile the abort: %v", err)
	}
	if invocations.Load() != 1 || stops.Load() != 1 {
		t.Fatalf("invocations=%d stops=%d, want one each", invocations.Load(), stops.Load())
	}
	record, err := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
	if err != nil || record.RemoteStopState != AttemptRemoteStopConfirmed {
		t.Fatalf("exact session stop was not confirmed: %+v, %v", record, err)
	}
	control, _, _ := f.tbl.get(context.Background(), "ns", dynamoRowOutbox+controlID)
	if attrStr(control, "status") != OutboxStatusDone {
		t.Fatalf("abort control was not closed: %+v", control)
	}
	if _, found, _ := f.tbl.get(context.Background(), "ns", dynamoRowAbort+f.attempt.ItemID); found {
		t.Fatal("abort marker remains after confirmation")
	}

	// Both late deliveries are inert after reconciliation.
	if err := f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)); err != nil {
		t.Fatal(err)
	}
	if err := f.dispatch.HandleEvent(context.Background(), f.event(controlID)); err != nil {
		t.Fatal(err)
	}
	if invocations.Load() != 1 || stops.Load() != 1 {
		t.Fatalf("late deliveries repeated invocation/stop: invocations=%d stops=%d", invocations.Load(), stops.Load())
	}
}

func TestHostedAgentcorePreInvokeAbortDoesNotStopUncreatedSession(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	entered := make(chan struct{})
	release := make(chan struct{})
	original := f.launcher.beforeInvoke
	f.launcher.beforeInvoke = func(ctx context.Context, record AttemptRecord) (bool, error) {
		close(entered)
		<-release
		return original(ctx, record)
	}
	var invocations, stops atomic.Int32
	f.launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		invocations.Add(1)
		return agentcoreRuntimeAcceptance{StatusCode: 202}, nil
	}
	f.launcher.stop = func(context.Context, agentcoreRuntimeStopInvocation) error {
		stops.Add(1)
		return nil
	}
	dispatchDone := make(chan error, 1)
	go func() { dispatchDone <- f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)) }()
	hostedWaitSignal(t, entered)
	if err := f.store.AbortAttempt(context.Background(), f.attempt.ItemID, f.attempt.AttemptID, f.attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	marker, _, _ := f.tbl.get(context.Background(), "ns", dynamoRowAbort+f.attempt.ItemID)
	controlID := attrStr(marker, "attemptId")
	if err := f.dispatch.HandleEvent(context.Background(), f.event(controlID)); err != nil {
		t.Fatalf("not-attempted abort control: %v", err)
	}
	if stops.Load() != 0 {
		t.Fatalf("stop ran for a session which was never invoked")
	}
	close(release)
	if err := hostedWaitError(t, dispatchDone); err != nil {
		t.Fatalf("pre-invoke fence reconciliation: %v", err)
	}
	if invocations.Load() != 0 || stops.Load() != 0 {
		t.Fatalf("pre-invoke abort invoked=%d stopped=%d", invocations.Load(), stops.Load())
	}
	record, err := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
	if err != nil || record.Status != AttemptStatusAborted || record.RemoteStopState != AttemptRemoteStopNotRequired {
		t.Fatalf("not-attempted abort state = %+v, %v", record, err)
	}
}

type hostedPausingAcceptanceStore struct {
	*DynamoAttemptStore
	entered chan struct{}
	release chan struct{}
}

func (s *hostedPausingAcceptanceStore) MarkAttemptAccepted(ctx context.Context, id, claimID string) error {
	close(s.entered)
	<-s.release
	return s.DynamoAttemptStore.MarkAttemptAccepted(ctx, id, claimID)
}

func TestHostedAgentcoreAbortDuringAcceptanceStopsExactSession(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	pauser := &hostedPausingAcceptanceStore{DynamoAttemptStore: f.store, entered: make(chan struct{}), release: make(chan struct{})}
	f.launcher.attempts = pauser
	var stops atomic.Int32
	f.launcher.stop = func(_ context.Context, inv agentcoreRuntimeStopInvocation) error {
		stops.Add(1)
		if inv.sessionID != f.attempt.SessionID {
			return fmt.Errorf("wrong session %q", inv.sessionID)
		}
		return nil
	}
	dispatchDone := make(chan error, 1)
	go func() { dispatchDone <- f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)) }()
	hostedWaitSignal(t, pauser.entered)
	if err := f.store.AbortAttempt(context.Background(), f.attempt.ItemID, f.attempt.AttemptID, f.attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	close(pauser.release)
	if err := hostedWaitError(t, dispatchDone); err != nil {
		t.Fatalf("acceptance abort reconciliation: %v", err)
	}
	if stops.Load() != 1 {
		t.Fatalf("stop calls = %d, want one", stops.Load())
	}
	record, err := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
	if err != nil || record.RemoteStopState != AttemptRemoteStopConfirmed {
		t.Fatalf("acceptance abort was not confirmed: %+v, %v", record, err)
	}
}

func TestHostedAgentcoreTerminalCompletionWinsOverLostInvokeResponse(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	started := make(chan struct{})
	release := make(chan struct{})
	f.launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		close(started)
		<-release
		return agentcoreRuntimeAcceptance{}, errors.New("lost invoke response")
	}
	var stops atomic.Int32
	f.launcher.stop = func(context.Context, agentcoreRuntimeStopInvocation) error {
		stops.Add(1)
		return nil
	}
	dispatchDone := make(chan error, 1)
	go func() { dispatchDone <- f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)) }()
	hostedWaitSignal(t, started)
	_, err := f.store.CompleteAttempt(context.Background(), f.attempt.AttemptID, f.attempt.Credential, AttemptCompletion{
		AttemptID: f.attempt.AttemptID, ClaimID: f.attempt.ClaimID, Status: AttemptStatusFailed, Error: "runtime failed",
	})
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := hostedWaitError(t, dispatchDone); err != nil {
		t.Fatalf("terminal completion was hidden by invoke error: %v", err)
	}
	if stops.Load() != 0 {
		t.Fatal("clean terminal completion requested a remote stop")
	}
	record, err := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
	if err != nil || record.Status != AttemptStatusFailed {
		t.Fatalf("terminal record = %+v, %v", record, err)
	}
}

func TestHostedAgentcoreExecutionStartDoesNotBypassAbortDefer(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	started := make(chan struct{})
	release := make(chan struct{})
	f.launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		close(started)
		<-release
		return agentcoreRuntimeAcceptance{StatusCode: 202}, nil
	}
	var stops atomic.Int32
	f.launcher.stop = func(context.Context, agentcoreRuntimeStopInvocation) error {
		stops.Add(1)
		return nil
	}
	dispatchDone := make(chan error, 1)
	go func() { dispatchDone <- f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)) }()
	hostedWaitSignal(t, started)
	result, err := f.store.StartAttempt(context.Background(), f.attempt.AttemptID, f.attempt.ClaimID, f.attempt.SessionID)
	if err != nil || !result.Started {
		t.Fatalf("start during invoke = %+v, %v", result, err)
	}
	if err := f.store.AbortAttempt(context.Background(), f.attempt.ItemID, f.attempt.AttemptID, f.attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	marker, _, _ := f.tbl.get(context.Background(), "ns", dynamoRowAbort+f.attempt.ItemID)
	controlID := attrStr(marker, "attemptId")
	if err := f.dispatch.HandleEvent(context.Background(), f.event(controlID)); err == nil || !strings.Contains(err.Error(), "in flight") {
		t.Fatalf("running execution bypassed abort defer: %v", err)
	}
	if stops.Load() != 0 {
		t.Fatal("stop ran while invocation was outstanding")
	}
	close(release)
	if err := hostedWaitError(t, dispatchDone); err != nil {
		t.Fatal(err)
	}
	if stops.Load() != 1 {
		t.Fatalf("stop calls after return = %d, want one", stops.Load())
	}
}

func TestHostedAgentcoreLiveCallDefersAbortAfterClaimExpiry(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	f.store.now = func() time.Time { return now }
	f.dispatch.now = f.store.now
	started := make(chan struct{})
	release := make(chan struct{})
	f.launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		close(started)
		<-release
		return agentcoreRuntimeAcceptance{StatusCode: 202}, nil
	}
	var stops atomic.Int32
	f.launcher.stop = func(context.Context, agentcoreRuntimeStopInvocation) error {
		stops.Add(1)
		return nil
	}
	dispatchDone := make(chan error, 1)
	go func() { dispatchDone <- f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)) }()
	hostedWaitSignal(t, started)
	now = now.Add(AttemptClaimLease + time.Second)
	if err := f.store.AbortAttempt(context.Background(), f.attempt.ItemID, f.attempt.AttemptID, f.attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	marker, _, _ := f.tbl.get(context.Background(), "ns", dynamoRowAbort+f.attempt.ItemID)
	controlID := attrStr(marker, "attemptId")
	if err := f.dispatch.HandleEvent(context.Background(), f.event(controlID)); err == nil || !strings.Contains(err.Error(), "in flight") {
		t.Fatalf("live call was stopped after lease expiry: %v", err)
	}
	if stops.Load() != 0 {
		t.Fatal("live paused call was stopped before return")
	}
	close(release)
	if err := hostedWaitError(t, dispatchDone); err != nil {
		t.Fatal(err)
	}
	if stops.Load() != 1 {
		t.Fatalf("stop calls after return = %d, want one", stops.Load())
	}
}
