package factory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func TestDynamoDurableStateCommitRejectsOversizedTransaction(t *testing.T) {
	tbl := newHostedMemTable()
	state := NewDynamoDurableState(tbl, "ns", nil, DurableStateOptions{})
	writes := make([]durableWrite, maxDynamoTransactionWrites+1)
	if err := state.commit(context.Background(), writes); err == nil {
		t.Fatal("an oversized hosted transaction was accepted")
	}
	if len(tbl.transactions) != 0 {
		t.Fatalf("oversized hosted transaction reached the table: %+v", tbl.transactions)
	}
}

func TestOpenDurableStateReadOnlyDoesNotWrite(t *testing.T) {
	tbl := newHostedMemTable()
	oldTable := newDynamoTable
	newDynamoTable = func(context.Context, string) (dynamoTable, error) { return tbl, nil }
	t.Cleanup(func() { newDynamoTable = oldTable })
	_, err := openDurableStateReadOnly(context.Background(), &StateConfig{
		Store: StateDynamoDB, Table: "factory-state", Namespace: "ns",
	}, DurableStateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tbl.rows) != 0 {
		t.Fatalf("read-only attempt state wrote rows: %+v", tbl.rows)
	}
}

// hostedMemTable extends the existing shared-state fake with the transaction
// capability required by the hosted API. It applies a transaction only after
// the whole request succeeds, which also makes partial-write failures visible.
type hostedMemTable struct {
	*memTable
	leaseMu      sync.Mutex
	transactions [][]durableWrite
	transactErr  error
	leaseCalls   int
}

func newHostedMemTable() *hostedMemTable {
	return &hostedMemTable{memTable: newMemTable()}
}

func (t *hostedMemTable) transact(_ context.Context, ns string, writes []durableWrite) error {
	t.memTable.mu.Lock()
	defer t.memTable.mu.Unlock()
	if t.transactErr != nil {
		return t.transactErr
	}
	// Evaluate every condition before applying any write, just as a
	// DynamoDB transaction does. This makes partial-write and lost-claim
	// tests meaningful.
	for _, write := range writes {
		key := tkey(ns, write.kind)
		row, exists := t.rows[key]
		met, err := hostedConditionMet(row, exists, write.condition, write.names, write.values)
		if err != nil {
			return err
		}
		if !met {
			return &errConflict{msg: "the durable factory state changed while the request was being applied; retry the request"}
		}
	}
	for _, write := range writes {
		key := tkey(ns, write.kind)
		if write.check {
			continue
		}
		if write.delete {
			delete(t.rows, key)
			continue
		}
		attrs := make(map[string]types.AttributeValue, len(write.attrs)+2)
		for name, value := range write.attrs {
			attrs[name] = value
		}
		attrs["ns"] = sAttr(ns)
		attrs["k"] = sAttr(write.kind)
		t.rows[key] = attrs
	}
	t.transactions = append(t.transactions, writes)
	return nil
}

