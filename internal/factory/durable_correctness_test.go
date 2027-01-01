package factory

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func TestBeginHostedFargateRunRejectsStaleWorkflowIntent(t *testing.T) {
	tbl := newHostedMemTable()
	workflows := map[string][]WorkflowStep{"design-build": {
		{Name: "design", Prompt: "design it"},
		{Name: "build", Prompt: "build it"},
	}}
	seedWorkflowDefinitionSnapshot(t, tbl, "ns", "wf", "design-build", workflows["design-build"])
	state := ItemState{State: StateBacklog, Steps: []StepState{
		{Name: "design", State: StepDone},
		{Name: "build", State: StepPending},
	}}
	attrs, err := durableStateAttrsForAttempt("wf", state, "2026-01-01T00:00:00Z", "att_old")
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowState+"wf", attrs); err != nil {
		t.Fatal(err)
	}
	index := 0
	intent := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: "wf", AttemptID: "att_stale",
		Operation: OutboxOperationDispatch, Dispatch: true,
		Item: DispatchItem{ID: "wf", Workflow: "design-build", Prompt: "brief", Dir: "./wf", Model: "org/m"},
		Step: "design", StepIndex: &index,
	}
	if _, err := beginHostedFargateRun(context.Background(), tbl, tbl, "ns", intent, fargateLaunchSpec{}, workflows); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("stale workflow intent was accepted: %v", err)
	}
	if len(tbl.transactions) != 0 {
		t.Fatal("a stale intent changed durable state")
	}
}

func TestBeginHostedFargateRunRejectsChangedAuthoredItem(t *testing.T) {
	tbl := newHostedMemTable()
	item := Item{ID: "a", Prompt: "old", Dir: "./a", Model: "org/m"}
	if err := tbl.put(context.Background(), "ns", dynamoRowItem+"a", durableItemAttrs(fileItemFromItem(item), 0, "2026-01-01T00:00:00Z")); err != nil {
		t.Fatal(err)
	}
	intent := DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: "att_stale", Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a", Prompt: "new", Dir: "./a", Model: "org/m"}}
	if _, err := beginHostedFargateRun(context.Background(), tbl, tbl, "ns", intent, fargateLaunchSpec{}, nil); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("changed authored item was accepted: %v", err)
	}
	if len(tbl.transactions) != 0 {
		t.Fatal("a stale authored item changed durable state")
	}
}

func TestValidateHostedItemIntentAcceptsReorderedTagSet(t *testing.T) {
	tbl := newHostedMemTable()
	item := Item{ID: "a", Prompt: "do", Dir: "./a", Tags: []string{"gpu=a100", "os=linux"}}
	if err := tbl.put(context.Background(), "ns", dynamoRowItem+"a", durableItemAttrs(fileItemFromItem(item), 0, "2026-01-01T00:00:00Z")); err != nil {
		t.Fatal(err)
	}
	intent := DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: "att_a", Operation: OutboxOperationDispatch, Dispatch: true,
		Item: DispatchItem{ID: "a", Prompt: "do", Dir: "./a", Tags: []string{"os=linux", "gpu=a100"}}}
	if err := validateHostedItemIntent(context.Background(), tbl, "ns", intent); err != nil {
		t.Fatalf("DynamoDB set order made an identical intent stale: %v", err)
	}
}

func TestHostedNextDispatchGetsFreshAttemptIdentity(t *testing.T) {
	oldAttempt := hostedFargateAttemptID
	hostedFargateAttemptID = func() (string, error) { return "att_next", nil }
	t.Cleanup(func() { hostedFargateAttemptID = oldAttempt })
	state := ItemState{State: StateRunning, Steps: []StepState{
		{Name: "design", State: StepDone},
		{Name: "build", State: StepPending},
	}}
	tbl := newHostedMemTable()
	workflows := map[string][]WorkflowStep{
		"design-build": {{Name: "design", Prompt: "design"}, {Name: "build", Prompt: "build"}},
	}
	seedWorkflowDefinitionSnapshot(t, tbl, "ns", "wf", "design-build", workflows["design-build"])
	next, err := hostedNextDispatch("ns", Item{ID: "wf", Workflow: "design-build", Dir: "./wf", Model: "org/m"}, &state, workflows, tbl)
	if err != nil {
		t.Fatal(err)
	}
	if next == nil || next.AttemptID != "att_next" || next.AttemptID == "att_current" || next.Step != "build" || next.StepIndex == nil || *next.StepIndex != 1 {
		t.Fatalf("next workflow identity = %+v", next)
	}
}

