package factory

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	awslambda "github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdaTypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
)

func writeHostedAttemptRecord(t *testing.T, f hostedDispatcherFixture, record AttemptRecord) {
	t.Helper()
	attrs, err := attemptRecordRow(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.tbl.put(context.Background(), "ns", dynamoRowAttempt+record.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
}

func TestHostedAgentcoreReturnedAcceptedCallIsReconciledOnDuplicate(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	now := f.store.now()
	record := f.attempt.AttemptRecord
	record.InvocationState = AttemptInvocationInvoking
	record.ExecutionState = AttemptExecutionUnclaimed
	record.InvocationCallState = AttemptInvocationCallReturned
	record.InvocationCallOutcome = AttemptInvocationCallAccepted
	record.InvocationCallReturnedAt = now.UTC().Format(time.RFC3339Nano)
	record.InvocationCallExpiresAt = now.Add(agentcoreInvokeTimeout).UTC().Format(time.RFC3339Nano)
	record.ClaimExpiresAt = now.Add(AttemptClaimLease).UTC().Format(time.RFC3339Nano)
	writeHostedAttemptRecord(t, f, record)

	if err := f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)); err != nil {
		t.Fatalf("returned/accepted crash window was not reconciled: %v", err)
	}
	latest, err := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if normalizedAttemptInvocationState(latest) != AttemptInvocationAccepted {
		t.Fatalf("returned/accepted call remained unaccepted: %+v", latest)
	}
}

type hostedAbortingClaimStore struct {
	*DynamoAttemptStore
}

func (s *hostedAbortingClaimStore) TryMarkAttemptInvoking(ctx context.Context, id, claimID string) (bool, error) {
	if _, err := s.DynamoAttemptStore.TryMarkAttemptInvoking(ctx, id, claimID); err != nil {
		return false, err
	}
	if err := s.MarkAttemptAccepted(ctx, id, claimID); err != nil {
		return false, err
	}
	record, err := s.GetAttempt(ctx, id)
	if err != nil {
		return false, err
	}
	if err := s.AbortAttempt(ctx, record.ItemID, id, claimID); err != nil {
		return false, err
	}
	return false, nil
}

type hostedLosingClaimStore struct {
	*DynamoAttemptStore
}

func (s *hostedLosingClaimStore) TryMarkAttemptInvoking(ctx context.Context, id, claimID string) (bool, error) {
	// Simulate another delivery winning between the caller's read and its
	// conditional claim. The durable row is invoking, but this caller did not
	// perform the runtime call.
	_, err := s.DynamoAttemptStore.TryMarkAttemptInvoking(ctx, id, claimID)
	return false, err
}

func TestHostedAgentcoreClaimLoserDoesNotAcknowledgeUnresolvedWinner(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	f.launcher.attempts = &hostedLosingClaimStore{DynamoAttemptStore: f.store}
	invoked := false
	f.launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		invoked = true
		return agentcoreRuntimeAcceptance{StatusCode: 202}, nil
	}
	err := f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID))
	if err == nil || !strings.Contains(err.Error(), "unresolved outcome") {
		t.Fatalf("claim loser acknowledged an unresolved winner: %v", err)
	}
	if invoked {
		t.Fatal("the claim loser invoked the runtime")
	}
}

type hostedDrainFaultTable struct {
	*hostedMemTable
	failAttemptRead bool
}

func (t *hostedDrainFaultTable) transact(context.Context, string, []durableWrite) error {
	t.failAttemptRead = true
	return errors.New("injected abort transaction failure")
}

func (t *hostedDrainFaultTable) get(ctx context.Context, ns, kind string) (map[string]types.AttributeValue, bool, error) {
	if t.failAttemptRead && strings.HasPrefix(kind, dynamoRowAttempt) {
		return nil, false, errors.New("injected fresh attempt read failure")
	}
	return t.hostedMemTable.get(ctx, ns, kind)
}

type hostedExpiryRaceTable struct {
	*hostedMemTable
	beforeTransact func()
}

