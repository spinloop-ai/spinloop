package factory

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/workspace"
)

func TestHostedFargateGatewayTokenUsesFallback(t *testing.T) {
	t.Setenv(fleet.GatewayTokenEnvVar, "")
	t.Setenv(fleet.DefaultGatewayTokenEnv, "fallback-token")
	token, err := hostedFargateGatewayToken()
	if err != nil || token != "fallback-token" {
		t.Fatalf("hostedFargateGatewayToken() = %q, %v; want fallback-token", token, err)
	}

	t.Setenv(fleet.GatewayTokenEnvVar, "gateway-token")
	token, err = hostedFargateGatewayToken()
	if err != nil || token != "gateway-token" {
		t.Fatalf("hostedFargateGatewayToken() = %q, %v; want gateway-token", token, err)
	}
}

func TestExecuteFargateSpec_RunsCommandAndKeepsLog(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "item.log")
	spec := fargateLaunchSpec{
		ItemID: "a", AttemptID: "att_test", Kind: fargateLaunchKindAgent, Harness: "test",
		Command:      []string{"/bin/echo", "hello from fargate"},
		WorkspaceDir: filepath.Join(dir, "workspace"), ConfigFile: filepath.Join(dir, "config", "opencode.json"),
		Config: `{"provider":"test"}`, LogPath: logPath, LogKey: "a.log",
	}
	if err := executeFargateSpec(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "hello from fargate") {
		t.Fatalf("log does not contain harness output: %q", data)
	}
	if _, err := os.Stat(spec.ConfigFile); err != nil {
		t.Fatalf("scoped config was not materialised: %v", err)
	}
}

func TestFargateTaskARNFromMetadata(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v4/test/task" {
			t.Errorf("metadata path = %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"TaskARN":"arn:aws:ecs:us-east-1:123456789012:task/cluster/abc"}`))
	}))
	defer server.Close()
	t.Setenv("ECS_CONTAINER_METADATA_URI_V4", server.URL+"/v4/test")
	arn, err := fargateTaskARNFromMetadata(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(arn, "/abc") {
		t.Fatalf("task ARN = %q", arn)
	}
}

func TestHostedFargateRun_ClaimsAndFinishesDurably(t *testing.T) {
	tbl := newHostedMemTable()
	intent := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: "a", AttemptID: "att_test",
		Operation: OutboxOperationDispatch, Dispatch: true,
		Item: DispatchItem{ID: "a", Prompt: "do", Dir: "./a", Model: "org/m"},
	}
	attrs, err := durableIntentRow(intent, OutboxStatusPending)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+intent.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	spec := fargateLaunchSpec{ItemID: "a", AttemptID: intent.AttemptID, SessionID: "ses_test"}
	run, err := beginHostedFargateRun(context.Background(), tbl, tbl, "ns", intent, spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	if run.state.State != StateRunning || run.state.Session != "ses_test" {
		t.Fatalf("begin state = %+v", run.state)
	}
	if err := finishHostedFargateRun(context.Background(), tbl, run, nil); err != nil {
		t.Fatal(err)
	}
	stateRow, ok, err := tbl.get(context.Background(), "ns", dynamoRowState+"a")
	if err != nil || !ok {
		t.Fatalf("state row missing: %v, %v", ok, err)
	}
	var st ItemState
	if err := json.Unmarshal([]byte(attrStr(stateRow, "doc")), &st); err != nil {
		t.Fatal(err)
	}
	if st.State != StateDone || st.Session != "" {
		t.Fatalf("finish state = %+v", st)
	}
	outbox, ok, err := tbl.get(context.Background(), "ns", dynamoRowOutbox+intent.AttemptID)
	if err != nil || !ok || attrStr(outbox, "status") != "done" {
		t.Fatalf("outbox status = %q, ok=%v, err=%v", attrStr(outbox, "status"), ok, err)
	}
}