func TestDynamoDurableStateAbortUsesCurrentAttemptIdentity(t *testing.T) {
	tbl := newHostedMemTable()
	state := hostedTestState(tbl, newMemObjects())
	item := Item{ID: "a", Prompt: "do", Dir: "./a", Model: "org/m"}
	seedHostedItem(tbl, item, 0)
	current := "att_current"
	attrs, err := durableStateAttrsForAttempt("a", ItemState{State: StateRunning}, "2026-01-01T00:00:00Z", current)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowState+"a", attrs); err != nil {
		t.Fatal(err)
	}
	for i, attempt := range []struct {
		id     string
		status string
	}{{"att_old", OutboxStatusDone}, {current, OutboxStatusRunning}, {"att_new", OutboxStatusDone}} {
		intent := DispatchIntent{
			Version: 1, Namespace: "ns", ItemID: "a", AttemptID: attempt.id,
			Operation: OutboxOperationDispatch, Dispatch: true, TaskARN: fargateTestTaskARN,
			Item: dispatchItemFromItem(item), CreatedAt: time.Date(2026, 1, 1, i, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
		}
		row, err := durableIntentRow(intent, attempt.status)
		if err != nil {
			t.Fatal(err)
		}
		if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+attempt.id, row); err != nil {
			t.Fatal(err)
		}
	}
	state.attemptID = func() (string, error) { return "att_abort", nil }
	if err := state.Abort(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	row := tbl.transactions[0]
	var abort *durableWrite
	for i := range row {
		if row[i].kind == dynamoRowOutbox+"att_abort" {
			abort = &row[i]
		}
	}
	if abort == nil {
		t.Fatal("abort intent was not written")
	}
	intent, err := durableIntentFromRow(abort.attrs)
	if err != nil {
		t.Fatal(err)
	}
	if intent.TargetAttemptID != current {
		t.Fatalf("abort targeted %q, want current attempt %q", intent.TargetAttemptID, current)
	}
	marker := tbl.rows[tkey("ns", dynamoRowAbort+"a")]
	if attrStr(marker, "attemptId") != "att_abort" || attrStr(marker, "targetAttemptId") != current {
		t.Fatalf("abort marker lost its identity: %+v", marker)
	}
}

func TestDynamoDurableStateAbortPreservesIntentSnapshot(t *testing.T) {
	tbl := newHostedMemTable()
	state := hostedTestState(tbl, newMemObjects())
	item := Item{ID: "wf", Workflow: "design-build", Prompt: "brief", Dir: "./wf", Model: "org/m"}
	seedHostedItem(tbl, item, 0)
	running := ItemState{State: StateRunning, Session: "ses_wf", Steps: []StepState{
		{Name: "design", State: StepRunning}, {Name: "build", State: StepPending},
	}}
	attrs, err := durableStateAttrsForAttempt("wf", running, "2026-01-01T00:00:00Z", "att_current")
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowState+"wf", attrs); err != nil {
		t.Fatal(err)
	}
	current := DispatchIntent{Namespace: "ns", ItemID: "wf", AttemptID: "att_current", TaskARN: fargateTestTaskARN,
		Operation: OutboxOperationDispatch, Dispatch: true, Item: dispatchItemFromItem(item)}
	row, err := durableIntentRow(current, OutboxStatusRunning)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+current.AttemptID, row); err != nil {
		t.Fatal(err)
	}
	state.attemptID = func() (string, error) { return "att_abort", nil }
	if err := state.Abort(context.Background(), "wf"); err != nil {
		t.Fatal(err)
	}
	var abortWrite, stateWrite *durableWrite
	for i := range tbl.transactions[0] {
		write := &tbl.transactions[0][i]
		switch write.kind {
		case dynamoRowOutbox + "att_abort":
			abortWrite = write
		case dynamoRowState + "wf":
			stateWrite = write
		}
	}
	if abortWrite == nil || stateWrite == nil {
		t.Fatalf("abort transaction is incomplete: %+v", tbl.transactions[0])
	}
	abortIntent, err := durableIntentFromRow(abortWrite.attrs)
	if err != nil {
		t.Fatal(err)
	}
	if abortIntent.State == nil || len(abortIntent.State.Steps) != 2 || abortIntent.State.Steps[0].State != StepRunning {
		t.Fatalf("abort intent lost the pre-abort running snapshot: %+v", abortIntent.State)
	}
	var next ItemState
	if err := json.Unmarshal([]byte(attrStr(stateWrite.attrs, "doc")), &next); err != nil {
		t.Fatal(err)
	}
	if next.State != StateBacklog || next.Steps[0].State != StepPending {
		t.Fatalf("persisted abort state = %+v", next)
	}
}