func hostedConditionMet(row map[string]types.AttributeValue, exists bool, condition string, names map[string]string, values map[string]types.AttributeValue) (bool, error) {
	if condition == "" {
		return true, nil
	}
	for _, raw := range strings.Split(condition, " AND ") {
		part := strings.TrimSpace(raw)
		if strings.HasPrefix(part, "attribute_not_exists(") && strings.HasSuffix(part, ")") {
			name := names[strings.TrimSuffix(strings.TrimPrefix(part, "attribute_not_exists("), ")")]
			if name == "k" {
				if exists {
					return false, nil
				}
				continue
			}
			if name != "" {
				if _, present := row[name]; present {
					return false, nil
				}
				continue
			}
		}
		if strings.HasPrefix(part, "attribute_exists(") && strings.HasSuffix(part, ")") {
			name := names[strings.TrimSuffix(strings.TrimPrefix(part, "attribute_exists("), ")")]
			if name == "k" {
				if !exists {
					return false, nil
				}
				continue
			}
			if name != "" {
				if _, present := row[name]; !present {
					return false, nil
				}
				continue
			}
		}
		if part == "attribute_not_exists(#attempt)" {
			if exists && attrStr(row, "attemptId") != "" {
				return false, nil
			}
			continue
		}
		if part == "attribute_exists(#attempt)" {
			if !exists || attrStr(row, "attemptId") == "" {
				return false, nil
			}
			continue
		}
		if part == "(attribute_not_exists(#k) OR #s = :pending)" {
			if exists && attrStr(row, "status") != attrStr(values, ":pending") {
				return false, nil
			}
			continue
		}
		if part == "(attribute_not_exists(#revision) OR #revision = :revision)" {
			if exists {
				if _, present := row["revision"]; present && attrNum(row, "revision") != attrNum(values, ":revision") {
					return false, nil
				}
			}
			continue
		}
		if part == "(attribute_not_exists(#expiry) OR #expiry = :expiry)" {
			if exists {
				if _, present := row["claimExpiresAt"]; present && attrStr(row, "claimExpiresAt") != attrStr(values, ":expiry") {
					return false, nil
				}
			}
			continue
		}
		if part == "(attribute_not_exists(#invocation) OR #invocation = :expectedInvocation)" {
			if exists {
				if _, present := row["invocationState"]; present && attrStr(row, "invocationState") != attrStr(values, ":expectedInvocation") {
					return false, nil
				}
			}
			continue
		}
		if part == "(attribute_not_exists(#remote) OR #remote = :pending)" {
			if exists {
				if _, present := row["remoteStopState"]; present && attrStr(row, "remoteStopState") != attrStr(values, ":pending") {
					return false, nil
				}
			}
			continue
		}
		if part == "(attribute_not_exists(#remote) OR #remote = :empty)" {
			if exists {
				if _, present := row["remoteStopState"]; present && attrStr(row, "remoteStopState") != attrStr(values, ":empty") {
					return false, nil
				}
			}
			continue
		}
		if part == "(attribute_not_exists(#updatedAt) OR #updatedAt = :updated)" {
			if exists {
				if _, present := row["updatedAt"]; present && attrStr(row, "updatedAt") != attrStr(values, ":updated") {
					return false, nil
				}
			}
			continue
		}
		if part == "(attribute_not_exists(#credentialVersion) OR #credentialVersion = :empty)" {
			if exists {
				if _, present := row["credentialVersion"]; present && attrStr(row, "credentialVersion") != attrStr(values, ":empty") {
					return false, nil
				}
			}
			continue
		}
		if part == "(attribute_not_exists(#attempt) OR #attempt = :attempt)" {
			if exists {
				if _, present := row["attemptId"]; present && attrStr(row, "attemptId") != attrStr(values, ":attempt") {
					return false, nil
				}
			}
			continue
		}
		switch part {
		case "attribute_not_exists(#k)":
			if exists {
				return false, nil
			}
			continue
		case "attribute_exists(#k)":
			if !exists {
				return false, nil
			}
			continue
		}
		if strings.Contains(part, " IN ") {
			lhs, rhs, ok := strings.Cut(part, " IN ")
			if !ok {
				return false, fmt.Errorf("bad test condition %q", part)
			}
			name := names[strings.TrimSpace(lhs)]
			rhs = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(rhs, "("), ")"))
			matched := false
			for _, valueName := range strings.Split(rhs, ",") {
				if attrStr(row, name) == attrStr(values, strings.TrimSpace(valueName)) {
					matched = true
				}
			}
			if !matched {
				return false, nil
			}
			continue
		}
		lhs, rhs, ok := strings.Cut(part, " = ")
		if !ok {
			return false, fmt.Errorf("unsupported test condition %q", part)
		}
		name := names[strings.TrimSpace(lhs)]
		if attrStr(row, name) != attrStr(values, strings.TrimSpace(rhs)) {
			return false, nil
		}
	}
	return true, nil
}