func (t *hostedExpiryRaceTable) transact(ctx context.Context, ns string, writes []durableWrite) error {
	if t.beforeTransact != nil {
		before := t.beforeTransact
		t.beforeTransact = nil
		before()
	}
	return t.hostedMemTable.transact(ctx, ns, writes)
}

func newHostedExpiryRaceFixture(t *testing.T) (*hostedExpiryRaceTable, *DynamoAttemptStore, Attempt) {
	t.Helper()
	base := newHostedMemTable()
	race := &hostedExpiryRaceTable{hostedMemTable: base}
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	seedHostedItem(base, item, 0)
	store := NewDynamoAttemptStore(race, "ns", newMemObjects(), nil)
	store.WithAttemptCredentialProvider(hostedDispatcherCredentials{})
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: item, SessionID: "ses_expiry_race", FactoryAPIURL: "http://factory.test", HostedAdmission: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return race, store, attempt
}

func TestHostedAgentcoreClaimLoserReconcilesFreshAbort(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	f.launcher.attempts = &hostedAbortingClaimStore{DynamoAttemptStore: f.store}
	var stops int
	f.launcher.stop = func(_ context.Context, inv agentcoreRuntimeStopInvocation) error {
		stops++
		if inv.sessionID != f.attempt.SessionID {
			t.Fatalf("wrong session stopped after claim race: %+v", inv)
		}
		return nil
	}
	if err := f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)); err != nil {
		t.Fatalf("fresh abort was acknowledged without reconciliation: %v", err)
	}
	if stops != 1 {
		t.Fatalf("fresh abort stop calls = %d, want one", stops)
	}
	record, err := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
	if err != nil || record.RemoteStopState != AttemptRemoteStopConfirmed {
		t.Fatalf("fresh abort was not confirmed: %+v, %v", record, err)
	}
}

