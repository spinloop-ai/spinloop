package factory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	runtimecontract "github.com/spinloop-ai/spinloop/internal/runtime"
)

const (
	hostedTestRuntimeARN  = "arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc"
	hostedTestSecretARN   = "arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123"
	hostedTestSecretValue = "raw-deployment-secret-must-not-leak"
)

type hostedDispatcherCredentials struct{}

func (hostedDispatcherCredentials) Credential(_ context.Context, attemptID string) (string, string, error) {
	return attemptCredential(hostedTestSecretValue, attemptID), hostedTestSecretARN, nil
}

func (hostedDispatcherCredentials) CredentialForVersion(_ context.Context, attemptID, version string) (string, string, string, error) {
	if version != "" && version != "version-1" {
		return "", "", "", fmt.Errorf("unexpected secret version %q", version)
	}
	return attemptCredential(hostedTestSecretValue, attemptID), hostedTestSecretARN, "version-1", nil
}

type hostedDispatcherFixture struct {
	tbl      *hostedMemTable
	store    *DynamoAttemptStore
	launcher *agentcoreLauncher
	dispatch *AgentcoreDispatcher
	attempt  Attempt
	hc       FactoryConfig
}

func newHostedDispatcherFixture(t *testing.T, item Item, workflows map[string][]WorkflowStep) hostedDispatcherFixture {
	t.Helper()
	return newHostedDispatcherFixtureWithDefault(t, item, workflows, "")
}

func newHostedDispatcherFixtureWithDefault(t *testing.T, item Item, workflows map[string][]WorkflowStep, defaultWorkflow string) hostedDispatcherFixture {
	t.Helper()
	tbl := newHostedMemTable()
	seedHostedItem(tbl, item, 0)
	store := NewDynamoAttemptStore(tbl, "ns", newMemObjects(), workflows)
	store.defaultWorkflow = defaultWorkflow
	store.WithAttemptCredentialProvider(hostedDispatcherCredentials{})
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	store.now = func() time.Time { return now }
	next := 0
	store.attemptID = func() (string, error) {
		next++
		return fmt.Sprintf("att_hosted_%d", next), nil
	}
	hc := FactoryConfig{
		Dispatch:                       DispatchAgentcore,
		State:                          &StateConfig{Store: StateDynamoDB, Table: "factory-state", Namespace: "ns", LogsBucket: "factory-logs"},
		Workspace:                      &WorkspaceConfig{Store: "s3", Bucket: "factory-workspaces"},
		DispatchAgentcoreFactoryAPIURL: "http://factory.test",
	}
	deployment := agentcoreDeploymentMetadata{
		ScaffoldContractVersion: runtimecontract.ScaffoldContractVersion,
		Runtime:                 "strands", RuntimeARN: hostedTestRuntimeARN, Region: "us-east-1",
		Account: "123456789012", Target: "default", State: "deployed",
		FactoryAPIURL: "http://factory.test", FactoryAPISecretArn: hostedTestSecretARN,
	}
	launcher := &agentcoreLauncher{
		dispatchConfig: dispatchConfig{factoryConfig: hc}, attempts: store,
		deployment: &deployment, factoryAPIURL: hc.DispatchAgentcoreFactoryAPIURL,
		invoke: func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
			return agentcoreRuntimeAcceptance{StatusCode: 202}, nil
		},
		stop: func(context.Context, agentcoreRuntimeStopInvocation) error { return nil },
	}
	dispatch := newAgentcoreDispatcher(hc, tbl, store, launcher)
	dispatch.now = store.now
	launch := item
	if defaultWorkflow != "" && launch.Workflow == "" {
		launch.Workflow = defaultWorkflow
	}
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: launch, SessionID: "ses_hosted", FactoryAPIURL: hc.DispatchAgentcoreFactoryAPIURL, HostedAdmission: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return hostedDispatcherFixture{tbl: tbl, store: store, launcher: launcher, dispatch: dispatch, attempt: attempt, hc: hc}
}

