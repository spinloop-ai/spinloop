package factory

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func hostedReplayState(f hostedDispatcherFixture, workflows map[string][]WorkflowStep, defaultWorkflow string) *DynamoDurableState {
	state := NewDynamoDurableState(f.tbl, "ns", f.store.objects, DurableStateOptions{
		Workflows: workflows, DefaultWorkflow: defaultWorkflow, Dispatch: DispatchAgentcore,
		FactoryAPIURL: f.hc.DispatchAgentcoreFactoryAPIURL, AttemptCredentialProvider: hostedDispatcherCredentials{},
	})
	state.attempts = f.store
	return state
}

func completeHostedReplayFixture(t *testing.T, f hostedDispatcherFixture, state *DynamoDurableState) AttemptCompletion {
	t.Helper()
	f.store.WithLogConfig("factory-logs", "logs")
	f.store.WithWorkspaceConfig("factory-workspaces", "workspaces")
	logLocation := "s3://factory-logs/logs/attempts/" + f.attempt.AttemptID + "/transcript.json"
	workspaceLocation := "s3://factory-workspaces/workspaces/staging/" + f.attempt.ItemID + "/" + f.attempt.AttemptID + "/" + f.attempt.ClaimID + ".tar.gz"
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
	if err := f.store.objects.put(context.Background(), "workspaces/staging/"+f.attempt.ItemID+"/"+f.attempt.AttemptID+"/"+f.attempt.ClaimID+".tar.gz", "workspace"); err != nil {
		t.Fatal(err)
	}
	completion := AttemptCompletion{
		ClaimID: f.attempt.ClaimID, Status: AttemptStatusDone, Result: "done",
		LogLocation: logLocation, WorkspaceLocation: workspaceLocation, WorkspaceCommitted: true,
	}
	if _, err := state.CompleteAttempt(context.Background(), f.attempt.AttemptID, f.attempt.Credential, completion); err != nil {
		t.Fatalf("initial hosted completion: %v", err)
	}
	return completion
}

func hostedAttemptRecords(t *testing.T, f hostedDispatcherFixture) []AttemptRecord {
	t.Helper()
	rows, err := f.tbl.queryPrefix(context.Background(), "ns", dynamoRowAttempt)
	if err != nil {
		t.Fatal(err)
	}
	records := make([]AttemptRecord, 0, len(rows))
	for _, row := range rows {
		record, err := f.store.decodeAttemptRow(row, attemptRowKey(row))
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	return records
}

func TestHostedAgentcoreCompletionReplayRejectsWrongCredential(t *testing.T) {
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Instructions: "first"},
		{Name: "two", Instructions: "second"},
	}}
	item := Item{ID: "wf", Workflow: "wf", Instructions: "brief", Dir: "./wf", Model: "org/m"}
	f := newHostedDispatcherFixture(t, item, workflows)
	state := hostedReplayState(f, workflows, "")
	completion := completeHostedReplayFixture(t, f, state)
	before := hostedAttemptRecords(t, f)
	if len(before) != 2 {
		t.Fatalf("initial completion admitted %d attempts, want two", len(before))
	}

	if _, err := state.CompleteAttempt(context.Background(), f.attempt.AttemptID, "wrong-credential", completion); err == nil || !strings.Contains(err.Error(), "credential") {
		t.Fatalf("wrong-credential replay error = %v, want an authentication refusal", err)
	}
	after := hostedAttemptRecords(t, f)
	if len(after) != len(before) {
		t.Fatalf("wrong-credential replay changed attempt count from %d to %d", len(before), len(after))
	}
}

func TestHostedAgentcorePendingDispatchFailsClosed(t *testing.T) {
	f := newHostedDispatcherFixture(t, Item{ID: "a", Instructions: "do", Dir: "./a"}, nil)
	row, _, err := f.tbl.get(context.Background(), "ns", dynamoRowOutbox+f.attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	row["status"] = sAttr(OutboxStatusPending)
	if err := f.tbl.put(context.Background(), "ns", dynamoRowOutbox+f.attempt.AttemptID, row); err != nil {
		t.Fatal(err)
	}
	calls := 0
	f.launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		calls++
		return agentcoreRuntimeAcceptance{StatusCode: 202}, nil
	}
	if err := f.dispatch.HandleEvent(context.Background(), f.event(f.attempt.AttemptID)); err == nil || !strings.Contains(err.Error(), "non-running") {
		t.Fatalf("pending direct dispatch error = %v, want a non-running refusal", err)
	}
	if calls != 0 {
		t.Fatalf("pending direct dispatch invoked the runtime %d times", calls)
	}
}