func TestDynamoDurableStateAbortRefusesAmbiguousLiveRows(t *testing.T) {
	tbl := newHostedMemTable()
	state := hostedTestState(tbl, newMemObjects())
	item := Item{ID: "a", Prompt: "do", Dir: "./a", Model: "org/m"}
	seedHostedItem(tbl, item, 0)
	attrs, err := durableStateAttrsForAttempt("a", ItemState{State: StateRunning}, "2026-01-01T00:00:00Z", "att_current")
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowState+"a", attrs); err != nil {
		t.Fatal(err)
	}
	for _, attempt := range []struct {
		id     string
		status string
	}{{"att_current", OutboxStatusRunning}, {"att_stale", OutboxStatusRunning}, {"att_claiming", OutboxStatusClaiming}} {
		intent := DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: attempt.id, TaskARN: fargateTestTaskARN,
			Operation: OutboxOperationDispatch, Dispatch: true, Item: dispatchItemFromItem(item)}
		row, err := durableIntentRow(intent, attempt.status)
		if err != nil {
			t.Fatal(err)
		}
		if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+attempt.id, row); err != nil {
			t.Fatal(err)
		}
	}
	if err := state.Abort(context.Background(), "a"); err == nil || !strings.Contains(err.Error(), "active dispatch attempts") {
		t.Fatalf("ambiguous abort was accepted: %v", err)
	}
	if len(tbl.transactions) != 0 {
		t.Fatal("an ambiguous abort changed durable state")
	}
}