func TestHostedAgentcoreClaimTransitionPinsObservedExpiry(t *testing.T) {
	race, store, attempt := newHostedExpiryRaceFixture(t)
	record := attempt.AttemptRecord
	race.beforeTransact = func() {
		record.ClaimExpiresAt = store.now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
		attrs, err := attemptRecordRow(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := race.put(context.Background(), "ns", dynamoRowAttempt+record.AttemptID, attrs); err != nil {
			t.Fatal(err)
		}
	}
	won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	if won {
		t.Fatal("a stale read renewed an expired claim")
	}
	latest, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if normalizedAttemptInvocationState(latest) != AttemptInvocationClaimed {
		t.Fatalf("expired claim transitioned to invoking: %+v", latest)
	}
}

func TestHostedAgentcoreCallRenewalPinsObservedExpiry(t *testing.T) {
	race, store, attempt := newHostedExpiryRaceFixture(t)
	if won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	if _, began, err := store.BeginAttemptInvocationCall(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !began {
		t.Fatalf("begin invocation call = %v, %v", began, err)
	}
	if _, attempted, err := store.MarkAttemptInvocationAttempted(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !attempted {
		t.Fatalf("mark attempted = %v, %v", attempted, err)
	}
	record, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	race.beforeTransact = func() {
		record.InvocationCallExpiresAt = store.now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
		attrs, err := attemptRecordRow(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := race.put(context.Background(), "ns", dynamoRowAttempt+record.AttemptID, attrs); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RenewAttemptInvocationCall(context.Background(), attempt.AttemptID, attempt.ClaimID); err == nil {
		t.Fatal("a stale read renewed an expired invocation call")
	}
	latest, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if !attemptInvocationCallExpired(latest, store.now()) {
		t.Fatalf("renewal changed the expired call lease: %+v", latest)
	}
}

func TestHostedAgentcoreReturnedMarkerRemainsWritableAfterCallExpiry(t *testing.T) {
	_, store, attempt := newHostedExpiryRaceFixture(t)
	if won, err := store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	if _, began, err := store.BeginAttemptInvocationCall(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !began {
		t.Fatalf("begin invocation call = %v, %v", began, err)
	}
	if _, attempted, err := store.MarkAttemptInvocationAttempted(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !attempted {
		t.Fatalf("mark attempted = %v, %v", attempted, err)
	}
	record, err := store.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	record.InvocationCallExpiresAt = store.now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	attrs, err := attemptRecordRow(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.tbl.put(context.Background(), "ns", dynamoRowAttempt+record.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReturnAttemptInvocationCall(context.Background(), attempt.AttemptID, attempt.ClaimID, AttemptInvocationCallAccepted); err != nil {
		t.Fatalf("returned marker could not be written after call expiry: %v", err)
	}
}

func TestHostedAgentcoreExpiredCallLeaseStopsExactSessionWithLiveClaim(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	if won, err := f.store.TryMarkAttemptInvoking(context.Background(), f.attempt.AttemptID, f.attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	if _, began, err := f.store.BeginAttemptInvocationCall(context.Background(), f.attempt.AttemptID, f.attempt.ClaimID); err != nil || !began {
		t.Fatalf("begin invocation call = %v, %v", began, err)
	}
	if _, attempted, err := f.store.MarkAttemptInvocationAttempted(context.Background(), f.attempt.AttemptID, f.attempt.ClaimID); err != nil || !attempted {
		t.Fatalf("mark attempted = %v, %v", attempted, err)
	}
	record, err := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	now := f.store.now()
	record.ClaimExpiresAt = now.Add(AttemptClaimLease).UTC().Format(time.RFC3339Nano)
	record.InvocationCallExpiresAt = now.Add(-time.Second).UTC().Format(time.RFC3339Nano)
	writeHostedAttemptRecord(t, f, record)
	var stops int
	f.launcher.stop = func(_ context.Context, inv agentcoreRuntimeStopInvocation) error {
		stops++
		if inv.sessionID != f.attempt.SessionID {
			t.Fatalf("wrong session stopped: %+v", inv)
		}
		return nil
	}
	if err := f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)); err != nil {
		t.Fatalf("expired call lease was not recovered: %v", err)
	}
	if stops != 1 {
		t.Fatalf("exact-session stop calls = %d, want one", stops)
	}
	latest, err := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
	if err != nil || latest.RemoteStopState != AttemptRemoteStopConfirmed {
		t.Fatalf("expired call was not stopped and confirmed: %+v, %v", latest, err)
	}
}

type hostedRecoveryClientFunc func(context.Context, *awslambda.InvokeInput, ...func(*awslambda.Options)) (*awslambda.InvokeOutput, error)

func (f hostedRecoveryClientFunc) Invoke(ctx context.Context, input *awslambda.InvokeInput, options ...func(*awslambda.Options)) (*awslambda.InvokeOutput, error) {
	return f(ctx, input, options...)
}

func TestHostedAgentcoreExpiryCallsFactoryRecoveryBeforeFailure(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	const functionARN = "arn:aws:lambda:us-east-1:123456789012:function:factory-recovery"
	calls := 0
	f.dispatch.recoveryFunctionARN = functionARN
	f.dispatch.recovery = hostedRecoveryClientFunc(func(_ context.Context, input *awslambda.InvokeInput, _ ...func(*awslambda.Options)) (*awslambda.InvokeOutput, error) {
		calls++
		if aws.ToString(input.FunctionName) != functionARN || input.InvocationType != lambdaTypes.InvocationTypeRequestResponse {
			t.Fatalf("wrong recovery invocation: %+v", input)
		}
		var event HostedRecoveryEvent
		if err := json.Unmarshal(input.Payload, &event); err != nil {
			t.Fatal(err)
		}
		if event.AttemptID != f.attempt.AttemptID || event.ClaimID != f.attempt.ClaimID || event.ExpectedRevision != f.attempt.Revision {
			t.Fatalf("wrong recovery fence: %+v", event)
		}
		if strings.Contains(string(input.Payload), hostedTestSecretValue) || strings.Contains(string(input.Payload), f.attempt.Credential) {
			t.Fatal("recovery event contains credential material")
		}
		recovered := f.attempt.AttemptRecord
		recovered.Status = AttemptStatusDone
		recovered.Completion = &AttemptCompletion{ClaimID: recovered.ClaimID, Status: AttemptStatusDone}
		recovered.CompletedAt = f.store.now().UTC().Format(time.RFC3339Nano)
		recovered.Revision++
		writeHostedAttemptRecord(t, f, recovered)
		response, err := json.Marshal(HostedRecoveryResult{
			AttemptID: event.AttemptID, ClaimID: event.ClaimID, Revision: recovered.Revision,
			Status: AttemptStatusDone, Recovered: true, Terminal: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return &awslambda.InvokeOutput{StatusCode: 200, Payload: response}, nil
	})
	record := f.attempt.AttemptRecord
	record.ClaimExpiresAt = f.store.now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	writeHostedAttemptRecord(t, f, record)
	var stops int
	f.launcher.stop = func(context.Context, agentcoreRuntimeStopInvocation) error {
		stops++
		return nil
	}
	if err := f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)); err != nil {
		t.Fatalf("factory recovery was not used: %v", err)
	}
	if calls != 1 || stops != 0 {
		t.Fatalf("recovery calls=%d stops=%d, want one and zero", calls, stops)
	}
}

func TestHostedAgentcoreRecoveryFailureRemainsRetryable(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	f.dispatch.recoveryFunctionARN = "arn:aws:lambda:us-east-1:123456789012:function:factory-recovery"
	f.dispatch.recovery = hostedRecoveryClientFunc(func(context.Context, *awslambda.InvokeInput, ...func(*awslambda.Options)) (*awslambda.InvokeOutput, error) {
		return nil, errors.New("transient recovery failure")
	})
	record := f.attempt.AttemptRecord
	record.ClaimExpiresAt = f.store.now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	writeHostedAttemptRecord(t, f, record)
	var stops int
	f.launcher.stop = func(context.Context, agentcoreRuntimeStopInvocation) error {
		stops++
		return nil
	}
	err := f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID))
	if err == nil || !strings.Contains(err.Error(), "invoking the factory recovery entrypoint") {
		t.Fatalf("recovery failure was acknowledged: %v", err)
	}
	if stops != 0 {
		t.Fatal("recovery failure requested a remote stop")
	}
	latest, getErr := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
	if getErr != nil || latest.Status != AttemptStatusActive {
		t.Fatalf("recovery failure changed the durable attempt: %+v, %v", latest, getErr)
	}
}

func TestValidateHostedModelsWithRulesAgentCoreRequiresDeployedDefault(t *testing.T) {
	items := []Item{{ID: "a", Model: "org/item"}}
	if err := ValidateHostedModelsWithRules(items, ModelRules{IgnoresItemModels: true}); err == nil || !strings.Contains(err.Error(), "sets none") {
		t.Fatalf("AgentCore item model bypassed the deployed-default rule: %v", err)
	}
}

func TestConfigureHostedAgentcoreRejectsCrossRegionState(t *testing.T) {
	clearHostedEnvironment(t)
	t.Setenv(AgentcoreRuntimeARNEnv, hostedTestRuntimeARN)
	t.Setenv(AgentcoreRuntimeRegionEnv, "us-east-1")
	t.Setenv(AgentcoreRuntimeQualifierEnv, "DEFAULT")
	t.Setenv(AgentcoreFactoryAPIURLEnv, "http://factory.test")
	t.Setenv(AgentcoreFactoryAPISecretARNEnv, hostedTestSecretARN)
	hc := FactoryConfig{
		Dispatch: DispatchAgentcore, Model: "org/default",
		State:     &StateConfig{Store: StateDynamoDB, Table: "table", Namespace: "ns", LogsBucket: "logs", Region: "us-west-2"},
		Workspace: &WorkspaceConfig{Store: "s3", Bucket: "factory-workspaces"},
	}
	if _, _, err := configureHostedAgentcore(context.Background(), &hc, true); err == nil || !strings.Contains(err.Error(), "state region") {
		t.Fatalf("cross-region hosted state was accepted: %v", err)
	}
}

func TestParseHostedRecoveryEventRejectsForeignOrExtraInput(t *testing.T) {
	valid := json.RawMessage(`{"attemptId":"att_recovery","claimId":"claim_1","expectedRevision":3}`)
	event, err := ParseHostedRecoveryEvent(valid)
	if err != nil || event.AttemptID != "att_recovery" || event.ClaimID != "claim_1" || event.ExpectedRevision != 3 {
		t.Fatalf("valid recovery event = %+v, %v", event, err)
	}
	for _, raw := range []json.RawMessage{
		json.RawMessage(`{"attemptId":"att_recovery","claimId":"claim_1","credential":"raw"}`),
		json.RawMessage(`{"attemptId":"att_recovery","claimId":"claim_1"} trailing`),
		json.RawMessage(`{"attemptId":"foreign","claimId":"claim_1"}`),
		json.RawMessage(`{"attemptId":"att_recovery","claimId":""}`),
	} {
		if _, err := ParseHostedRecoveryEvent(raw); err == nil {
			t.Fatalf("invalid recovery event was accepted: %s", raw)
		}
	}
}

func prepareHostedRecoveryFixture(t *testing.T) (hostedDispatcherFixture, *DynamoDurableState) {
	t.Helper()
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Instructions: "first"},
		{Name: "two", Instructions: "second"},
	}}
	item := Item{ID: "wf", Workflow: "wf", Instructions: "brief", Dir: "./wf", Model: "org/m"}
	f := newHostedDispatcherFixture(t, item, workflows)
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
	if err := f.store.objects.put(context.Background(), f.attempt.LogKey, string(transcript)); err != nil {
		t.Fatal(err)
	}
	if err := f.store.objects.put(context.Background(), "workspaces/staging/wf/"+f.attempt.AttemptID+"/"+f.attempt.ClaimID+".tar.gz", "workspace"); err != nil {
		t.Fatal(err)
	}
	record := f.attempt.AttemptRecord
	record.ClaimExpiresAt = f.store.now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	writeHostedAttemptRecord(t, f, record)
	state := NewDynamoDurableState(f.tbl, "ns", f.store.objects, DurableStateOptions{
		Workflows: workflows, DefaultWorkflow: "wf", Dispatch: DispatchAgentcore,
		FactoryAPIURL: f.hc.DispatchAgentcoreFactoryAPIURL, AttemptCredentialProvider: hostedDispatcherCredentials{},
	})
	state.attempts = f.store
	state.now = f.store.now
	return f, state
}

func TestHostedAgentcoreRecoveryUsesFinalTranscriptAndChainsOnce(t *testing.T) {
	f, state := prepareHostedRecoveryFixture(t)
	event := HostedRecoveryEvent{AttemptID: f.attempt.AttemptID, ClaimID: f.attempt.ClaimID, ExpectedRevision: f.attempt.Revision}
	record, recovered, err := state.RecoverHostedAttempt(context.Background(), event)
	if err != nil || !recovered {
		t.Fatalf("final transcript recovery = %+v, %v, %v", record, recovered, err)
	}
	if record.Status != AttemptStatusDone {
		t.Fatalf("recovered status = %q, want done", record.Status)
	}
	rows, err := f.tbl.queryPrefix(context.Background(), "ns", dynamoRowAttempt)
	if err != nil || len(rows) != 2 {
		t.Fatalf("recovery admitted %d attempts, want two: %v", len(rows), err)
	}
	// Replaying with the latest durable revision is authenticated by the stored
	// completion identity and must not admit a sibling workflow step.
	event.ExpectedRevision = record.Revision
	replayed, recovered, err := state.RecoverHostedAttempt(context.Background(), event)
	if err != nil || !recovered || !IsAttemptTerminal(replayed.Status) {
		t.Fatalf("terminal recovery replay = %+v, %v, %v", replayed, recovered, err)
	}
	rows, err = f.tbl.queryPrefix(context.Background(), "ns", dynamoRowAttempt)
	if err != nil || len(rows) != 2 {
		t.Fatalf("replay admitted another attempt: rows=%d err=%v", len(rows), err)
	}
}

func TestHostedAgentcoreTerminalDuplicateReplaysMissingWorkflowChild(t *testing.T) {
	f, _ := prepareHostedRecoveryFixture(t)
	logLocation := "s3://factory-logs/logs/attempts/" + f.attempt.AttemptID + "/transcript.json"
	workspaceLocation := "s3://factory-workspaces/workspaces/staging/wf/" + f.attempt.AttemptID + "/" + f.attempt.ClaimID + ".tar.gz"
	_, err := f.store.CompleteAttempt(context.Background(), f.attempt.AttemptID, f.attempt.Credential, AttemptCompletion{
		AttemptID: f.attempt.AttemptID, ClaimID: f.attempt.ClaimID, Status: AttemptStatusDone, Result: "done",
		LogLocation: logLocation, WorkspaceLocation: workspaceLocation, WorkspaceCommitted: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := f.tbl.queryPrefix(context.Background(), "ns", dynamoRowAttempt)
	if err != nil || len(rows) != 1 {
		t.Fatalf("test setup admitted a child before duplicate delivery: rows=%d err=%v", len(rows), err)
	}
	if err := f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)); err != nil {
		t.Fatalf("terminal duplicate did not replay workflow admission: %v", err)
	}
	rows, err = f.tbl.queryPrefix(context.Background(), "ns", dynamoRowAttempt)
	if err != nil || len(rows) != 2 {
		t.Fatalf("terminal duplicate left the workflow without its child: rows=%d err=%v", len(rows), err)
	}
}

func TestHostedAgentcoreDrainMarkerRefusesWorkflowAdmission(t *testing.T) {
	f, state := prepareHostedRecoveryFixture(t)
	logLocation := "s3://factory-logs/logs/attempts/" + f.attempt.AttemptID + "/transcript.json"
	workspaceLocation := "s3://factory-workspaces/workspaces/staging/wf/" + f.attempt.AttemptID + "/" + f.attempt.ClaimID + ".tar.gz"
	record, err := f.store.CompleteAttempt(context.Background(), f.attempt.AttemptID, f.attempt.Credential, AttemptCompletion{
		AttemptID: f.attempt.AttemptID, ClaimID: f.attempt.ClaimID, Status: AttemptStatusDone, Result: "done",
		LogLocation: logLocation, WorkspaceLocation: workspaceLocation, WorkspaceCommitted: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.dispatch.writeAgentcoreDrainMarker(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := state.admitHostedWorkflowAttempt(context.Background(), record, "workflow:"+record.AttemptID); err == nil || !strings.Contains(err.Error(), "quiesced") {
		t.Fatalf("workflow admission crossed the drain fence: %v", err)
	}
	rows, err := f.tbl.queryPrefix(context.Background(), "ns", dynamoRowAttempt)
	if err != nil || len(rows) != 1 {
		t.Fatalf("drain-fenced workflow admitted a child: rows=%d err=%v", len(rows), err)
	}
}

func TestHostedAgentcoreDrainMarkerGuardsAdmissionTransaction(t *testing.T) {
	race, store, _ := newHostedExpiryRaceFixture(t)
	item := Item{ID: "b", Instructions: "do b", Dir: "./b", Model: "org/m"}
	race.beforeTransact = func() {
		if err := race.put(context.Background(), "ns", AgentcoreDrainRowKey, map[string]types.AttributeValue{
			"id": sAttr("agentcore"),
		}); err != nil {
			t.Fatal(err)
		}
	}
	_, err := store.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: item, CreateItem: true, HostedAdmission: true,
		FactoryAPIURL: "http://factory.test", SessionID: "ses_drain_race",
	})
	if err == nil {
		t.Fatal("admission committed after the drain marker appeared")
	}
	rows, queryErr := race.queryPrefix(context.Background(), "ns", dynamoRowAttempt)
	if queryErr != nil || len(rows) != 1 {
		t.Fatalf("drain race created an attempt: rows=%d err=%v", len(rows), queryErr)
	}
}

func TestHostedAgentcoreDrainMarkerRefusesOrdinaryAbort(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	if err := f.dispatch.writeAgentcoreDrainMarker(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := f.store.AbortAttempt(context.Background(), f.attempt.ItemID, f.attempt.AttemptID, f.attempt.ClaimID); err == nil || !strings.Contains(err.Error(), "quiesced") {
		t.Fatalf("ordinary abort crossed the drain fence: %v", err)
	}
	if err := f.store.AbortAttempt(withAgentcoreDrainContext(context.Background()), f.attempt.ItemID, f.attempt.AttemptID, f.attempt.ClaimID); err != nil {
		t.Fatalf("drain-owned abort was refused: %v", err)
	}
}

func TestHostedAgentcoreRecoveryResponseMustMatchDurableState(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	f.dispatch.recoveryFunctionARN = "arn:aws:lambda:us-east-1:123456789012:function:factory-recovery"
	f.dispatch.recovery = hostedRecoveryClientFunc(func(context.Context, *awslambda.InvokeInput, ...func(*awslambda.Options)) (*awslambda.InvokeOutput, error) {
		response, err := json.Marshal(HostedRecoveryResult{
			AttemptID: f.attempt.AttemptID, ClaimID: f.attempt.ClaimID, Revision: f.attempt.Revision,
			Status: AttemptStatusDone, Recovered: true, Terminal: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return &awslambda.InvokeOutput{StatusCode: 200, Payload: response}, nil
	})
	record := f.attempt.AttemptRecord
	record.ClaimExpiresAt = f.store.now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	writeHostedAttemptRecord(t, f, record)
	var stops int
	f.launcher.stop = func(context.Context, agentcoreRuntimeStopInvocation) error {
		stops++
		return nil
	}
	err := f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID))
	if err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("stale recovery response was accepted: %v", err)
	}
	if stops != 0 {
		t.Fatal("stale recovery response requested a remote stop")
	}
	latest, getErr := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
	if getErr != nil || latest.Status != AttemptStatusActive {
		t.Fatalf("stale recovery response changed the attempt: %+v, %v", latest, getErr)
	}
}

func TestHostedAgentcoreDrainStopsActiveSessionWithoutChaining(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	if won, err := f.store.TryMarkAttemptInvoking(context.Background(), f.attempt.AttemptID, f.attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	if err := f.store.MarkAttemptAccepted(context.Background(), f.attempt.AttemptID, f.attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	var stops int
	f.launcher.stop = func(_ context.Context, inv agentcoreRuntimeStopInvocation) error {
		stops++
		if inv.sessionID != f.attempt.SessionID {
			t.Fatalf("wrong session drained: %+v", inv)
		}
		return nil
	}
	if err := f.dispatch.HandleEvent(context.Background(), json.RawMessage(`{"drain":true}`)); err != nil {
		t.Fatalf("AgentCore drain failed: %v", err)
	}
	if stops != 1 {
		t.Fatalf("drain stop calls = %d, want one", stops)
	}
	record, err := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
	if err != nil || record.Status != AttemptStatusAborted || record.RemoteStopState != AttemptRemoteStopConfirmed {
		t.Fatalf("drained attempt = %+v, %v", record, err)
	}
	rows, err := f.tbl.queryPrefix(context.Background(), "ns", dynamoRowAttempt)
	if err != nil || len(rows) != 1 {
		t.Fatalf("drain chained another attempt: rows=%d err=%v", len(rows), err)
	}
}

func TestHostedAgentcoreDrainFinishesResidualAbortControl(t *testing.T) {
	for _, controlStatus := range []string{OutboxStatusPending, OutboxStatusDone} {
		t.Run(controlStatus, func(t *testing.T) {
			f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
			if err := f.store.AbortAttempt(context.Background(), f.attempt.ItemID, f.attempt.AttemptID, f.attempt.ClaimID); err != nil {
				t.Fatal(err)
			}
			marker, found, err := f.tbl.get(context.Background(), "ns", dynamoRowAbort+f.attempt.ItemID)
			if err != nil || !found {
				t.Fatalf("abort marker = found %v, err %v", found, err)
			}
			controlID := attrStr(marker, "attemptId")
			record, err := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
			if err != nil {
				t.Fatal(err)
			}
			record.RemoteStopState = AttemptRemoteStopConfirmed
			writeHostedAttemptRecord(t, f, record)
			controlRow, found, err := f.tbl.get(context.Background(), "ns", dynamoRowOutbox+controlID)
			if err != nil || !found {
				t.Fatalf("abort control = found %v, err %v", found, err)
			}
			controlRow["status"] = sAttr(controlStatus)
			if err := f.tbl.put(context.Background(), "ns", dynamoRowOutbox+controlID, controlRow); err != nil {
				t.Fatal(err)
			}
			if err := f.dispatch.HandleEvent(context.Background(), json.RawMessage(`{"drain":true}`)); err != nil {
				t.Fatalf("residual abort control was not drained: %v", err)
			}
			if _, found, err := f.tbl.get(context.Background(), "ns", dynamoRowAbort+f.attempt.ItemID); err != nil || found {
				t.Fatalf("residual abort marker remains: found=%v err=%v", found, err)
			}
			controlRow, _, err = f.tbl.get(context.Background(), "ns", dynamoRowOutbox+controlID)
			if err != nil || attrStr(controlRow, "status") != OutboxStatusDone {
				t.Fatalf("residual control was not completed: %+v, %v", controlRow, err)
			}
		})
	}
}

func TestHostedAgentcoreDrainDoesNotSuppressFreshReadFailure(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	fault := &hostedDrainFaultTable{hostedMemTable: f.tbl}
	f.store.tbl = fault
	f.dispatch.table = fault
	err := f.dispatch.HandleEvent(context.Background(), json.RawMessage(`{"drain":true}`))
	if err == nil || !strings.Contains(err.Error(), "fresh AgentCore attempt") {
		t.Fatalf("drain suppressed the fresh read failure: %v", err)
	}
}

func TestHostedAgentcoreDrainRefusesWorkAdmittedDuringDrain(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	if won, err := f.store.TryMarkAttemptInvoking(context.Background(), f.attempt.AttemptID, f.attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	if err := f.store.MarkAttemptAccepted(context.Background(), f.attempt.AttemptID, f.attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	f.launcher.stop = func(context.Context, agentcoreRuntimeStopInvocation) error {
		// Simulate a completion committing a workflow child after the drain's
		// initial snapshot but before its final scan.
		child := f.attempt.AttemptRecord
		child.AttemptID = "att_drain_child"
		child.ClaimID = "claim_drain_child"
		child.SessionID = "ses_drain_child"
		child.Status = AttemptStatusActive
		child.Dispatch.AttemptID = child.AttemptID
		child.State.AttemptID = child.AttemptID
		child.State.ClaimID = child.ClaimID
		child.Completion = nil
		child.CompletedAt = ""
		child.RemoteStopState = ""
		child.Revision = 1
		writeHostedAttemptRecord(t, f, child)
		return nil
	}
	err := f.dispatch.HandleEvent(context.Background(), json.RawMessage(`{"drain":true}`))
	if err == nil || !strings.Contains(err.Error(), "retry the drain") {
		t.Fatalf("drain acknowledged work admitted during the snapshot: %v", err)
	}
	if _, err := f.store.GetAttempt(context.Background(), "att_drain_child"); err != nil {
		t.Fatalf("the newly admitted work was not retained for retry: %v", err)
	}
}

func TestHostedAgentcoreTerminalReplayRefusesPendingRemoteStop(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	completion := AttemptCompletion{ClaimID: f.attempt.ClaimID, Status: AttemptStatusFailed, Error: "failed"}
	if _, err := f.store.CompleteAttempt(context.Background(), f.attempt.AttemptID, f.attempt.Credential, completion); err != nil {
		t.Fatal(err)
	}
	record, err := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	record.RemoteStopState = AttemptRemoteStopPending
	writeHostedAttemptRecord(t, f, record)
	if _, err := f.store.CompleteAttempt(context.Background(), f.attempt.AttemptID, f.attempt.Credential, completion); err == nil || !strings.Contains(err.Error(), "stop confirmation") {
		t.Fatalf("terminal replay bypassed pending remote stop: %v", err)
	}
}
