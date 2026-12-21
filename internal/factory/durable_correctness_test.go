package factory

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func TestBeginHostedFargateRunRejectsStaleWorkflowIntent(t *testing.T) {
	tbl := newHostedMemTable()
	workflows := map[string][]WorkflowStep{"design-build": {
		{Name: "design", Instructions: "design it"},
		{Name: "build", Instructions: "build it"},
	}}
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
		Item: DispatchItem{ID: "wf", Workflow: "design-build", Instructions: "brief", Dir: "./wf", Model: "org/m"},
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
	item := Item{ID: "a", Instructions: "old", Dir: "./a", Model: "org/m"}
	if err := tbl.put(context.Background(), "ns", dynamoRowItem+"a", durableItemAttrs(fileItemFromItem(item), 0, "2026-01-01T00:00:00Z")); err != nil {
		t.Fatal(err)
	}
	intent := DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: "att_stale", Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a", Instructions: "new", Dir: "./a", Model: "org/m"}}
	if _, err := beginHostedFargateRun(context.Background(), tbl, tbl, "ns", intent, fargateLaunchSpec{}, nil); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("changed authored item was accepted: %v", err)
	}
	if len(tbl.transactions) != 0 {
		t.Fatal("a stale authored item changed durable state")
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
	next, err := hostedNextDispatch("ns", Item{ID: "wf", Workflow: "design-build", Dir: "./wf", Model: "org/m"}, &state, map[string][]WorkflowStep{
		"design-build": {{Name: "design", Instructions: "design"}, {Name: "build", Instructions: "build"}},
	})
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
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	seedHostedItem(tbl, item, 0)
	current := "att_current"
	attrs, err := durableStateAttrsForAttempt("a", ItemState{State: StateRunning}, "2026-01-01T00:00:00Z", current)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowState+"a", attrs); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"att_old", current, "att_new"} {
		intent := DispatchIntent{
			Version: 1, Namespace: "ns", ItemID: "a", AttemptID: id,
			Operation: OutboxOperationDispatch, Dispatch: true, TaskARN: fargateTestTaskARN,
			Item: dispatchItemFromItem(item), CreatedAt: time.Date(2026, 1, 1, i, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
		}
		row, err := durableIntentRow(intent, OutboxStatusRunning)
		if err != nil {
			t.Fatal(err)
		}
		if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+id, row); err != nil {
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

func TestHostedFargateAbortDoesNotRequeueBehindStaleRunningRows(t *testing.T) {
	tbl := newHostedMemTable()
	stateAttrs, err := durableStateAttrsForAttempt("a", ItemState{State: StateBacklog}, "2026-01-01T00:00:00Z", "att_current")
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowState+"a", stateAttrs); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"att_current", "att_stale"} {
		taskARN := fargateTestTaskARN
		if id == "att_stale" {
			taskARN += "-stale"
		}
		intent := DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: id, TaskARN: taskARN, Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a", Instructions: "do", Dir: "./a"}}
		attrs, _ := durableIntentRow(intent, OutboxStatusRunning)
		if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+id, attrs); err != nil {
			t.Fatal(err)
		}
	}
	abort := DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: "att_abort", TargetAttemptID: "att_current", TargetTaskARN: fargateTestTaskARN, Operation: OutboxOperationAbort, Dispatch: true, Item: DispatchItem{ID: "a", Instructions: "do", Dir: "./a"}}
	abortAttrs, _ := durableIntentRow(abort, OutboxStatusPending)
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+abort.AttemptID, abortAttrs); err != nil {
		t.Fatal(err)
	}
	fake := &fakeFargateECS{}
	oldTable, oldClient := newDynamoTable, newSupervisorECSClient
	newDynamoTable = func(context.Context, string) (dynamoTable, error) { return tbl, nil }
	newSupervisorECSClient = func(context.Context, string) (FargateECSClient, error) { return fake, nil }
	t.Cleanup(func() { newDynamoTable, newSupervisorECSClient = oldTable, oldClient })
	t.Setenv("SPINLOOP_FACTORY_CLUSTER", "cluster")
	hc := FactoryConfig{State: &StateConfig{Store: StateDynamoDB, Table: "table", Namespace: "ns"}}
	if err := runHostedFargateAbort(context.Background(), hc, nil, abort); err != nil {
		t.Fatal(err)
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
	if len(fake.stopInputs) != 1 || aws.ToString(fake.stopInputs[0].Task) != fargateTestTaskARN {
		t.Fatalf("abort did not stop only the selected target: %+v", fake.stopInputs)
	}
}