func TestHostedFargateAbort_StopsTargetAndFencesOriginal(t *testing.T) {
	tbl := newHostedMemTable()
	old := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: "a", AttemptID: "att_old", TaskARN: fargateTestTaskARN,
		Operation: OutboxOperationDispatch, Dispatch: true,
		Item: DispatchItem{ID: "a", Prompt: "do", Dir: "./a", Model: "org/m"},
	}
	oldAttrs, _ := durableIntentRow(old, "running")
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+old.AttemptID, oldAttrs); err != nil {
		t.Fatal(err)
	}
	abort := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: "a", AttemptID: "att_abort", TargetAttemptID: old.AttemptID,
		TargetTaskARN: old.TaskARN, Operation: OutboxOperationAbort, Dispatch: true,
		Item: old.Item,
	}
	abortAttrs, _ := durableIntentRow(abort, OutboxStatusPending)
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+abort.AttemptID, abortAttrs); err != nil {
		t.Fatal(err)
	}
	oldTable, oldClient := newDynamoTable, newSupervisorECSClient
	fake := &fakeFargateECS{}
	newDynamoTable = func(context.Context, string) (dynamoTable, error) { return tbl, nil }
	newSupervisorECSClient = func(context.Context, string) (FargateECSClient, error) { return fake, nil }
	t.Cleanup(func() { newDynamoTable, newSupervisorECSClient = oldTable, oldClient })
	t.Setenv("SPINLOOP_FACTORY_CLUSTER", "cluster")
	t.Setenv("SPINLOOP_FACTORY_REGION", "us-east-1")
	hc := FactoryConfig{State: &StateConfig{Store: StateDynamoDB, Table: "table", Namespace: "ns"}}
	if err := runHostedFargateAbort(context.Background(), hc, nil, abort); err != nil {
		t.Fatal(err)
	}
	if len(fake.stopInputs) != 1 || aws.ToString(fake.stopInputs[0].Task) != old.TaskARN {
		t.Fatalf("StopTask inputs = %+v", fake.stopInputs)
	}
	target, _, _ := tbl.get(context.Background(), "ns", dynamoRowOutbox+old.AttemptID)
	if got := attrStr(target, "status"); got != "aborted" {
		t.Fatalf("original dispatch status = %q", got)
	}
	control, _, _ := tbl.get(context.Background(), "ns", dynamoRowOutbox+abort.AttemptID)
	if got := attrStr(control, "status"); got != "done" {
		t.Fatalf("abort status = %q", got)
	}
}

type fakeFargateWorkspace struct {
	has         bool
	mirrorErr   error
	syncErr     error
	mirrorCalls int
	syncCalls   int
	synced      string
	onSync      func()
}

func (f *fakeFargateWorkspace) HasSnapshot(context.Context, workspace.Scope) (bool, error) {
	return f.has, nil
}

func (f *fakeFargateWorkspace) MirrorIn(_ context.Context, _ workspace.Scope, scratch string) (int64, error) {
	f.mirrorCalls++
	if f.mirrorErr != nil {
		return 0, f.mirrorErr
	}
	if err := os.WriteFile(filepath.Join(scratch, "from-store.txt"), []byte("from store"), 0o600); err != nil {
		return 0, err
	}
	return 10, nil
}

func (f *fakeFargateWorkspace) SyncBack(_ context.Context, _ workspace.Scope, scratch string) (int64, error) {
	f.syncCalls++
	if f.syncErr != nil {
		return 0, f.syncErr
	}
	data, err := os.ReadFile(filepath.Join(scratch, "result.txt"))
	if err != nil {
		return 0, err
	}
	f.synced = string(data)
	if f.onSync != nil {
		f.onSync()
	}
	return int64(len(data)), nil
}

type preflightFargateWorkspace struct {
	*fakeFargateWorkspace
	verifyErr   error
	verifyCalls int
}

func (f *preflightFargateWorkspace) VerifyAccess(context.Context) error {
	f.verifyCalls++
	return f.verifyErr
}