func TestHostedFargateAbortRefusesStaleRunningRowsBeforeStop(t *testing.T) {
	for _, tc := range []struct {
		name         string
		withStateRow bool
		workflow     bool
	}{
		{name: "plain item with state row", withStateRow: true},
		{name: "plain item without state row"},
		{name: "workflow item without state row", workflow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tbl := newHostedMemTable()
			item := DispatchItem{ID: "a", Prompt: "do", Dir: "./a"}
			if tc.workflow {
				item.Workflow = "design-build"
			}
			if tc.withStateRow {
				stateAttrs, err := durableStateAttrsForAttempt("a", ItemState{State: StateBacklog}, "2026-01-01T00:00:00Z", "att_current")
				if err != nil {
					t.Fatal(err)
				}
				if err := tbl.put(context.Background(), "ns", dynamoRowState+"a", stateAttrs); err != nil {
					t.Fatal(err)
				}
			}
			for _, id := range []string{"att_current", "att_stale"} {
				taskARN := fargateTestTaskARN
				if id == "att_stale" {
					taskARN += "-stale"
				}
				intent := DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: id, TaskARN: taskARN, Operation: OutboxOperationDispatch, Dispatch: true, Item: item}
				attrs, _ := durableIntentRow(intent, OutboxStatusRunning)
				if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+id, attrs); err != nil {
					t.Fatal(err)
				}
			}
			abort := DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: "att_abort", TargetAttemptID: "att_current", TargetTaskARN: fargateTestTaskARN, Operation: OutboxOperationAbort, Dispatch: true, Item: item}
			abortAttrs, _ := durableIntentRow(abort, OutboxStatusPending)
			if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+abort.AttemptID, abortAttrs); err != nil {
				t.Fatal(err)
			}
			if err := tbl.put(context.Background(), "ns", dynamoRowAbort+"a", map[string]types.AttributeValue{
				"id": sAttr("a"), "attemptId": sAttr(abort.AttemptID), "targetAttemptId": sAttr(abort.TargetAttemptID),
			}); err != nil {
				t.Fatal(err)
			}
			fake := &fakeFargateECS{}
			oldTable, oldClient := newDynamoTable, newSupervisorECSClient
			newDynamoTable = func(context.Context, string) (dynamoTable, error) { return tbl, nil }
			newSupervisorECSClient = func(context.Context, string) (FargateECSClient, error) { return fake, nil }
			t.Cleanup(func() { newDynamoTable, newSupervisorECSClient = oldTable, oldClient })
			t.Setenv("SPINLOOP_FACTORY_CLUSTER", "cluster")
			hc := FactoryConfig{State: &StateConfig{Store: StateDynamoDB, Table: "table", Namespace: "ns"}}
			if err := runHostedFargateAbort(context.Background(), hc, nil, abort); err == nil || !strings.Contains(err.Error(), "other active") {
				t.Fatalf("abort behind a stale running row was not refused: %v", err)
			}
			if len(fake.stopInputs) != 0 {
				t.Fatalf("a refused abort stopped a task: %+v", fake.stopInputs)
			}
			control, _, _ := tbl.get(context.Background(), "ns", dynamoRowOutbox+abort.AttemptID)
			target, _, _ := tbl.get(context.Background(), "ns", dynamoRowOutbox+"att_current")
			if attrStr(control, "status") != OutboxStatusPending || attrStr(target, "status") != OutboxStatusAborting {
				t.Fatalf("refusal did not leave a retryable control and fenced target: control=%q target=%q", attrStr(control, "status"), attrStr(target, "status"))
			}
			if _, found, _ := tbl.get(context.Background(), "ns", dynamoRowAbort+"a"); !found {
				t.Fatal("a refused abort consumed its marker")
			}
			rows, err := tbl.queryPrefix(context.Background(), "ns", dynamoRowOutbox)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				if attrStr(row, "status") == OutboxStatusPending && attrStr(row, "operation") == OutboxOperationDispatch {
					t.Fatalf("abort created a dispatch behind a stale running row: %+v", row)
				}
			}
			if tc.workflow {
				// Once the other attempt becomes terminal, a retry must not
				// consume the marker or invent a workflow replacement while the
				// backlog record is still missing.
				stale, _, _ := tbl.get(context.Background(), "ns", dynamoRowOutbox+"att_stale")
				stale["status"] = sAttr(OutboxStatusDone)
				if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+"att_stale", stale); err != nil {
					t.Fatal(err)
				}
				if err := runHostedFargateAbort(context.Background(), hc, nil, abort); err == nil || !strings.Contains(err.Error(), "backlog record") {
					t.Fatalf("workflow retry without its record was not kept retryable: %v", err)
				}
				control, _, _ = tbl.get(context.Background(), "ns", dynamoRowOutbox+abort.AttemptID)
				target, _, _ = tbl.get(context.Background(), "ns", dynamoRowOutbox+"att_current")
				if attrStr(control, "status") != OutboxStatusPending || attrStr(target, "status") != OutboxStatusAborting {
					t.Fatalf("workflow retry changed the fence: control=%q target=%q", attrStr(control, "status"), attrStr(target, "status"))
				}
				if _, found, _ := tbl.get(context.Background(), "ns", dynamoRowAbort+"a"); !found {
					t.Fatal("workflow retry consumed its marker")
				}
				if len(fake.stopInputs) != 0 {
					t.Fatalf("workflow retry stopped a task without a safe replacement: %+v", fake.stopInputs)
				}
			}
		})
	}
}