func TestHostedFargateAbortValidatesTargetARNAndMarkerIdentity(t *testing.T) {
	newTable := func(t *testing.T, controlStatus string, marker map[string]types.AttributeValue) (*hostedMemTable, DispatchIntent, DispatchIntent, *fakeFargateECS) {
		t.Helper()
		tbl := newHostedMemTable()
		old := DispatchIntent{
			Version: 1, Namespace: "ns", ItemID: "a", AttemptID: "att_old", TaskARN: fargateTestTaskARN,
			Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a", Instructions: "do", Dir: "./a"},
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
	intent := DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: "att_a", Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}}
	hc := FactoryConfig{State: &StateConfig{Namespace: "ns"}, Env: map[string]string{"OPENAI_API_KEY": "collision"}}
	if _, err := fargateSpecForIntent(hc, nil, intent); err == nil || !strings.Contains(err.Error(), "OPENAI_API_KEY") {
		t.Fatalf("hosted fargate environment collision was accepted: %v", err)
	}
}

func TestEnsureBacklogValidatesStagedWorkflows(t *testing.T) {
	tbl := newHostedMemTable()
	state := hostedTestState(tbl, newMemObjects())
	state.workflows = map[string][]WorkflowStep{"broken": {{Name: "bad/name", Instructions: "do"}}}
	err := state.EnsureBacklog(context.Background(), []Item{{ID: "wf", Workflow: "broken", Dir: "./wf", Model: "org/m"}})
	if err == nil || !strings.Contains(err.Error(), "file name") {
		t.Fatalf("invalid staged workflow was accepted: %v", err)
	}
}

func TestAbortStopFailureCanBeRetriedWithoutDuplicateExecution(t *testing.T) {
	tbl := newHostedMemTable()
	old := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: "a", AttemptID: "att_old", TaskARN: fargateTestTaskARN,
		Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a", Instructions: "do", Dir: "./a"},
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
	oldTable, oldClient := newDynamoTable, newSupervisorECSClient
	newDynamoTable = func(context.Context, string) (dynamoTable, error) { return tbl, nil }
	newSupervisorECSClient = func(context.Context, string) (FargateECSClient, error) { return fake, nil }
	t.Cleanup(func() { newDynamoTable, newSupervisorECSClient = oldTable, oldClient })
	t.Setenv("SPINLOOP_FACTORY_CLUSTER", "cluster")
	hc := FactoryConfig{State: &StateConfig{Store: StateDynamoDB, Table: "table", Namespace: "ns"}}
	if err := runHostedFargateAbort(context.Background(), hc, nil, abort); err == nil {
		t.Fatal("the failed ECS stop was reported as successful")
	}
	control, _, _ := tbl.get(context.Background(), "ns", dynamoRowOutbox+abort.AttemptID)
	target, _, _ := tbl.get(context.Background(), "ns", dynamoRowOutbox+old.AttemptID)
	if attrStr(control, "status") != OutboxStatusPending || attrStr(target, "status") != OutboxStatusAborting {
		t.Fatalf("failed stop left control=%q target=%q", attrStr(control, "status"), attrStr(target, "status"))
	}
	fake.stopErr = nil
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
	intent := DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: "att_a", Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a", Instructions: "do", Dir: "./a"}}
	attrs, _ := durableIntentRow(intent, OutboxStatusPending)
	if err := base.put(context.Background(), "ns", dynamoRowOutbox+intent.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	run, err := beginHostedFargateRun(context.Background(), tbl, tbl, "ns", intent, fargateLaunchSpec{}, nil)
	if err != nil {
		t.Fatalf("lost claim response was not recognised: %v", err)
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
	old := DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: "att_old", TaskARN: fargateTestTaskARN, Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a", Instructions: "do", Dir: "./a"}}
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
	if err := runHostedFargateAbort(context.Background(), hc, nil, abort); err != nil {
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