func TestVerifyFargateSpecAccess(t *testing.T) {
	oldWorkspace, oldObjects := newFargateWorkspace, newLogObjects
	t.Cleanup(func() { newFargateWorkspace, newLogObjects = oldWorkspace, oldObjects })
	spec := fargateLaunchSpec{
		ItemID: "a", ItemDir: "item", WorkspaceStore: "s3", WorkspaceBucket: "workspaces",
		LogBucket: "logs", LogPrefix: "logs-prefix",
	}

	t.Run("checks workspace and log access", func(t *testing.T) {
		store := &preflightFargateWorkspace{fakeFargateWorkspace: &fakeFargateWorkspace{}}
		newFargateWorkspace = func(fargateLaunchSpec) (workspace.Store, error) { return store, nil }
		logCalls := 0
		newLogObjects = func(context.Context, string, string) (logObjectStore, error) {
			logCalls++
			return newMemObjects(), nil
		}
		if err := verifyFargateSpecAccess(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
		if store.verifyCalls != 1 || logCalls != 1 {
			t.Fatalf("access checks = workspace %d log %d, want one each", store.verifyCalls, logCalls)
		}
	})

	t.Run("workspace failure prevents the log probe", func(t *testing.T) {
		store := &preflightFargateWorkspace{fakeFargateWorkspace: &fakeFargateWorkspace{}, verifyErr: errors.New("workspace denied")}
		newFargateWorkspace = func(fargateLaunchSpec) (workspace.Store, error) { return store, nil }
		logCalls := 0
		newLogObjects = func(context.Context, string, string) (logObjectStore, error) {
			logCalls++
			return newMemObjects(), nil
		}
		if err := verifyFargateSpecAccess(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "workspace") {
			t.Fatalf("workspace preflight error = %v", err)
		}
		if logCalls != 0 {
			t.Fatal("log access was probed after the workspace refused access")
		}
	})

	t.Run("log failure is named", func(t *testing.T) {
		store := &preflightFargateWorkspace{fakeFargateWorkspace: &fakeFargateWorkspace{}}
		newFargateWorkspace = func(fargateLaunchSpec) (workspace.Store, error) { return store, nil }
		newLogObjects = func(context.Context, string, string) (logObjectStore, error) {
			return nil, errors.New("log denied")
		}
		if err := verifyFargateSpecAccess(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "log") {
			t.Fatalf("log preflight error = %v", err)
		}
	})
}

func TestExecuteFargateSpec_MirrorsAndSyncsRemoteWorkspace(t *testing.T) {
	dir := t.TempDir()
	fake := &fakeFargateWorkspace{has: true}
	oldWorkspace := newFargateWorkspace
	newFargateWorkspace = func(fargateLaunchSpec) (workspace.Store, error) { return fake, nil }
	t.Cleanup(func() { newFargateWorkspace = oldWorkspace })
	spec := fargateLaunchSpec{
		ItemID: "a", AttemptID: "att_workspace", Kind: fargateLaunchKindShell, Harness: fargateLaunchKindShell,
		Run: "cat from-store.txt; printf synced > result.txt", Command: []string{"/bin/sh", "-c", "cat from-store.txt; printf synced > result.txt"},
		WorkspaceDir: filepath.Join(dir, "workspace"), ItemDir: dir, LogPath: filepath.Join(dir, "item.log"),
		WorkspaceStore: "s3", WorkspaceBucket: "workspace-bucket",
	}
	if err := executeFargateSpec(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if fake.mirrorCalls != 1 || fake.syncCalls != 1 || fake.synced != "synced" {
		t.Fatalf("workspace calls = mirror %d sync %d, synced %q", fake.mirrorCalls, fake.syncCalls, fake.synced)
	}
	data, err := os.ReadFile(spec.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "done") || !strings.Contains(string(data), "workspace: synced") {
		t.Fatalf("supervisor log lacks lifecycle notes: %s", data)
	}
}

func TestExecuteFargateSpecCancellationAfterWorkspaceCommitIsReturned(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	fake := &fakeFargateWorkspace{has: true, onSync: cancel}
	oldWorkspace := newFargateWorkspace
	newFargateWorkspace = func(fargateLaunchSpec) (workspace.Store, error) { return fake, nil }
	t.Cleanup(func() { newFargateWorkspace = oldWorkspace })
	spec := fargateLaunchSpec{
		ItemID: "a", AttemptID: "att_cancel_commit", Kind: fargateLaunchKindShell, Harness: fargateLaunchKindShell,
		Run: "printf synced > result.txt", Command: []string{"/bin/sh", "-c", "printf synced > result.txt"},
		WorkspaceDir: filepath.Join(dir, "workspace"), ItemDir: dir, LogPath: filepath.Join(dir, "item.log"),
		WorkspaceStore: "s3", WorkspaceBucket: "workspace-bucket",
	}
	if err := executeFargateSpec(ctx, spec); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation after workspace commit was hidden: %v", err)
	}
	if fake.syncCalls != 1 {
		t.Fatalf("workspace sync calls = %d, want one", fake.syncCalls)
	}
}

func TestExecuteFargateSpec_FailedAttemptDoesNotSyncWorkspace(t *testing.T) {
	dir := t.TempDir()
	fake := &fakeFargateWorkspace{has: true}
	oldWorkspace := newFargateWorkspace
	newFargateWorkspace = func(fargateLaunchSpec) (workspace.Store, error) { return fake, nil }
	t.Cleanup(func() { newFargateWorkspace = oldWorkspace })
	spec := fargateLaunchSpec{
		ItemID: "a", AttemptID: "att_failed", Kind: fargateLaunchKindShell, Harness: fargateLaunchKindShell,
		Run: "exit 7", Command: []string{"/bin/sh", "-c", "exit 7"},
		WorkspaceDir: filepath.Join(dir, "workspace"), ItemDir: dir, LogPath: filepath.Join(dir, "item.log"),
		WorkspaceStore: "s3", WorkspaceBucket: "workspace-bucket",
	}
	if err := executeFargateSpec(context.Background(), spec); err == nil {
		t.Fatal("a failing harness was reported as clean")
	}
	if fake.syncCalls != 0 {
		t.Fatal("a failed attempt synced its wreck back to the store")
	}
}

func TestHostedFargateRun_RefusesAnotherAttemptAndLateCompletion(t *testing.T) {
	tbl := newHostedMemTable()
	stateAttrs, err := durableStateAttrsForAttempt("a", ItemState{State: StateRunning, Session: "ses_old"}, "2026-01-01T00:00:00Z", "att_old")
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowState+"a", stateAttrs); err != nil {
		t.Fatal(err)
	}
	intent := DispatchIntent{Version: 1, Namespace: "ns", ItemID: "a", AttemptID: "att_new", Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a"}}
	if _, err := beginHostedFargateRun(context.Background(), tbl, tbl, "ns", intent, fargateLaunchSpec{SessionID: "ses_new"}, nil); err == nil {
		t.Fatal("a second attempt claimed a running item")
	}

	// Once the old attempt has finished, a late completion cannot overwrite
	// the new attempt's record.
	oldRun := &hostedFargateRun{intent: DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: "att_old"}, state: ItemState{State: StateRunning}, startedAt: "2026-01-01T00:00:00Z"}
	newAttrs, err := durableStateAttrsForAttempt("a", ItemState{State: StateRunning, Session: "ses_new"}, "2026-01-02T00:00:00Z", "att_new")
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowState+"a", newAttrs); err != nil {
		t.Fatal(err)
	}
	if err := finishHostedFargateRun(context.Background(), tbl, oldRun, nil); err == nil {
		t.Fatal("a late completion overwrote a newer attempt")
	}
}