func (f hostedDispatcherFixture) event(attemptID string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"attemptId":%q}`, attemptID))
}

func TestParseAgentcoreDispatcherAttemptID(t *testing.T) {
	for _, test := range []struct {
		name  string
		event string
		want  string
	}{
		{"direct projected object", `{"attemptId":"att_direct"}`, "att_direct"},
		{"detail dynamodb new image", `{"detail":{"dynamodb":{"NewImage":{"attemptId":{"S":"att_wrapper"}}}}}`, "att_wrapper"},
		{"stream keys", `{"Records":[{"dynamodb":{"Keys":{"k":{"S":"outbox#att_stream"}}}}]}`, "att_stream"},
		{"pipe keys", `{"detail":{"dynamodb":{"Keys":{"k":{"S":"outbox#att_keys"}}}}}`, "att_keys"},
		{"embedded detail", `{"detail":"{\"attemptId\":\"att_embedded\"}"}`, "att_embedded"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := ParseAgentcoreDispatcherAttemptID(json.RawMessage(test.event))
			if err != nil || got != test.want {
				t.Fatalf("attempt id = %q, %v; want %q", got, err, test.want)
			}
		})
	}
	for _, event := range []string{
		`{"attemptId":"att_one","detail":{"attemptId":"att_two"}}`,
		`{"detail":{"dynamodb":{"Keys":{"k":{"S":"outbox#att_one"}},"NewImage":{"attemptId":{"S":"att_two"}}}}}`,
		`{"itemId":"not-an-attempt"}`,
		`{"attemptId":"foreign"}`,
	} {
		if _, err := ParseAgentcoreDispatcherAttemptID(json.RawMessage(event)); err == nil {
			t.Fatalf("foreign or multiple identities were accepted: %s", event)
		}
	}
}

func TestHostedAgentcoreDuplicateDeliveryInvokesOnceWithSecretReference(t *testing.T) {
	item := Item{ID: "a", Prompt: "do", Dir: "./a", Model: "org/m"}
	f := newHostedDispatcherFixture(t, item, nil)
	var calls atomic.Int32
	var payload []byte
	f.launcher.invoke = func(_ context.Context, inv agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		calls.Add(1)
		payload = append([]byte(nil), inv.payload...)
		if inv.arn != hostedTestRuntimeARN || inv.region != "us-east-1" || inv.target != "default" || inv.sessionID != f.attempt.SessionID {
			t.Fatalf("wrong recorded runtime identity: %+v", inv)
		}
		return agentcoreRuntimeAcceptance{StatusCode: 202}, nil
	}
	for i := 0; i < 2; i++ {
		if err := f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("runtime invocations = %d, want one", calls.Load())
	}
	var input agentcoreRuntimeInput
	if err := json.Unmarshal(payload, &input); err != nil {
		t.Fatal(err)
	}
	if input.FactoryAPISecretArn != hostedTestSecretARN || input.FactoryAPISecretVersion != "version-1" {
		t.Fatalf("payload does not carry only the recorded secret reference: %+v", input)
	}
	if strings.Contains(string(payload), hostedTestSecretValue) || strings.Contains(string(payload), f.attempt.Credential) {
		t.Fatal("raw credential material appeared in the invocation payload")
	}
	record, err := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
	if err != nil || record.InvocationState != AttemptInvocationAccepted {
		t.Fatalf("attempt was not marked accepted: %+v, %v", record, err)
	}
}

func TestHostedAgentcorePendingDispatchIsNotInvoked(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Prompt: "do", Dir: "./a"}, nil)
	row, _, err := f.tbl.get(context.Background(), "ns", dynamoRowOutbox+f.attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	row["status"] = sAttr(OutboxStatusPending)
	if err := f.tbl.put(context.Background(), "ns", dynamoRowOutbox+f.attempt.AttemptID, row); err != nil {
		t.Fatal(err)
	}
	called := false
	f.launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		called = true
		return agentcoreRuntimeAcceptance{StatusCode: 202}, nil
	}
	if err := f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)); err == nil || !strings.Contains(err.Error(), "non-running") {
		t.Fatalf("pending dispatch was not refused: %v", err)
	}
	if called {
		t.Fatal("a pending async dispatch row invoked the runtime")
	}
	record, err := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
	if err != nil || record.InvocationState != AttemptInvocationClaimed {
		t.Fatalf("pending delivery changed the invocation fence: %+v, %v", record, err)
	}
}

func TestHostedAgentcoreInvocationErrorPropagatesAndKeepsFence(t *testing.T) {
	item := Item{ID: "a", Prompt: "do", Dir: "./a"}
	f := newHostedDispatcherFixture(t, item, nil)
	var calls atomic.Int32
	f.launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		calls.Add(1)
		return agentcoreRuntimeAcceptance{}, errors.New("injected invoke failure")
	}
	if err := f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)); err == nil || !strings.Contains(err.Error(), "injected invoke failure") {
		t.Fatalf("invoke error was acknowledged: %v", err)
	}
	record, err := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
	if err != nil || record.InvocationState != AttemptInvocationInvoking {
		t.Fatalf("durable invoking fence was lost: %+v, %v", record, err)
	}
	// A duplicate delivery cannot invoke again. Its unresolved outcome remains
	// retryable/DLQ-bound instead of being acknowledged as a completed dispatch.
	if err := f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)); err == nil || !strings.Contains(err.Error(), "unresolved outcome") {
		t.Fatalf("duplicate unresolved delivery was acknowledged: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("duplicate delivery invoked %d times", calls.Load())
	}
}

func TestHostedAgentcoreTerminalReplacedAndExpiredAttemptsDoNotInvoke(t *testing.T) {
	t.Run("terminal", func(t *testing.T) {
		f := newHostedDispatcherFixture(t, Item{ID: "a", Prompt: "do", Dir: "./a"}, nil)
		if _, err := f.store.CompleteAttempt(context.Background(), f.attempt.AttemptID, f.attempt.Credential, AttemptCompletion{
			ClaimID: f.attempt.ClaimID, Status: AttemptStatusFailed, Error: "failed",
		}); err != nil {
			t.Fatal(err)
		}
		f.launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
			t.Fatal("terminal attempt invoked")
			return agentcoreRuntimeAcceptance{}, nil
		}
		if err := f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("replaced", func(t *testing.T) {
		f := newHostedDispatcherFixture(t, Item{ID: "a", Prompt: "do", Dir: "./a"}, nil)
		stateRow, _, _ := f.tbl.get(context.Background(), "ns", dynamoRowState+"a")
		var current ItemState
		if err := json.Unmarshal([]byte(attrStr(stateRow, "doc")), &current); err != nil {
			t.Fatal(err)
		}
		current.AttemptID = "att_replacement"
		current.ClaimID = "claim_replacement"
		doc, err := json.Marshal(current)
		if err != nil {
			t.Fatal(err)
		}
		stateRow["attemptId"] = sAttr("att_replacement")
		stateRow["doc"] = sAttr(string(doc))
		if err := f.tbl.put(context.Background(), "ns", dynamoRowState+"a", stateRow); err != nil {
			t.Fatal(err)
		}
		f.launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
			t.Fatal("replaced attempt invoked")
			return agentcoreRuntimeAcceptance{}, nil
		}
		if err := f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("expired", func(t *testing.T) {
		f := newHostedDispatcherFixture(t, Item{ID: "a", Prompt: "do", Dir: "./a"}, nil)
		now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).Add(AttemptClaimLease + time.Second)
		f.store.now = func() time.Time { return now }
		f.dispatch.now = f.store.now
		f.launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
			t.Fatal("expired attempt invoked")
			return agentcoreRuntimeAcceptance{}, nil
		}
		if err := f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)); err != nil {
			t.Fatal(err)
		}
		record, err := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
		if err != nil || record.Status != AttemptStatusFailed || record.InvocationState != AttemptInvocationClaimed {
			t.Fatalf("expired unclaimed attempt was not conditionally failed: %+v, %v", record, err)
		}
		outbox, _, _ := f.tbl.get(context.Background(), "ns", dynamoRowOutbox+f.attempt.AttemptID)
		if attrStr(outbox, "status") != OutboxStatusFailed {
			t.Fatalf("expired unclaimed outbox status = %q, want failed", attrStr(outbox, "status"))
		}
	})
}

func TestHostedAgentcoreNamespaceMismatchDoesNotInvoke(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Prompt: "do", Dir: "./a"}, nil)
	row, _, _ := f.tbl.get(context.Background(), "ns", dynamoRowOutbox+f.attempt.AttemptID)
	intent, err := durableIntentFromRow(row)
	if err != nil {
		t.Fatal(err)
	}
	intent.Namespace = "other"
	doc, _ := json.Marshal(intent)
	row["namespace"] = sAttr("other")
	row["doc"] = sAttr(string(doc))
	if err := f.tbl.put(context.Background(), "ns", dynamoRowOutbox+f.attempt.AttemptID, row); err != nil {
		t.Fatal(err)
	}
	f.launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		t.Fatal("foreign namespace invoked")
		return agentcoreRuntimeAcceptance{}, nil
	}
	if err := f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)); err == nil {
		t.Fatal("namespace mismatch was accepted")
	}
}

func TestHostedAgentcorePendingAbortStopsExactSessionWithoutRequeue(t *testing.T) {
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Prompt: "first"},
		{Name: "two", Prompt: "second"},
	}}
	item := Item{ID: "wf", Workflow: "wf", Prompt: "brief", Dir: "./wf", Model: "org/m"}
	f := newHostedDispatcherFixture(t, item, workflows)
	if won, err := f.store.TryMarkAttemptInvoking(context.Background(), f.attempt.AttemptID, f.attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	if err := f.store.MarkAttemptAccepted(context.Background(), f.attempt.AttemptID, f.attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	if err := f.store.AbortAttempt(context.Background(), item.ID, f.attempt.AttemptID, f.attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	marker, _, _ := f.tbl.get(context.Background(), "ns", dynamoRowAbort+item.ID)
	controlID := attrStr(marker, "attemptId")
	if controlID == "" {
		t.Fatal("AbortAttempt wrote no abort control identity")
	}
	var stops atomic.Int32
	f.launcher.stop = func(_ context.Context, inv agentcoreRuntimeStopInvocation) error {
		stops.Add(1)
		if inv.sessionID != f.attempt.SessionID || inv.clientToken != agentcoreStopClientToken(f.attempt.AttemptID, f.attempt.ClaimID) {
			t.Fatalf("wrong exact-session stop: %+v", inv)
		}
		return nil
	}
	for i := 0; i < 2; i++ {
		if err := f.dispatch.HandleEvent(context.Background(), f.event(controlID)); err != nil {
			t.Fatal(err)
		}
	}
	if stops.Load() != 1 {
		t.Fatalf("stop calls = %d, want one", stops.Load())
	}
	record, err := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
	if err != nil || record.RemoteStopState != AttemptRemoteStopConfirmed {
		t.Fatalf("remote stop was not confirmed: %+v, %v", record, err)
	}
	control, _, _ := f.tbl.get(context.Background(), "ns", dynamoRowOutbox+controlID)
	if attrStr(control, "status") != OutboxStatusDone {
		t.Fatalf("abort control was not completed: %+v", control)
	}
	if _, found, _ := f.tbl.get(context.Background(), "ns", dynamoRowAbort+item.ID); found {
		t.Fatal("abort marker was not consumed after confirmation")
	}
	rows, err := f.tbl.queryPrefix(context.Background(), "ns", dynamoRowAttempt)
	if err != nil || len(rows) != 1 {
		t.Fatalf("abort requeued another attempt: rows=%d err=%v", len(rows), err)
	}
}

func TestHostedAgentcoreSuccessfulCompletionChainsOnlyNextStep(t *testing.T) {
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Prompt: "first"},
		{Name: "two", Prompt: "second"},
		{Name: "three", Prompt: "third"},
	}}
	item := Item{ID: "wf", Workflow: "wf", Dir: "./wf", Model: "org/m"}
	f := newHostedDispatcherFixture(t, item, workflows)
	state := NewDynamoDurableState(f.tbl, "ns", f.store.objects, DurableStateOptions{
		Workflows: workflows, Dispatch: DispatchAgentcore, FactoryAPIURL: f.hc.DispatchAgentcoreFactoryAPIURL,
		AttemptCredentialProvider: hostedDispatcherCredentials{},
	})
	state.attempts = f.store
	// A successful completion needs durable evidence. Use the failed-free done
	// path with an S3 transcript and committed workspace evidence configured by
	// the store; this test focuses on admission chaining rather than evidence.
	f.store.WithLogConfig("factory-logs", "logs")
	f.store.WithWorkspaceConfig("factory-workspaces", "workspaces")
	logLocation := "s3://factory-logs/logs/attempts/" + f.attempt.AttemptID + "/transcript.json"
	workspaceLocation := "s3://factory-workspaces/workspaces/staging/wf/" + f.attempt.AttemptID + "/" + f.attempt.ClaimID + ".tar.gz"
	transcript, err := json.Marshal(runtimeAttemptLog{
		AttemptID: f.attempt.AttemptID, Claim: f.attempt.ClaimID, Status: AttemptStatusDone,
		Result: json.RawMessage(`"done"`), LogLocation: logLocation,
		WorkspaceCommitted: true, WorkspaceLocation: workspaceLocation,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.objects.put(context.Background(), "logs/attempts/"+f.attempt.AttemptID+"/transcript.json", string(transcript)); err != nil {
		t.Fatal(err)
	}
	if err := f.store.objects.put(context.Background(), "workspaces/staging/wf/"+f.attempt.AttemptID+"/"+f.attempt.ClaimID+".tar.gz", "workspace"); err != nil {
		t.Fatal(err)
	}
	_, err = state.CompleteAttempt(context.Background(), f.attempt.AttemptID, f.attempt.Credential, AttemptCompletion{
		ClaimID: f.attempt.ClaimID, Status: AttemptStatusDone, Result: "done",
		LogLocation: logLocation, WorkspaceLocation: workspaceLocation, WorkspaceCommitted: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Replaying the same completion after the next attempt exists is idempotent
	// and must not create a sibling attempt.
	if _, err = state.CompleteAttempt(context.Background(), f.attempt.AttemptID, f.attempt.Credential, AttemptCompletion{
		ClaimID: f.attempt.ClaimID, Status: AttemptStatusDone, Result: "done",
		LogLocation: logLocation, WorkspaceLocation: workspaceLocation, WorkspaceCommitted: true,
	}); err != nil {
		t.Fatalf("identical completion replay failed: %v", err)
	}
	rows, err := f.tbl.queryPrefix(context.Background(), "ns", dynamoRowAttempt)
	if err != nil || len(rows) != 2 {
		t.Fatalf("completion did not admit exactly one next attempt: rows=%d err=%v", len(rows), err)
	}
	var next AttemptRecord
	for _, row := range rows {
		record, decodeErr := f.store.decodeAttemptRow(row, attemptRowKey(row))
		if decodeErr != nil {
			t.Fatal(decodeErr)
		}
		if record.AttemptID != f.attempt.AttemptID {
			next = record
		}
	}
	if next.Step != "two" || next.StepIndex == nil || *next.StepIndex != 1 {
		t.Fatalf("wrong next workflow step: %+v", next)
	}
}

func TestHostedAgentcoreTerminalReplayRequiresCredential(t *testing.T) {
	for _, credential := range []string{"", "wrong-credential"} {
		f := newHostedDispatcherFixture(t, Item{ID: "a", Prompt: "do", Dir: "./a"}, nil)
		state := NewDynamoDurableState(f.tbl, "ns", f.store.objects, DurableStateOptions{
			Dispatch: DispatchAgentcore, FactoryAPIURL: f.hc.DispatchAgentcoreFactoryAPIURL,
			AttemptCredentialProvider: hostedDispatcherCredentials{},
		})
		state.attempts = f.store
		completion := AttemptCompletion{ClaimID: f.attempt.ClaimID, Status: AttemptStatusDone, Result: "done"}
		if _, err := state.CompleteAttempt(context.Background(), f.attempt.AttemptID, f.attempt.Credential, completion); err != nil {
			t.Fatal(err)
		}
		if _, err := state.CompleteAttempt(context.Background(), f.attempt.AttemptID, credential, completion); err == nil {
			t.Fatalf("terminal replay accepted credential %q", credential)
		}
	}
}

func TestHostedAgentcoreTerminalReplayDoesNotBypassReplacement(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Prompt: "do", Dir: "./a"}, nil)
	state := NewDynamoDurableState(f.tbl, "ns", f.store.objects, DurableStateOptions{
		Dispatch: DispatchAgentcore, FactoryAPIURL: f.hc.DispatchAgentcoreFactoryAPIURL,
		AttemptCredentialProvider: hostedDispatcherCredentials{},
	})
	state.attempts = f.store
	completion := AttemptCompletion{ClaimID: f.attempt.ClaimID, Status: AttemptStatusDone, Result: "done"}
	if _, err := state.CompleteAttempt(context.Background(), f.attempt.AttemptID, f.attempt.Credential, completion); err != nil {
		t.Fatal(err)
	}

	replacement := f.attempt.AttemptRecord
	replacement.AttemptID = "att_replacement"
	replacement.SessionID = "ses_replacement"
	replacement.ClaimID = "claim_replacement"
	replacement.Status = AttemptStatusActive
	replacement.Completion = nil
	replacement.CompletionKey = ""
	replacement.CompletionHash = ""
	replacement.CompletedAt = ""
	replacement.RemoteStopState = ""
	replacement.Revision = 1
	replacement.CreatedAt = "2026-01-02T03:05:00Z"
	replacement.UpdatedAt = replacement.CreatedAt
	replacement.ClaimExpiresAt = "2026-01-03T03:04:05Z"
	replacement.State.AttemptID = replacement.AttemptID
	replacement.State.ClaimID = replacement.ClaimID
	replacement.Dispatch.AttemptID = replacement.AttemptID
	attrs, err := attemptRecordRow(replacement)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.tbl.put(context.Background(), "ns", dynamoRowAttempt+replacement.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	if _, err := state.CompleteAttempt(context.Background(), f.attempt.AttemptID, f.attempt.Credential, completion); err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Fatalf("terminal replay bypassed the replacement fence: %v", err)
	}
}

func TestHostedAgentcoreAddEnsureAndRetryAreAtomic(t *testing.T) {
	for _, mode := range []string{"add", "ensure"} {
		t.Run(mode, func(t *testing.T) {
			tbl := newHostedMemTable()
			state := NewDynamoDurableState(tbl, "ns", newMemObjects(), DurableStateOptions{
				ModelRules: ModelRules{Default: "org/default"}, Dispatch: DispatchAgentcore,
				FactoryAPIURL: "http://factory.test", AttemptCredentialProvider: hostedDispatcherCredentials{},
			})
			state.attempts.WithAttemptCredentialProvider(hostedDispatcherCredentials{})
			next := 0
			state.attempts.attemptID = func() (string, error) { next++; return fmt.Sprintf("att_atomic_%d", next), nil }
			item := Item{ID: "a", Prompt: "do", Dir: "./a", Model: "org/m"}
			var err error
			if mode == "add" {
				err = state.Add(context.Background(), item)
			} else {
				err = state.EnsureBacklog(context.Background(), []Item{item})
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(tbl.transactions) != 1 {
				t.Fatalf("admission used %d transactions, want one atomic transaction", len(tbl.transactions))
			}
			kinds := map[string]bool{}
			for _, write := range tbl.transactions[0] {
				kinds[write.kind] = true
			}
			for _, kind := range []string{dynamoRowItem + "a", dynamoRowState + "a", dynamoRowAttempt + "att_atomic_1", dynamoRowOutbox + "att_atomic_1"} {
				if !kinds[kind] {
					t.Errorf("atomic admission omitted %s: %+v", kind, kinds)
				}
			}
			outbox, _, _ := tbl.get(context.Background(), "ns", dynamoRowOutbox+"att_atomic_1")
			if attrStr(outbox, "status") != OutboxStatusRunning {
				t.Fatalf("async intent status = %q, want running", attrStr(outbox, "status"))
			}
			attemptRow, _, _ := tbl.get(context.Background(), "ns", dynamoRowAttempt+"att_atomic_1")
			if attrStr(attemptRow, "credentialHash") == "" || attrStr(attemptRow, "credentialRef") == "" {
				t.Fatal("attempt credential identity was not durable")
			}
			if strings.Contains(attrStr(attemptRow, "doc"), hostedTestSecretValue) {
				t.Fatal("raw deployment secret was persisted")
			}
		})
	}

	t.Run("retry", func(t *testing.T) {
		tbl := newHostedMemTable()
		item := Item{ID: "a", Prompt: "do", Dir: "./a", Model: "org/m"}
		seedHostedItem(tbl, item, 0)
		seedHostedState(t, tbl, item.ID, ItemState{State: StateFailed, AttemptID: "att_old", ClaimID: "claim_old"})
		state := NewDynamoDurableState(tbl, "ns", newMemObjects(), DurableStateOptions{
			ModelRules: ModelRules{Default: "org/default"}, Dispatch: DispatchAgentcore,
			FactoryAPIURL: "http://factory.test", AttemptCredentialProvider: hostedDispatcherCredentials{},
		})
		state.attempts.attemptID = func() (string, error) { return "att_retry", nil }
		if err := state.Retry(context.Background(), item.ID); err != nil {
			t.Fatal(err)
		}
		if len(tbl.transactions) != 1 {
			t.Fatalf("retry used %d transactions, want one", len(tbl.transactions))
		}
		outbox, _, _ := tbl.get(context.Background(), "ns", dynamoRowOutbox+"att_retry")
		if attrStr(outbox, "status") != OutboxStatusRunning {
			t.Fatalf("retry intent status = %q", attrStr(outbox, "status"))
		}
		if _, found, _ := tbl.get(context.Background(), "ns", dynamoRowAttempt+"att_retry"); !found {
			t.Fatal("retry did not create a durable attempt")
		}
	})
}

func TestHostedAgentcoreEnsureBacklogDefersWithoutRuntimeCredentials(t *testing.T) {
	tbl := newHostedMemTable()
	state := NewDynamoDurableState(tbl, "ns", newMemObjects(), DurableStateOptions{
		ModelRules: ModelRules{Default: "org/default"}, Dispatch: DispatchAgentcore,
		FactoryAPIURL: "http://factory.test",
	})
	if err := state.EnsureBacklog(context.Background(), []Item{{ID: "a", Prompt: "do", Dir: "./a"}}); err != nil {
		t.Fatal(err)
	}
	if len(tbl.transactions) != 0 {
		t.Fatal("bootstrap admitted work without runtime metadata")
	}
}

func TestHostedAgentcoreBootstrapAllowsAbsentItemsAndAPIURLOnlyEnvironment(t *testing.T) {
	clearHostedEnvironment(t)
	dir := t.TempDir()
	config := "dispatch: agentcore\nmodel: org/default\nstate:\n  store: dynamodb\n  table: table\n  namespace: ns\n  logs-bucket: logs\nworkspace:\n  store: s3\n  bucket: workspaces\n"
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(HostedConfigDirEnv, dir)
	t.Setenv(TokenEnvVar, "factory-token")
	t.Setenv(AgentcoreFactoryAPIURLEnv, "http://factory.test")
	t.Setenv(AgentcoreRuntimeRegionEnv, "us-east-1")
	t.Setenv(AgentcoreRuntimeTargetEnv, "default")
	if _, err := NewHostedHandlerFromEnvironment(); err != nil {
		t.Fatalf("API-only bootstrap environment was rejected: %v", err)
	}
	t.Setenv(AgentcoreDispatcherEnvVar, "1")
	if _, err := NewAgentcoreDispatcherFromEnvironment(); err == nil {
		t.Fatal("dispatcher constructed without runtime metadata")
	}
	if err := os.WriteFile(filepath.Join(dir, "work.yaml"), []byte("not: [valid"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewHostedHandlerFromEnvironment(); err == nil {
		t.Fatal("malformed staged items were accepted")
	}
}

func TestNewAgentcoreDispatcherFromEnvironmentUsesCDKIdentity(t *testing.T) {
	clearHostedEnvironment(t)
	dir := t.TempDir()
	config := "dispatch: agentcore\nmodel: org/default\nstate:\n  store: dynamodb\n  table: table\n  namespace: ns\n  logs-bucket: logs\nworkspace:\n  store: s3\n  bucket: workspaces\n"
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(HostedConfigDirEnv, dir)
	t.Setenv(AgentcoreRuntimeARNEnv, hostedTestRuntimeARN)
	t.Setenv(AgentcoreRuntimeRegionEnv, "us-east-1")
	t.Setenv(AgentcoreRuntimeQualifierEnv, "DEFAULT")
	t.Setenv(AgentcoreFactoryAPIURLEnv, "http://factory.test")
	t.Setenv(AgentcoreFactoryAPISecretARNEnv, hostedTestSecretARN)
	oldTable, oldObjects := newDynamoTable, newLogObjects
	tbl := newHostedMemTable()
	newDynamoTable = func(context.Context, string) (dynamoTable, error) { return tbl, nil }
	newLogObjects = func(context.Context, string, string) (logObjectStore, error) {
		t.Fatal("the invocation-only dispatcher opened the S3 log mirror")
		return nil, nil
	}
	t.Cleanup(func() { newDynamoTable, newLogObjects = oldTable, oldObjects })
	dispatcher, err := NewAgentcoreDispatcherFromEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	if dispatcher == nil || dispatcher.launcher.deployment.RuntimeARN != hostedTestRuntimeARN {
		t.Fatalf("dispatcher did not retain the CDK runtime identity: %+v", dispatcher)
	}
	if dispatcher.launcher.contextResolver == nil || dispatcher.attempts.contextResolver == nil {
		t.Fatal("dispatcher did not attach the staged context resolver")
	}
}

func TestHostedAgentcoreEnvironmentMetadataAndRequiredDispatcher(t *testing.T) {
	clearHostedEnvironment(t)
	t.Setenv(HostedConfigDirEnv, t.TempDir())
	t.Setenv(AgentcoreRuntimeARNEnv, hostedTestRuntimeARN)
	t.Setenv(AgentcoreRuntimeRegionEnv, "us-east-1")
	t.Setenv(AgentcoreRuntimeQualifierEnv, "DEFAULT")
	t.Setenv(AgentcoreRuntimeTargetEnv, "default")
	t.Setenv(AgentcoreFactoryAPIURLEnv, "http://factory.test")
	t.Setenv(AgentcoreFactoryAPISecretARNEnv, hostedTestSecretARN)
	deployment, present, err := hostedAgentcoreDeploymentFromEnvironment()
	if err != nil || !present {
		t.Fatalf("environment metadata = %+v, %v, %v", deployment, present, err)
	}
	if deployment.Runtime != "strands" || deployment.RuntimeARN != hostedTestRuntimeARN || deployment.FactoryAPISecretArn != hostedTestSecretARN {
		t.Fatalf("wrong environment identity: %+v", deployment)
	}
	if deployment.ScaffoldContractVersion != runtimecontract.LegacyScaffoldContractVersion {
		t.Fatalf("environment-only contract = %d, want legacy fail-closed identity", deployment.ScaffoldContractVersion)
	}
	t.Setenv(AgentcoreFactoryAPISecretARNEnv, "")
	if _, _, err := hostedAgentcoreDeploymentFromEnvironment(); err == nil {
		t.Fatal("incomplete actual runtime identity was accepted")
	}
}