func TestHostedFargateAbortValidatesTargetARNAndMarkerIdentity(t *testing.T) {
	newTable := func(t *testing.T, controlStatus string, marker map[string]types.AttributeValue) (*hostedMemTable, DispatchIntent, DispatchIntent, *fakeFargateECS) {
		t.Helper()
		tbl := newHostedMemTable()
		old := DispatchIntent{
			Version: 1, Namespace: "ns", ItemID: "a", AttemptID: "att_old", TaskARN: fargateTestTaskARN,
			Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a", Prompt: "do", Dir: "./a"},
		}
		oldAttrs, _ := durableIntentRow(old, OutboxStatusRunning)
		if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+old.AttemptID, oldAttrs); err != nil {
			t.Fatal(err)
		}
		abort := DispatchIntent{
			Version: 1, Namespace: "ns", ItemID: "a", AttemptID: "att_abort", TargetAttemptID: old.AttemptID,
			TargetTaskARN: old.TaskARN, Operation: OutboxOperationAbort, Dispatch: true, Item: old.Item,
		}
		abortAttrs, _ := durableIntentRow(abort, controlStatus)
		if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+abort.AttemptID, abortAttrs); err != nil {
			t.Fatal(err)
		}
		if marker != nil {
			if err := tbl.put(context.Background(), "ns", dynamoRowAbort+"a", marker); err != nil {
				t.Fatal(err)
			}
		}
		fake := &fakeFargateECS{}
		oldTable, oldClient := newDynamoTable, newSupervisorECSClient
		newDynamoTable = func(context.Context, string) (dynamoTable, error) { return tbl, nil }
		newSupervisorECSClient = func(context.Context, string) (FargateECSClient, error) { return fake, nil }
		t.Cleanup(func() { newDynamoTable, newSupervisorECSClient = oldTable, oldClient })
		t.Setenv("SPINLOOP_FACTORY_CLUSTER", "cluster")
		return tbl, abort, old, fake
	}

	t.Run("ARN mismatch", func(t *testing.T) {
		tbl, abort, old, fake := newTable(t, OutboxStatusPending, nil)
		abort.TargetTaskARN = "arn:aws:ecs:us-east-1:123456789012:task/cluster/wrong"
		attrs, _ := durableIntentRow(abort, OutboxStatusPending)
		if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+abort.AttemptID, attrs); err != nil {
			t.Fatal(err)
		}
		hc := FactoryConfig{State: &StateConfig{Store: StateDynamoDB, Table: "table", Namespace: "ns"}}
		if err := runHostedFargateAbort(context.Background(), hc, nil, abort); err == nil || !strings.Contains(err.Error(), "ARN") {
			t.Fatalf("ARN mismatch was accepted: %v", err)
		}
		if len(fake.stopInputs) != 0 {
			t.Fatal("an invalid target was stopped")
		}
		_ = old
	})

	t.Run("newer marker", func(t *testing.T) {
		tbl, abort, _, fake := newTable(t, OutboxStatusPending, map[string]types.AttributeValue{
			"id": sAttr("a"), "attemptId": sAttr("att_newer"), "targetAttemptId": sAttr("att_newer"),
		})
		hc := FactoryConfig{State: &StateConfig{Store: StateDynamoDB, Table: "table", Namespace: "ns"}}
		if err := runHostedFargateAbort(context.Background(), hc, nil, abort); err == nil {
			t.Fatal("a stale abort consumed a newer marker")
		}
		if _, found, _ := tbl.get(context.Background(), "ns", dynamoRowAbort+"a"); !found {
			t.Fatal("the newer marker was deleted")
		}
		if len(fake.stopInputs) != 0 {
			t.Fatal("a stale abort stopped the task")
		}
	})

	t.Run("already claiming", func(t *testing.T) {
		_, abort, _, fake := newTable(t, OutboxStatusClaiming, nil)
		hc := FactoryConfig{State: &StateConfig{Store: StateDynamoDB, Table: "table", Namespace: "ns"}}
		if err := runHostedFargateAbort(context.Background(), hc, nil, abort); err != nil {
			t.Fatal(err)
		}
		if len(fake.stopInputs) != 0 {
			t.Fatal("a claiming abort was stopped a second time")
		}
	})
}

func TestDurableIntentRowRejectsIdentityMismatch(t *testing.T) {
	intent := DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: "att_a", Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a"}}
	row, err := durableIntentRow(intent, OutboxStatusPending)
	if err != nil {
		t.Fatal(err)
	}
	row["attemptId"] = sAttr("att_other")
	if _, err := durableIntentFromRow(row); err == nil || !strings.Contains(err.Error(), "identity") {
		t.Fatalf("row/document identity mismatch was accepted: %v", err)
	}
}