func TestHostedFargateRun_ChainsTheNextWorkflowStep(t *testing.T) {
	tbl := newHostedMemTable()
	oldAttempt, oldClock := hostedFargateAttemptID, hostedFargateClock
	hostedFargateAttemptID = func() (string, error) { return "att_next", nil }
	hostedFargateClock = func() time.Time { return time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { hostedFargateAttemptID, hostedFargateClock = oldAttempt, oldClock })
	index := 0
	intent := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: "wf", AttemptID: "att_first", Operation: OutboxOperationDispatch, Dispatch: true,
		Item: DispatchItem{ID: "wf", Workflow: "design-build", Prompt: "brief", Dir: "./wf", Model: "org/m"},
		Step: "design", StepIndex: &index,
	}
	attrs, err := durableIntentRow(intent, OutboxStatusPending)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+intent.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	workflows := map[string][]WorkflowStep{"design-build": {{Name: "design", Prompt: "design it"}, {Name: "build", Prompt: "build it"}}}
	seedWorkflowDefinitionSnapshot(t, tbl, "ns", "wf", "design-build", workflows["design-build"])
	run, err := beginHostedFargateRun(context.Background(), tbl, tbl, "ns", intent, fargateLaunchSpec{SessionID: "ses_first"}, workflows)
	if err != nil {
		t.Fatal(err)
	}
	if err := finishHostedFargateRun(context.Background(), tbl, run, nil); err != nil {
		t.Fatal(err)
	}
	nextRow, ok, err := tbl.get(context.Background(), "ns", dynamoRowOutbox+"att_next")
	if err != nil || !ok {
		t.Fatalf("next workflow dispatch missing: %v, %v", ok, err)
	}
	next, err := durableIntentFromRow(nextRow)
	if err != nil {
		t.Fatal(err)
	}
	if next.Step != "build" || next.Launch == nil || next.Launch.Prompt != "build it" || attrStr(nextRow, "status") != OutboxStatusPending {
		t.Fatalf("next workflow intent = %+v, status %q", next, attrStr(nextRow, "status"))
	}
	// The next one-shot supervisor must be able to claim the handoff, not just
	// find its outbox row. The previous attempt is done, so this is a clean
	// workflow transition rather than a competing running attempt.
	nextRun, err := beginHostedFargateRun(context.Background(), tbl, tbl, "ns", next, fargateLaunchSpec{ItemID: "wf", AttemptID: next.AttemptID, SessionID: "ses_next"}, workflows)
	if err != nil {
		t.Fatalf("the next workflow supervisor could not claim the handoff: %v", err)
	}
	if nextRun.state.State != StateRunning || nextRun.state.Step != "build" {
		t.Fatalf("next workflow state = %+v, want build running", nextRun.state)
	}
}