func TestHostedAgentcoreWorkflowReplayChecksExactNextAdmission(t *testing.T) {
	for _, test := range []struct {
		name            string
		defaultWorkflow string
		itemWorkflow    string
	}{
		{name: "explicit workflow", itemWorkflow: "wf"},
		{name: "default workflow", defaultWorkflow: "wf"},
	} {
		t.Run(test.name, func(t *testing.T) {
			workflows := map[string][]WorkflowStep{"wf": {
				{Name: "one", Instructions: "first"},
				{Name: "two", Instructions: "second"},
			}}
			item := Item{ID: "wf", Workflow: test.itemWorkflow, Instructions: "brief", Dir: "./wf", Model: "org/m"}
			f := newHostedDispatcherFixtureWithDefault(t, item, workflows, test.defaultWorkflow)
			state := hostedReplayState(f, workflows, test.defaultWorkflow)
			completion := completeHostedReplayFixture(t, f, state)
			records := hostedAttemptRecords(t, f)
			if len(records) != 2 {
				t.Fatalf("completion admitted %d attempts, want two", len(records))
			}
			var next AttemptRecord
			for _, record := range records {
				if record.AttemptID != f.attempt.AttemptID {
					next = record
				}
			}
			if next.AttemptID == "" || next.Step != "two" || next.StepIndex == nil || *next.StepIndex != 1 {
				t.Fatalf("wrong next workflow attempt: %+v", next)
			}
			if next.SessionID != deterministicAgentcoreSessionID("workflow:"+f.attempt.AttemptID) {
				t.Fatalf("next attempt has wrong deterministic session: %q", next.SessionID)
			}
			if next.Dispatch.Item.Workflow != test.itemWorkflow || next.Dispatch.Launch == nil || next.Dispatch.Launch.Workflow != "wf" || next.Dispatch.Launch.Instructions != "second" {
				t.Fatalf("next attempt has wrong authored/launch identity: %+v", next.Dispatch)
			}

			// A valid identical delivery remains idempotent and creates no sibling.
			if _, err := state.CompleteAttempt(context.Background(), f.attempt.AttemptID, f.attempt.Credential, completion); err != nil {
				t.Fatalf("exact workflow replay failed: %v", err)
			}
			if got := len(hostedAttemptRecords(t, f)); got != 2 {
				t.Fatalf("exact workflow replay admitted a sibling: %d attempts", got)
			}
		})
	}
}

func TestHostedAgentcoreWorkflowReplayRejectsDifferentSessionWork(t *testing.T) {
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Instructions: "first"},
		{Name: "two", Instructions: "second"},
	}}
	item := Item{ID: "wf", Workflow: "wf", Instructions: "brief", Dir: "./wf", Model: "org/m"}
	f := newHostedDispatcherFixture(t, item, workflows)
	state := hostedReplayState(f, workflows, "")
	completion := completeHostedReplayFixture(t, f, state)
	records := hostedAttemptRecords(t, f)
	var next AttemptRecord
	for _, record := range records {
		if record.AttemptID != f.attempt.AttemptID {
			next = record
		}
	}
	if next.AttemptID == "" || next.Dispatch.Launch == nil {
		t.Fatalf("next workflow attempt is missing: %+v", next)
	}
	// Keep the deterministic session but change the effective work. A session
	// key alone must not make this look like the original next admission.
	next.Dispatch.Launch.Instructions = "different work"
	attrs, err := attemptRecordRow(next)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.tbl.put(context.Background(), "ns", dynamoRowAttempt+next.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	if _, err := state.CompleteAttempt(context.Background(), f.attempt.AttemptID, f.attempt.Credential, completion); err == nil {
		t.Fatal("workflow replay acknowledged a different next admission")
	}
	if got := len(hostedAttemptRecords(t, f)); got != 2 {
		t.Fatalf("mismatched workflow replay changed attempt count to %d", got)
	}
}

type hostedReplayReadErrorTable struct {
	*hostedMemTable
	attemptID string
	err       error
}

func (t *hostedReplayReadErrorTable) get(ctx context.Context, ns, kind string) (map[string]types.AttributeValue, bool, error) {
	if kind == dynamoRowAttempt+t.attemptID {
		return nil, false, t.err
	}
	return t.hostedMemTable.get(ctx, ns, kind)
}