func (t *hostedMemTable) acquireLease(ctx context.Context, ns, holder string, expiresAt int64) (bool, string, error) {
	t.leaseMu.Lock()
	t.leaseCalls++
	t.leaseMu.Unlock()
	return t.memTable.acquireLease(ctx, ns, holder, expiresAt)
}

func hostedTestState(tbl *hostedMemTable, objects logObjectStore) *DynamoDurableState {
	state := NewDynamoDurableState(tbl, "ns", objects, DurableStateOptions{
		ModelRules: ModelRules{Default: "org/default"},
		Workflows: map[string][]WorkflowStep{
			"design-build": {
				{Name: "design", Prompt: "design it", Tags: []string{"team=design"}},
				{Name: "build", Prompt: "build it", Tags: []string{"team=build"}},
			},
		},
	})
	state.now = func() time.Time { return time.Date(2026, 12, 20, 1, 2, 3, 0, time.UTC) }
	state.attemptID = func() (string, error) { return "att_test", nil }
	return state
}

func seedHostedItem(tbl *hostedMemTable, item Item, pos int) {
	_ = tbl.put(context.Background(), "ns", dynamoRowItem+item.ID, durableItemAttrs(fileItemFromItem(item), pos, "2026-01-01T00:00:00Z"))
}

func seedHostedState(t *testing.T, tbl *hostedMemTable, id string, state ItemState) {
	t.Helper()
	attrs, err := durableStateAttrs(id, state, "2026-01-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowState+id, attrs); err != nil {
		t.Fatal(err)
	}
}

func TestDynamoDurableState_AddCommitsItemAndOutboxTogether(t *testing.T) {
	tbl := newHostedMemTable()
	objects := newMemObjects()
	state := hostedTestState(tbl, objects)
	if err := state.Add(context.Background(), Item{ID: "a", Prompt: "do a", Dir: "./a"}); err != nil {
		t.Fatal(err)
	}
	if len(tbl.transactions) != 1 || len(tbl.transactions[0]) != 3 {
		t.Fatalf("add did not make one item/outbox/fence-guard transaction: %+v", tbl.transactions)
	}
	if got := tbl.transactions[0][2].kind; got != dynamoRowRemoval+"a" || !tbl.transactions[0][2].delete {
		t.Fatalf("add did not guard the removal fence: %+v", tbl.transactions[0][2])
	}
	if _, ok := tbl.rows[tkey("ns", dynamoRowItem+"a")]; !ok {
		t.Fatal("the item row was not committed")
	}
	row, ok := tbl.rows[tkey("ns", dynamoRowOutbox+"att_test")]
	if !ok {
		t.Fatal("the outbox row was not committed with the item")
	}
	intent, err := durableIntentFromRow(row)
	if err != nil {
		t.Fatal(err)
	}
	if intent.Namespace != "ns" || intent.ItemID != "a" || intent.AttemptID != "att_test" || intent.Operation != OutboxOperationDispatch || !intent.Dispatch {
		t.Errorf("outbox identity or operation is wrong: %+v", intent)
	}
	if intent.Item.Model != "org/default" {
		t.Errorf("the intent did not carry the effective model: %+v", intent.Item)
	}
	if got := attrStr(tbl.rows[tkey("ns", dynamoRowItem+"a")], "model"); got != "" {
		t.Errorf("the authored item row unexpectedly contains a resolved model: %q", got)
	}

	views, err := state.List(context.Background())
	if err != nil || len(views) != 1 || views[0].State != StateBacklog {
		t.Fatalf("durable list did not read the committed row: %+v, %v", views, err)
	}
	// A second handler/state instance sees an external table change; there is
	// no WorkList-style cached view to hide it.
	if err := tbl.put(context.Background(), "ns", dynamoRowItem+"b", durableItemAttrs(fileItemFromItem(Item{ID: "b", Prompt: "do b", Dir: "./b", Model: "org/m"}), 1, "2026-01-02T00:00:00Z")); err != nil {
		t.Fatal(err)
	}
	views, err = state.List(context.Background())
	if err != nil || len(views) != 2 {
		t.Fatalf("a fresh durable read did not see the external row: %+v, %v", views, err)
	}

	objects.objs["a.log"] = "durable output"
	log, ok, err := state.Log(context.Background(), "a")
	if err != nil || !ok || log != "durable output" {
		t.Fatalf("durable S3 log read = %q, %v, %v", log, ok, err)
	}
}