func TestFargateLaunchRejectsProviderEnvCollision(t *testing.T) {
	launcher, fake, work := newFargateTestLauncher(t)
	launcher.WithFactoryConfig(FactoryConfig{Env: map[string]string{"OPENAI_API_KEY": "collision"}})
	item := fargateTestItem(t, work, "a")
	_, _, err := launcher.Launch(item, work+"/a.log")
	if err == nil || !strings.Contains(err.Error(), "OPENAI_API_KEY") {
		t.Fatalf("provider environment collision was accepted: %v", err)
	}
	if len(fake.runInputs) != 0 {
		t.Fatal("an environment collision started an ECS task")
	}
}

func TestFargateSpecRejectsProviderEnvCollision(t *testing.T) {
	intent := DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: "att_a", Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a", Prompt: "do", Dir: "./a", Model: "org/m"}}
	hc := FactoryConfig{State: &StateConfig{Namespace: "ns"}, Env: map[string]string{"OPENAI_API_KEY": "collision"}}
	if _, err := fargateSpecForIntent(hc, nil, intent); err == nil || !strings.Contains(err.Error(), "OPENAI_API_KEY") {
		t.Fatalf("hosted fargate environment collision was accepted: %v", err)
	}
}

func TestEnsureBacklogValidatesStagedWorkflows(t *testing.T) {
	tbl := newHostedMemTable()
	state := hostedTestState(tbl, newMemObjects())
	state.workflows = map[string][]WorkflowStep{"broken": {{Name: "bad/name", Prompt: "do"}}}
	err := state.EnsureBacklog(context.Background(), []Item{{ID: "wf", Workflow: "broken", Dir: "./wf", Model: "org/m"}})
	if err == nil || !strings.Contains(err.Error(), "file name") {
		t.Fatalf("invalid staged workflow was accepted: %v", err)
	}
}

func TestAbortStopFailureCanBeRetriedWithoutDuplicateExecution(t *testing.T) {
	tbl := newHostedMemTable()
	old := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: "a", AttemptID: "att_old", TaskARN: fargateTestTaskARN,
		Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a", Prompt: "do", Dir: "./a"},
	}
	oldAttrs, _ := durableIntentRow(old, OutboxStatusRunning)
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+old.AttemptID, oldAttrs); err != nil {
		t.Fatal(err)
	}
	abort := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: "a", AttemptID: "att_abort", TargetAttemptID: old.AttemptID,
		TargetTaskARN: old.TaskARN, Operation: OutboxOperationAbort, Dispatch: true, Item: old.Item,
	}
	abortAttrs, _ := durableIntentRow(abort, OutboxStatusPending)
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+abort.AttemptID, abortAttrs); err != nil {
		t.Fatal(err)
	}
	fake := &fakeFargateECS{stopErr: errors.New("stop unavailable")}
	oldStopWait := fargateStopWaitTimeout
	fargateStopWaitTimeout = -time.Second
	t.Cleanup(func() { fargateStopWaitTimeout = oldStopWait })
	oldTable, oldClient := newDynamoTable, newSupervisorECSClient
	newDynamoTable = func(context.Context, string) (dynamoTable, error) { return tbl, nil }
	newSupervisorECSClient = func(context.Context, string) (FargateECSClient, error) { return fake, nil }
	t.Cleanup(func() { newDynamoTable, newSupervisorECSClient = oldTable, oldClient })
	t.Setenv("SPINLOOP_FACTORY_CLUSTER", "cluster")
	hc := FactoryConfig{State: &StateConfig{Store: StateDynamoDB, Table: "table", Namespace: "ns"}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := runHostedFargateAbort(ctx, hc, nil, abort); err == nil {
		t.Fatal("the failed ECS stop was reported as successful")
	}
	control, _, _ := tbl.get(context.Background(), "ns", dynamoRowOutbox+abort.AttemptID)
	target, _, _ := tbl.get(context.Background(), "ns", dynamoRowOutbox+old.AttemptID)
	if attrStr(control, "status") != OutboxStatusPending || attrStr(target, "status") != OutboxStatusAborting {
		t.Fatalf("failed stop left control=%q target=%q", attrStr(control, "status"), attrStr(target, "status"))
	}
	fake.stopErr = nil
	fargateStopWaitTimeout = oldStopWait
	if err := runHostedFargateAbort(context.Background(), hc, nil, abort); err != nil {
		t.Fatalf("retrying the same abort failed: %v", err)
	}
	control, _, _ = tbl.get(context.Background(), "ns", dynamoRowOutbox+abort.AttemptID)
	target, _, _ = tbl.get(context.Background(), "ns", dynamoRowOutbox+old.AttemptID)
	if attrStr(control, "status") != OutboxStatusDone || attrStr(target, "status") != OutboxStatusAborted {
		t.Fatalf("retry did not finish abort: control=%q target=%q", attrStr(control, "status"), attrStr(target, "status"))
	}
	if len(fake.stopInputs) != 2 {
		t.Fatalf("StopTask calls = %d, want one failed attempt and one retry", len(fake.stopInputs))
	}
}