func TestHostedAgentcoreWorkflowReplayRejectsLaterChildRetry(t *testing.T) {
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Instructions: "first"},
		{Name: "two", Instructions: "second"},
	}}
	item := Item{ID: "wf", Workflow: "wf", Instructions: "brief", Dir: "./wf", Model: "org/m"}
	f := newHostedDispatcherFixture(t, item, workflows)
	state := hostedReplayState(f, workflows, "")
	completion := completeHostedReplayFixture(t, f, state)
	var child AttemptRecord
	for _, record := range hostedAttemptRecords(t, f) {
		if record.AttemptID != f.attempt.AttemptID {
			child = record
		}
	}
	if child.AttemptID == "" {
		t.Fatal("workflow child was not admitted")
	}
	credential, _, err := (hostedDispatcherCredentials{}).Credential(context.Background(), child.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CompleteAttempt(context.Background(), child.AttemptID, credential, AttemptCompletion{
		AttemptID: child.AttemptID, ClaimID: child.ClaimID, Status: AttemptStatusFailed, Error: "child failed",
	}); err != nil {
		t.Fatal(err)
	}
	if err := state.Retry(context.Background(), item.ID); err != nil {
		t.Fatalf("admitting child retry: %v", err)
	}
	retryActive := false
	for _, record := range hostedAttemptRecords(t, f) {
		if record.AttemptID != f.attempt.AttemptID && record.AttemptID != child.AttemptID && record.Status == AttemptStatusActive {
			retryActive = true
		}
	}
	if !retryActive {
		t.Fatal("child retry was not admitted as a later active attempt")
	}
	if _, err := state.CompleteAttempt(context.Background(), f.attempt.AttemptID, f.attempt.Credential, completion); err == nil {
		t.Fatal("parent replay acknowledged through a later child retry")
	}
}

func TestHostedAgentcoreWorkflowReplayRejectsPendingParentStop(t *testing.T) {
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Instructions: "first"},
		{Name: "two", Instructions: "second"},
	}}
	item := Item{ID: "wf", Workflow: "wf", Instructions: "brief", Dir: "./wf", Model: "org/m"}
	f := newHostedDispatcherFixture(t, item, workflows)
	state := hostedReplayState(f, workflows, "")
	completion := completeHostedReplayFixture(t, f, state)
	parent, err := f.store.GetAttempt(context.Background(), f.attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	parent.RemoteStopState = AttemptRemoteStopPending
	attrs, err := attemptRecordRow(parent)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.tbl.put(context.Background(), "ns", dynamoRowAttempt+parent.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	if _, err := state.CompleteAttempt(context.Background(), parent.AttemptID, f.attempt.Credential, completion); err == nil {
		t.Fatal("parent replay bypassed a pending remote stop")
	}
}

func TestHostedAgentcoreWorkflowReplayPropagatesReadErrors(t *testing.T) {
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Instructions: "first"},
		{Name: "two", Instructions: "second"},
	}}
	item := Item{ID: "wf", Workflow: "wf", Instructions: "brief", Dir: "./wf", Model: "org/m"}
	f := newHostedDispatcherFixture(t, item, workflows)
	state := hostedReplayState(f, workflows, "")
	completion := completeHostedReplayFixture(t, f, state)
	f.store.tbl = &hostedReplayReadErrorTable{hostedMemTable: f.tbl, attemptID: f.attempt.AttemptID, err: errors.New("injected attempt read failure")}
	state.tbl = f.store.tbl
	if _, _, err := state.replayHostedCompletion(context.Background(), f.attempt.AttemptID, f.attempt.Credential, completion, "", false); err == nil || !strings.Contains(err.Error(), "injected attempt read failure") {
		t.Fatalf("replay hid datastore error: %v", err)
	}
}

func TestHostedAgentcoreWorkflowReplayAfterNextStepCompletes(t *testing.T) {
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Instructions: "first"},
		{Name: "two", Instructions: "second"},
		{Name: "three", Instructions: "third"},
	}}
	item := Item{ID: "wf", Workflow: "wf", Instructions: "brief", Dir: "./wf", Model: "org/m"}
	f := newHostedDispatcherFixture(t, item, workflows)
	state := hostedReplayState(f, workflows, "")
	firstCompletion := completeHostedReplayFixture(t, f, state)

	records := hostedAttemptRecords(t, f)
	var second AttemptRecord
	for _, record := range records {
		if record.AttemptID != f.attempt.AttemptID {
			second = record
		}
	}
	if second.AttemptID == "" {
		t.Fatal("the second workflow attempt was not admitted")
	}
	credential, _, err := (hostedDispatcherCredentials{}).Credential(context.Background(), second.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	secondFixture := f
	secondFixture.attempt = Attempt{AttemptRecord: second, Credential: credential}
	completeHostedReplayFixture(t, secondFixture, state)

	// Step two is now terminal and step three may be active. Replaying step
	// one's original completion must still acknowledge the same durable chain.
	if _, err := state.CompleteAttempt(context.Background(), f.attempt.AttemptID, f.attempt.Credential, firstCompletion); err != nil {
		t.Fatalf("replay after the next step completed: %v", err)
	}
	if got := len(hostedAttemptRecords(t, f)); got != 3 {
		t.Fatalf("replay changed the workflow chain to %d attempts, want three", got)
	}
}