func TestDynamoDurableStateWorkflowLogKeepsPendingAndAttemptHistory(t *testing.T) {
	tbl := newHostedMemTable()
	objects := newMemObjects()
	state := hostedTestState(tbl, objects)
	item := Item{ID: "wf", Workflow: "design-build", Prompt: "brief", Dir: "./wf", Model: "org/m"}
	seedHostedItem(tbl, item, 0)
	seedHostedState(t, tbl, "wf", ItemState{State: StateBacklog, Steps: []StepState{
		{Name: "design", State: StepPending}, {Name: "build", State: StepPending},
	}})
	index := 0
	for _, attempt := range []struct {
		id        string
		createdAt string
	}{
		{"att_old", "2026-01-01T00:00:00Z"},
		{"att_new", "2026-01-02T00:00:00Z"},
	} {
		intent := DispatchIntent{Namespace: "ns", ItemID: "wf", AttemptID: attempt.id, Operation: OutboxOperationDispatch, Dispatch: true,
			Item: dispatchItemFromItem(item), Step: "design", StepIndex: &index, CreatedAt: attempt.createdAt}
		row, err := durableIntentRow(intent, OutboxStatusAborted)
		if err != nil {
			t.Fatal(err)
		}
		if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+attempt.id, row); err != nil {
			t.Fatal(err)
		}
	}
	objects.objs["wf.log"] = "run notes\n"
	objects.objs["wf/design.log"] = "latest design view\n"
	objects.objs["wf/build.log"] = "legacy build\n"
	objects.objs[hostedFargateStepLogKey("wf", "design", "att_old")] = "old attempt\n"
	objects.objs[hostedFargateStepLogKey("wf", "design", "att_new")] = "new attempt\n"

	log, ok, err := state.Log(context.Background(), "wf")
	if err != nil || !ok {
		t.Fatalf("workflow log = %q, %v, %v", log, ok, err)
	}
	want := "run notes\nold attempt\nnew attempt\nlegacy build\n"
	if log != want {
		t.Fatalf("workflow log = %q, want %q", log, want)
	}

	// A canonical log produced by the foreground assembler already contains
	// the legacy step object; reading it again must not duplicate that output.
	objects.objs["wf.log"] = "run notes\nlegacy build\n"
	log, ok, err = state.Log(context.Background(), "wf")
	if err != nil || !ok {
		t.Fatalf("workflow log with canonical step output = %q, %v, %v", log, ok, err)
	}
	want = "run notes\nlegacy build\nold attempt\nnew attempt\n"
	if log != want {
		t.Fatalf("canonical step output was duplicated: %q, want %q", log, want)
	}
}

func TestDynamoDurableState_EnsureBacklogSeedsMissingRowsOnlyOnce(t *testing.T) {
	tbl := newHostedMemTable()
	state := hostedTestState(tbl, newMemObjects())
	attempts := []string{"att_1", "att_2"}
	nextAttempt := 0
	state.attemptID = func() (string, error) {
		id := attempts[nextAttempt]
		nextAttempt++
		return id, nil
	}
	items := []Item{
		{ID: "a", Prompt: "do a", Dir: "./a"},
		{ID: "wf", Workflow: "design-build", Prompt: "brief", Dir: "./wf"},
	}
	if err := state.EnsureBacklog(context.Background(), items); err != nil {
		t.Fatal(err)
	}
	if len(tbl.transactions) != 2 {
		t.Fatalf("seed made %d transactions, want one per missing item", len(tbl.transactions))
	}
	for _, id := range []string{"a", "wf"} {
		if _, ok := tbl.rows[tkey("ns", dynamoRowItem+id)]; !ok {
			t.Errorf("seed did not write item %s", id)
		}
	}
	workflowRow, ok := tbl.rows[tkey("ns", dynamoRowOutbox+"att_2")]
	if !ok {
		t.Fatal("workflow dispatch was not seeded")
	}
	workflowIntent, err := durableIntentFromRow(workflowRow)
	if err != nil {
		t.Fatal(err)
	}
	if workflowIntent.Launch == nil || workflowIntent.Step != "design" || workflowIntent.StepIndex == nil || *workflowIntent.StepIndex != 0 {
		t.Fatalf("workflow seed does not name its first step: %+v", workflowIntent)
	}

	before := len(tbl.transactions)
	if err := state.EnsureBacklog(context.Background(), items); err != nil {
		t.Fatal(err)
	}
	if len(tbl.transactions) != before {
		t.Fatal("a repeated cold start rewrote an existing backlog")
	}
}