type correctnessCommitErrorTable struct {
	*hostedMemTable
	err  error
	fail bool
}

func (t *correctnessCommitErrorTable) transact(ctx context.Context, ns string, writes []durableWrite) error {
	if err := t.hostedMemTable.transact(ctx, ns, writes); err != nil {
		return err
	}
	if t.fail {
		t.fail = false
		return t.err
	}
	return nil
}

func TestHostedFargateClaimSurvivesLostTransactionResponse(t *testing.T) {
	base := newHostedMemTable()
	tbl := &correctnessCommitErrorTable{hostedMemTable: base, err: errors.New("response lost"), fail: true}
	intent := DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: "att_a", Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a", Prompt: "do", Dir: "./a"}}
	attrs, _ := durableIntentRow(intent, OutboxStatusPending)
	if err := base.put(context.Background(), "ns", dynamoRowOutbox+intent.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	run, err := beginHostedFargateRun(ctx, tbl, tbl, "ns", intent, fargateLaunchSpec{}, nil)
	if err != nil {
		t.Fatalf("lost claim response was not recognised after cancellation: %v", err)
	}
	if run.claimID == "" {
		t.Fatal("the dispatch claim has no ownership token")
	}
	row, _, _ := base.get(context.Background(), "ns", dynamoRowOutbox+intent.AttemptID)
	if attrStr(row, "status") != OutboxStatusRunning || attrStr(row, "claimId") != run.claimID {
		t.Fatalf("claim row = status %q claim %q, want %q", attrStr(row, "status"), attrStr(row, "claimId"), run.claimID)
	}
	if _, err := beginHostedFargateRun(context.Background(), tbl, tbl, "ns", intent, fargateLaunchSpec{}, nil); !errors.Is(err, errHostedFargateSuperseded) {
		t.Fatalf("a second claim was not fenced: %v", err)
	}
}

func TestHostedFargateAbortClaimSurvivesLostTransactionResponse(t *testing.T) {
	base := newHostedMemTable()
	old := DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: "att_old", TaskARN: fargateTestTaskARN, Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a", Prompt: "do", Dir: "./a"}}
	oldAttrs, _ := durableIntentRow(old, OutboxStatusRunning)
	if err := base.put(context.Background(), "ns", dynamoRowOutbox+old.AttemptID, oldAttrs); err != nil {
		t.Fatal(err)
	}
	abort := DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: "att_abort", TargetAttemptID: old.AttemptID, TargetTaskARN: old.TaskARN, Operation: OutboxOperationAbort, Dispatch: true, Item: old.Item}
	abortAttrs, _ := durableIntentRow(abort, OutboxStatusPending)
	if err := base.put(context.Background(), "ns", dynamoRowOutbox+abort.AttemptID, abortAttrs); err != nil {
		t.Fatal(err)
	}
	tbl := &correctnessCommitErrorTable{hostedMemTable: base, err: errors.New("response lost"), fail: true}
	fake := &fakeFargateECS{}
	oldTable, oldClient := newDynamoTable, newSupervisorECSClient
	newDynamoTable = func(context.Context, string) (dynamoTable, error) { return tbl, nil }
	newSupervisorECSClient = func(context.Context, string) (FargateECSClient, error) { return fake, nil }
	t.Cleanup(func() { newDynamoTable, newSupervisorECSClient = oldTable, oldClient })
	t.Setenv("SPINLOOP_FACTORY_CLUSTER", "cluster")
	hc := FactoryConfig{State: &StateConfig{Store: StateDynamoDB, Table: "table", Namespace: "ns"}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := runHostedFargateAbort(ctx, hc, nil, abort); err != nil {
		t.Fatalf("lost abort claim response stopped progress: %v", err)
	}
	control, _, _ := base.get(context.Background(), "ns", dynamoRowOutbox+abort.AttemptID)
	if attrStr(control, "status") != OutboxStatusDone || len(fake.stopInputs) != 1 {
		t.Fatalf("abort did not finish exactly once: status=%q stops=%d", attrStr(control, "status"), len(fake.stopInputs))
	}
}

type correctnessContextTransactor struct{}

func (correctnessContextTransactor) transact(ctx context.Context, _ string, _ []durableWrite) error {
	return ctx.Err()
}

type correctnessCountingTransactor struct{ calls int }

func (t *correctnessCountingTransactor) transact(context.Context, string, []durableWrite) error {
	t.calls++
	return nil
}

func TestCompleteHostedFargateAttemptLeavesInterruptedRunForRecovery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tx := &correctnessCountingTransactor{}
	index := 0
	run := &hostedFargateRun{
		intent: DispatchIntent{Namespace: "ns", ItemID: "wf", AttemptID: "att_wf", Operation: OutboxOperationDispatch, Dispatch: true,
			Item: DispatchItem{ID: "wf", Workflow: "design-build"}, Step: "design", StepIndex: &index},
		state:     ItemState{State: StateRunning, Session: "ses_wf", Steps: []StepState{{Name: "design", State: StepRunning}}},
		stepIndex: 0,
	}
	err := completeHostedFargateAttempt(ctx, tx, run, context.Canceled)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("interruption error = %v", err)
	}
	if tx.calls != 0 {
		t.Fatalf("interrupted attempt was terminally completed: %d transactions", tx.calls)
	}
	if run.state.Session != "ses_wf" || run.state.Steps[0].State != StepRunning {
		t.Fatalf("interruption destroyed recovery state: %+v", run.state)
	}
}

