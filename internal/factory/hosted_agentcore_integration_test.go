package factory

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestHostedAgentcoreIntegrationDurableDeliveryStartCompletionAndReplay(t *testing.T) {
	ctx := context.Background()
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Instructions: "first"},
		{Name: "two", Instructions: "second"},
	}}
	item := Item{ID: "wf", Workflow: "wf", Instructions: "brief", Dir: "./wf", Model: "org/m"}
	f := newHostedDispatcherFixture(t, item, workflows)
	f.store.WithLogConfig("factory-logs", "logs")
	f.store.WithWorkspaceConfig("factory-workspaces", "workspaces")
	state := hostedReplayState(f, workflows, "")
	handler := NewHostedHandler(state, "operator-token", nil)

	// Admission is durable before any delivery can invoke the runtime.
	outbox, found, err := f.tbl.get(ctx, "ns", dynamoRowOutbox+f.attempt.AttemptID)
	if err != nil || !found {
		t.Fatalf("admitted outbox row = found %v, err %v", found, err)
	}
	if attrStr(outbox, "status") != OutboxStatusRunning || attrStr(outbox, "claimId") != f.attempt.ClaimID {
		t.Fatalf("admission did not commit the running outbox claim: %+v", outbox)
	}
	record, err := f.store.GetAttempt(ctx, f.attempt.AttemptID)
	if err != nil || record.Status != AttemptStatusActive || record.InvocationState != AttemptInvocationClaimed || normalizedAttemptExecutionState(record) != AttemptExecutionUnclaimed {
		t.Fatalf("admitted attempt state = %+v, %v", record, err)
	}

	var invocations atomic.Int32
	var payload []byte
	f.launcher.invoke = func(_ context.Context, inv agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		invocations.Add(1)
		payload = append([]byte(nil), inv.payload...)
		if inv.arn != hostedTestRuntimeARN || inv.region != "us-east-1" || inv.target != "default" || inv.sessionID != f.attempt.SessionID {
			t.Fatalf("wrong runtime identity: %+v", inv)
		}
		return agentcoreRuntimeAcceptance{StatusCode: 202}, nil
	}
	// The first delivery claims and accepts the invocation. A duplicate is
	// acknowledged by the durable invocation fence, not by a second Invoke.
	for i := 0; i < 2; i++ {
		if err := f.dispatch.HandleEvent(ctx, f.event(f.attempt.AttemptID)); err != nil {
			t.Fatal(err)
		}
	}
	if invocations.Load() != 1 {
		t.Fatalf("runtime invocations after duplicate delivery = %d, want one", invocations.Load())
	}
	record, err = f.store.GetAttempt(ctx, f.attempt.AttemptID)
	if err != nil || record.InvocationState != AttemptInvocationAccepted {
		t.Fatalf("delivery did not record acceptance: %+v, %v", record, err)
	}
	var input agentcoreRuntimeInput
	if err := json.Unmarshal(payload, &input); err != nil {
		t.Fatal(err)
	}
	if input.AttemptID != f.attempt.AttemptID || input.Claim != f.attempt.ClaimID || input.SessionID != f.attempt.SessionID || input.Prompt != appendLead("first", item.Instructions) {
		t.Fatalf("invocation did not carry the admitted workflow launch: %+v", input)
	}

	// The runtime claims execution through the hosted factory API, using the
	// attempt-scoped credential rather than the operator token.
	startBody, err := json.Marshal(map[string]string{
		"attemptId": f.attempt.AttemptID, "claim": f.attempt.ClaimID, "sessionId": f.attempt.SessionID,
	})
	if err != nil {
		t.Fatal(err)
	}
	startPath := "/v1/attempts/" + f.attempt.AttemptID + "/start"
	rec := hostedRequestWithStartKey(t, handler, f.attempt.Credential, startPath, string(startBody), "hosted-integration-start")
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"started":true`) || !strings.Contains(rec.Body.String(), `"executionState":"running"`) {
		t.Fatalf("hosted start = %d: %s", rec.Code, rec.Body.String())
	}
	record, err = f.store.GetAttempt(ctx, f.attempt.AttemptID)
	if err != nil || normalizedAttemptExecutionState(record) != AttemptExecutionRunning || record.StartKey != "hosted-integration-start" {
		t.Fatalf("start was not durable: %+v, %v", record, err)
	}

	// Supply the final transcript and the immutable staged snapshot at their
	// exact attempt/claim-scoped S3 locations.
	logLocation := fmt.Sprintf("s3://factory-logs/logs/attempts/%s/transcript.json", f.attempt.AttemptID)
	workspaceLocation := fmt.Sprintf("s3://factory-workspaces/workspaces/staging/%s/%s/%s.tar.gz", item.ID, f.attempt.AttemptID, f.attempt.ClaimID)
	transcript, err := json.Marshal(runtimeAttemptLog{
		AttemptID: f.attempt.AttemptID, Claim: f.attempt.ClaimID, Status: AttemptStatusDone,
		Result: json.RawMessage(`"done"`), LogLocation: logLocation,
		WorkspaceCommitted: true, WorkspaceLocation: workspaceLocation,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.objects.put(ctx, fmt.Sprintf("logs/attempts/%s/transcript.json", f.attempt.AttemptID), string(transcript)); err != nil {
		t.Fatal(err)
	}
	if err := f.store.objects.put(ctx, fmt.Sprintf("workspaces/staging/%s/%s/%s.tar.gz", item.ID, f.attempt.AttemptID, f.attempt.ClaimID), "immutable workspace"); err != nil {
		t.Fatal(err)
	}
	completionBody, err := json.Marshal(AttemptCompletion{
		AttemptID: f.attempt.AttemptID, ClaimID: f.attempt.ClaimID, Status: AttemptStatusDone, Result: "done",
		LogLocation: logLocation, WorkspaceLocation: workspaceLocation, WorkspaceCommitted: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	completionPath := "/v1/attempts/" + f.attempt.AttemptID + "/completion"
	rec = hostedRequest(t, handler, f.attempt.Credential, http.MethodPost, completionPath, string(completionBody))
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"status":"done"`) {
		t.Fatalf("hosted completion = %d: %s", rec.Code, rec.Body.String())
	}

	record, err = f.store.GetAttempt(ctx, f.attempt.AttemptID)
	if err != nil || record.Status != AttemptStatusDone || record.CompletedAt == "" || record.Completion == nil ||
		record.LogLocation != logLocation || record.LogKey != "" || !record.WorkspaceCommitted || record.WorkspaceLocation != workspaceLocation {
		t.Fatalf("completion did not persist terminal evidence: %+v, %v", record, err)
	}
	outbox, found, err = f.tbl.get(ctx, "ns", dynamoRowOutbox+f.attempt.AttemptID)
	if err != nil || !found || attrStr(outbox, "status") != OutboxStatusDone {
		t.Fatalf("completed outbox row = found %v, status %q, err %v", found, attrStr(outbox, "status"), err)
	}
	if body, ok, err := f.store.ReadAttemptLog(ctx, record); err != nil || !ok || body != string(transcript) {
		t.Fatalf("final S3 transcript was not preserved exactly: found %v, err %v", ok, err)
	}

	// Successful workflow completion admits exactly the next step and its
	// running outbox intent. Replaying the completion must not admit a sibling.
	records := hostedAttemptRecords(t, f)
	if len(records) != 2 {
		t.Fatalf("completion admitted %d attempts, want two", len(records))
	}
	var next AttemptRecord
	for _, candidate := range records {
		if candidate.AttemptID != f.attempt.AttemptID {
			next = candidate
		}
	}
	if next.AttemptID == "" || next.Status != AttemptStatusActive || next.Step != "two" || next.StepIndex == nil || *next.StepIndex != 1 ||
		next.SessionID != deterministicAgentcoreSessionID("workflow:"+f.attempt.AttemptID) || next.Dispatch.Launch == nil || next.Dispatch.Launch.Instructions != "second" ||
		next.State.State != StateRunning || next.State.Step != "two" {
		t.Fatalf("wrong next workflow attempt: %+v", next)
	}
	nextOutbox, found, err := f.tbl.get(ctx, "ns", dynamoRowOutbox+next.AttemptID)
	if err != nil || !found || attrStr(nextOutbox, "status") != OutboxStatusRunning {
		t.Fatalf("next workflow outbox = found %v, status %q, err %v", found, attrStr(nextOutbox, "status"), err)
	}
	rec = hostedRequest(t, handler, f.attempt.Credential, http.MethodPost, completionPath, string(completionBody))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("identical completion replay = %d: %s", rec.Code, rec.Body.String())
	}
	if got := len(hostedAttemptRecords(t, f)); got != 2 {
		t.Fatalf("completion replay admitted a sibling: %d attempts", got)
	}

	// A late duplicate of the original Pipe delivery is also inert after the
	// terminal completion and next-step admission.
	if err := f.dispatch.HandleEvent(ctx, f.event(f.attempt.AttemptID)); err != nil {
		t.Fatal(err)
	}
	if invocations.Load() != 1 {
		t.Fatalf("terminal duplicate delivery invoked the runtime again: %d calls", invocations.Load())
	}
}