func TestDynamoDurableState_EnsureBacklogDoesNotResurrectEndedItems(t *testing.T) {
	tbl := newHostedMemTable()
	state := hostedTestState(tbl, newMemObjects())
	item := Item{ID: "a", Prompt: "do", Dir: "./a", Model: "org/m"}
	seedHostedItem(tbl, item, 0)
	seedHostedState(t, tbl, "a", ItemState{State: StateDone})
	if err := state.EnsureBacklog(context.Background(), []Item{item}); err != nil {
		t.Fatal(err)
	}
	if len(tbl.transactions) != 0 {
		t.Fatal("an ended item was seeded again")
	}
}

func TestDynamoDurableState_AddFailureDoesNotLeavePartialRows(t *testing.T) {
	tbl := newHostedMemTable()
	tbl.transactErr = errors.New("transaction failed")
	state := hostedTestState(tbl, newMemObjects())
	if err := state.Add(context.Background(), Item{ID: "a", Prompt: "do", Dir: "./a"}); err == nil {
		t.Fatal("a failed transaction was reported as accepted")
	}
	if len(tbl.rows) != 0 {
		t.Fatalf("a failed transaction left rows behind: %+v", tbl.rows)
	}
}

func TestDynamoDurableState_RetryCarriesWorkflowLaunchAndStepIdentity(t *testing.T) {
	tbl := newHostedMemTable()
	state := hostedTestState(tbl, newMemObjects())
	item := Item{ID: "wf", Workflow: "design-build", Prompt: "item brief", Dir: "./wf", Model: "org/m"}
	seedWorkflowDefinitionSnapshot(t, tbl, "ns", item.ID, item.Workflow, state.workflows[item.Workflow])
	seedHostedItem(tbl, item, 0)
	seedHostedState(t, tbl, "wf", ItemState{
		State: StateFailed, Why: "build failed", Step: "build",
		Steps: []StepState{
			{Name: "design", State: StepDone},
			{Name: "build", State: StepFailed, Why: "build failed"},
		},
	})
	if err := state.Retry(context.Background(), "wf"); err != nil {
		t.Fatal(err)
	}
	if len(tbl.transactions) != 1 || len(tbl.transactions[0]) != 3 {
		t.Fatalf("retry did not commit state, outbox and removal guard together: %+v", tbl.transactions)
	}
	var outbox durableWrite
	for _, write := range tbl.transactions[0] {
		if write.kind == dynamoRowOutbox+"att_test" {
			outbox = write
		}
	}
	if outbox.kind == "" {
		t.Fatal("retry wrote no outbox row")
	}
	intent, err := durableIntentFromRow(outbox.attrs)
	if err != nil {
		t.Fatal(err)
	}
	if intent.Launch == nil || intent.Step != "build" || intent.StepIndex == nil || *intent.StepIndex != 1 {
		t.Fatalf("retry launch identity is incomplete: %+v", intent)
	}
	if intent.Launch.Prompt != "build it" || len(intent.Launch.Tags) != 1 || intent.Launch.Tags[0] != "team=build" {
		t.Errorf("retry launch does not carry the step's effective input: %+v", intent.Launch)
	}
	var next ItemState
	for _, write := range tbl.transactions[0] {
		if write.kind == dynamoRowState+"wf" {
			if err := json.Unmarshal([]byte(attrStr(write.attrs, "doc")), &next); err != nil {
				t.Fatal(err)
			}
		}
	}
	if next.State != StateBacklog || next.Steps[0].State != StepDone || next.Steps[1].State != StepPending {
		t.Errorf("retry did not preserve completed steps and requeue the failed step: %+v", next)
	}
}