func TestCompleteHostedFargateAttemptUsesFreshCompletionContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runErr := errors.New("harness failed")
	run := &hostedFargateRun{
		intent: DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: "att_a", Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a"}},
		state:  ItemState{State: StateRunning}, startedAt: "2026-01-01T00:00:00Z",
	}
	err := completeHostedFargateAttempt(ctx, correctnessContextTransactor{}, run, runErr)
	if !errors.Is(err, runErr) || errors.Is(err, context.Canceled) {
		t.Fatalf("completion inherited the cancelled harness context: %v", err)
	}
}

func TestValidateFargateIntentIdentityRejectsWrongNamespace(t *testing.T) {
	intent := DispatchIntent{Namespace: "other", ItemID: "a", AttemptID: "att_a", Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a"}}
	hc := FactoryConfig{State: &StateConfig{Namespace: "ns"}}
	if err := validateFargateIntentIdentity(hc, intent); err == nil || !strings.Contains(err.Error(), "namespace") {
		t.Fatalf("wrong namespace was accepted: %v", err)
	}
}

func TestConditionalClaimConflictIsNotSuperseded(t *testing.T) {
	tbl := newHostedMemTable()
	attrs, err := durableStateAttrsForAttempt("a", ItemState{State: StateRunning}, "2026-01-01T00:00:00Z", "att_old")
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowState+"a", attrs); err != nil {
		t.Fatal(err)
	}
	intent := DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: "att_new", Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a"}}
	_, err = beginHostedFargateRun(context.Background(), tbl, tbl, "ns", intent, fargateLaunchSpec{}, nil)
	if err == nil || errors.Is(err, errHostedFargateSuperseded) {
		t.Fatalf("a conflicting claim was hidden as a duplicate: %v", err)
	}
}

func TestAbortMarkerGuardUsesIdentity(t *testing.T) {
	row := map[string]types.AttributeValue{"id": sAttr("a"), "attemptId": sAttr("att_new"), "targetAttemptId": sAttr("att_target")}
	intent := DispatchIntent{AttemptID: "att_old", TargetAttemptID: "att_target"}
	if durableAbortMarkerMatches(row, intent) {
		t.Fatal("a marker for another control attempt matched")
	}
	guard := durableAbortMarkerGuard(dynamoRowAbort+"a", row, true, intent)
	if !strings.Contains(guard.condition, "#attempt") {
		t.Fatalf("marker delete is not identity-conditional: %+v", guard)
	}
}