func TestHostedFargateInterruptionPreservesSessionForRecovery(t *testing.T) {
	tbl := newHostedMemTable()
	intent := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: "a", AttemptID: "att_interrupted", Operation: OutboxOperationDispatch, Dispatch: true,
		Item: DispatchItem{ID: "a", Prompt: "do", Dir: "./a", Model: "org/m"},
	}
	attrs, err := durableIntentRow(intent, OutboxStatusPending)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+intent.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	run, err := beginHostedFargateRun(context.Background(), tbl, tbl, "ns", intent, fargateLaunchSpec{SessionID: "ses_interrupted"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = run // interruption deliberately does not call finish
	row, ok, err := tbl.get(context.Background(), "ns", dynamoRowState+"a")
	if err != nil || !ok {
		t.Fatalf("interrupted state row missing: %v, %v", ok, err)
	}
	var st ItemState
	if err := json.Unmarshal([]byte(attrStr(row, "doc")), &st); err != nil {
		t.Fatal(err)
	}
	if st.Session != "ses_interrupted" || attrStr(row, "attemptId") != intent.AttemptID {
		t.Fatalf("interruption lost identity: state=%+v attempt=%q", st, attrStr(row, "attemptId"))
	}
	records := map[string]ItemState{"a": st}
	changed, recovered, _ := recoverRecords(records)
	if !changed || len(recovered) != 1 || !strings.Contains(records["a"].Why, "ses_interrupted") {
		t.Fatalf("plain recovery did not preserve the session: %+v", records["a"])
	}

	workflowTbl := newHostedMemTable()
	index := 0
	workflowIntent := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: "wf", AttemptID: "att_wf", Operation: OutboxOperationDispatch, Dispatch: true,
		Item: DispatchItem{ID: "wf", Workflow: "design-build", Dir: "./wf", Model: "org/m"}, Step: "design", StepIndex: &index,
	}
	workflowAttrs, _ := durableIntentRow(workflowIntent, OutboxStatusPending)
	if err := workflowTbl.put(context.Background(), "ns", dynamoRowOutbox+workflowIntent.AttemptID, workflowAttrs); err != nil {
		t.Fatal(err)
	}
	workflows := map[string][]WorkflowStep{"design-build": {{Name: "design", Prompt: "design"}, {Name: "build", Prompt: "build"}}}
	if _, err := beginHostedFargateRun(context.Background(), workflowTbl, workflowTbl, "ns", workflowIntent, fargateLaunchSpec{SessionID: "ses_wf"}, workflows); err != nil {
		t.Fatal(err)
	}
	workflowRow, _, _ := workflowTbl.get(context.Background(), "ns", dynamoRowState+"wf")
	var workflowState ItemState
	if err := json.Unmarshal([]byte(attrStr(workflowRow, "doc")), &workflowState); err != nil {
		t.Fatal(err)
	}
	workflowRecords := map[string]ItemState{"wf": workflowState}
	changed, _, resumed := recoverRecords(workflowRecords)
	if !changed || len(resumed) != 1 || workflowRecords["wf"].Steps[0].State != StepPending || workflowRecords["wf"].Session != "ses_wf" {
		t.Fatalf("workflow recovery did not preserve progress/session: %+v", workflowRecords["wf"])
	}
}