func TestDynamoDurableState_AbortTargetsTheLatestAttempt(t *testing.T) {
	tbl := newHostedMemTable()
	state := hostedTestState(tbl, newMemObjects())
	seedHostedItem(tbl, Item{ID: "a", Prompt: "do", Dir: "./a", Model: "org/m"}, 0)
	seedHostedState(t, tbl, "a", ItemState{State: StateRunning, StartedAt: "2026-01-01T00:00:00Z"})
	old := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: "a", AttemptID: "att_old",
		Operation: OutboxOperationDispatch, Dispatch: true, TaskARN: "arn:aws:ecs:us-east-1:123456789012:task/cluster/old",
		Item: dispatchItemFromItem(Item{ID: "a"}), CreatedAt: "2026-01-01T00:00:00Z",
	}
	attrs, err := durableIntentRow(old, "running")
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+"att_old", attrs); err != nil {
		t.Fatal(err)
	}
	if err := state.Abort(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if len(tbl.transactions) != 1 || len(tbl.transactions[0]) != 4 {
		t.Fatalf("abort did not commit state, abort ask, outbox and removal guard together: %+v", tbl.transactions)
	}
	var abort durableWrite
	for _, write := range tbl.transactions[0] {
		if write.kind == dynamoRowOutbox+"att_test" {
			abort = write
		}
	}
	intent, err := durableIntentFromRow(abort.attrs)
	if err != nil {
		t.Fatal(err)
	}
	if intent.Operation != OutboxOperationAbort || intent.TargetAttemptID != "att_old" || intent.AttemptID != "att_test" || intent.TargetTaskARN != old.TaskARN {
		t.Errorf("abort intent does not name its target and new identity: %+v", intent)
	}
	if _, ok := tbl.rows[tkey("ns", dynamoRowAbort+"a")]; !ok {
		t.Fatal("abort ask was not committed")
	}
}

func TestDynamoDurableState_RemoveCommitsFenceAndDeletesDurableOutput(t *testing.T) {
	tbl := newHostedMemTable()
	objects := newMemObjects()
	state := hostedTestState(tbl, objects)
	item := Item{ID: "a", Prompt: "do", Dir: "./a", Model: "org/m"}
	seedHostedItem(tbl, item, 0)
	seedHostedState(t, tbl, "a", ItemState{State: StateDone})
	intent := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: "a", AttemptID: "att_old",
		Operation: OutboxOperationDispatch, Dispatch: true,
		Item: dispatchItemFromItem(item), CreatedAt: "2026-01-01T00:00:00Z",
	}
	attrs, err := durableIntentRow(intent, OutboxStatusPending)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+intent.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	objects.objs["a.log"] = "canonical"
	objects.objs["a/step.log"] = "step"
	objects.objs["other.log"] = "keep"

	if err := state.Remove(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if _, found := tbl.rows[tkey("ns", dynamoRowItem+"a")]; found {
		t.Fatal("the removed item row remains")
	}
	if _, found := tbl.rows[tkey("ns", dynamoRowState+"a")]; found {
		t.Fatal("the removed item record remains")
	}
	fence, found := tbl.rows[tkey("ns", dynamoRowRemoval+"a")]
	if !found || attrStr(fence, "id") != "a" || attrStr(fence, "removedAt") == "" {
		t.Fatalf("removal fence = %+v, found=%v", fence, found)
	}
	outbox, found := tbl.rows[tkey("ns", dynamoRowOutbox+"att_old")]
	if !found || attrStr(outbox, "status") != OutboxStatusRemoved {
		t.Fatalf("pending dispatch was not fenced: %+v", outbox)
	}
	if len(objects.objs) != 1 || objects.objs["other.log"] != "keep" {
		t.Fatalf("durable logs after removal = %+v", objects.objs)
	}
	views, err := state.List(context.Background())
	if err != nil || len(views) != 0 {
		t.Fatalf("removed item remains in the durable list: %+v, %v", views, err)
	}

	// An explicit add is a new item generation. It clears the fence in the
	// same transaction, while the old attempt stays removed.
	if err := state.Add(context.Background(), item); err != nil {
		t.Fatal(err)
	}
	if _, found := tbl.rows[tkey("ns", dynamoRowRemoval+"a")]; found {
		t.Fatal("an explicit re-add did not clear the old removal fence")
	}
	if _, found := tbl.rows[tkey("ns", dynamoRowItem+"a")]; !found {
		t.Fatal("the explicit re-add did not restore the item row")
	}
	if got := attrStr(tbl.rows[tkey("ns", dynamoRowOutbox+"att_old")], "status"); got != OutboxStatusRemoved {
		t.Fatalf("the old attempt became eligible again: %q", got)
	}
}

func TestDynamoDurableState_RemoveRefusesRunningAndMissingItemsWithoutWrites(t *testing.T) {
	tbl := newHostedMemTable()
	objects := newMemObjects()
	state := hostedTestState(tbl, objects)
	item := Item{ID: "busy", Prompt: "do", Dir: "./busy", Model: "org/m"}
	seedHostedItem(tbl, item, 0)
	seedHostedState(t, tbl, "busy", ItemState{State: StateRunning})
	intent := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: "busy", AttemptID: "att_running",
		Operation: OutboxOperationDispatch, Dispatch: true,
		Item: dispatchItemFromItem(item), CreatedAt: "2026-01-01T00:00:00Z",
	}
	attrs, err := durableIntentRow(intent, OutboxStatusRunning)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+intent.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	objects.objs["busy.log"] = "keep"
	if err := state.Remove(context.Background(), "busy"); err == nil || !strings.Contains(err.Error(), "abort it first") {
		t.Fatalf("running removal error = %v", err)
	} else if _, ok := err.(*errConflict); !ok {
		t.Fatalf("running removal error type = %T", err)
	}
	if len(tbl.transactions) != 0 {
		t.Fatal("a running removal wrote durable state")
	}
	if _, found := tbl.rows[tkey("ns", dynamoRowRemoval+"busy")]; found {
		t.Fatal("a running removal wrote a fence")
	}
	if objects.objs["busy.log"] != "keep" {
		t.Fatal("a running removal deleted kept output")
	}
	if err := state.Remove(context.Background(), "missing"); err == nil {
		t.Fatal("a missing removal was accepted")
	} else if _, ok := err.(*errMissing); !ok {
		t.Fatalf("missing removal error type = %T", err)
	}
	if len(tbl.transactions) != 0 {
		t.Fatal("a missing removal wrote durable state")
	}
}

func TestDynamoDurableState_EnsureBacklogDoesNotResurrectRemovedItems(t *testing.T) {
	tbl := newHostedMemTable()
	state := hostedTestState(tbl, newMemObjects())
	if err := tbl.put(context.Background(), "ns", dynamoRowRemoval+"a", map[string]types.AttributeValue{
		"id": sAttr("a"), "removedAt": sAttr("2026-01-01T00:00:00Z"),
	}); err != nil {
		t.Fatal(err)
	}
	item := Item{ID: "a", Prompt: "do", Dir: "./a", Model: "org/m"}
	if err := state.EnsureBacklog(context.Background(), []Item{item}); err != nil {
		t.Fatal(err)
	}
	if len(tbl.transactions) != 0 {
		t.Fatal("staged backlog seeding rewrote a removed item")
	}
	if _, found := tbl.rows[tkey("ns", dynamoRowItem+"a")]; found {
		t.Fatal("staged backlog seeding resurrected the item")
	}
}