func TestHostedFargateAbort_RequeuesOnceAndConsumesMarker(t *testing.T) {
	tbl := newHostedMemTable()
	oldAttempt := hostedFargateAttemptID
	hostedFargateAttemptID = func() (string, error) { return "att_requeue", nil }
	t.Cleanup(func() { hostedFargateAttemptID = oldAttempt })
	old := DispatchIntent{Version: 1, Namespace: "ns", ItemID: "a", AttemptID: "att_old", TaskARN: fargateTestTaskARN, Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a", Prompt: "do", Dir: "./a", Model: "org/m"}}
	oldAttrs, _ := durableIntentRow(old, "running")
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+old.AttemptID, oldAttrs); err != nil {
		t.Fatal(err)
	}
	abort := DispatchIntent{Version: 1, Namespace: "ns", ItemID: "a", AttemptID: "att_abort", TargetAttemptID: old.AttemptID, TargetTaskARN: old.TaskARN, Operation: OutboxOperationAbort, Dispatch: true, Item: old.Item}
	abortAttrs, _ := durableIntentRow(abort, OutboxStatusPending)
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+abort.AttemptID, abortAttrs); err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowAbort+"a", map[string]types.AttributeValue{"id": sAttr("a"), "requestedAt": sAttr("now")}); err != nil {
		t.Fatal(err)
	}
	oldTable, oldClient := newDynamoTable, newSupervisorECSClient
	fake := &fakeFargateECS{}
	newDynamoTable = func(context.Context, string) (dynamoTable, error) { return tbl, nil }
	newSupervisorECSClient = func(context.Context, string) (FargateECSClient, error) { return fake, nil }
	t.Cleanup(func() { newDynamoTable, newSupervisorECSClient = oldTable, oldClient })
	t.Setenv("SPINLOOP_FACTORY_CLUSTER", "cluster")
	t.Setenv("SPINLOOP_FACTORY_REGION", "us-east-1")
	hc := FactoryConfig{State: &StateConfig{Store: StateDynamoDB, Table: "table", Namespace: "ns"}}
	if err := runHostedFargateAbort(context.Background(), hc, nil, abort); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := tbl.get(context.Background(), "ns", dynamoRowAbort+"a"); ok {
		t.Fatal("the abort marker was not consumed")
	}
	requeue, ok, err := tbl.get(context.Background(), "ns", dynamoRowOutbox+"att_requeue")
	if err != nil || !ok || attrStr(requeue, "status") != OutboxStatusPending {
		t.Fatalf("abort did not create one fresh dispatch: %v, %v", ok, err)
	}
	if err := runHostedFargateAbort(context.Background(), hc, nil, abort); err != nil {
		t.Fatal(err)
	}
	if len(fake.stopInputs) != 1 {
		t.Fatal("a duplicate abort delivery stopped the task twice")
	}
}
