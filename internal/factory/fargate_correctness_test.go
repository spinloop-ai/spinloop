package factory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/spinloop-ai/spinloop/internal/workspace"
)

type correctnessLogStore struct {
	mu       sync.Mutex
	bodies   []string
	err      error
	fetchErr error
}

func (s *correctnessLogStore) fetch(context.Context, string) (string, bool, error) {
	return "", false, s.fetchErr
}

func (s *correctnessLogStore) put(_ context.Context, _ string, body string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bodies = append(s.bodies, body)
	return s.err
}

func (s *correctnessLogStore) deletePrefix(context.Context, string) error { return nil }

func (s *correctnessLogStore) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.bodies...)
}

func TestFargateEnvironmentCannotSelectAnotherIntent(t *testing.T) {
	env := fargateEnvironment(fargateLaunchSpec{ItemID: "a", AttemptID: "att_a"}, []byte(`{}`), []string{
		FargateIntentEnvVar + `={"operation":"abort"}`, FargateAttemptEnvVar + "=att_other",
		FargateSupervisorEnvVar + "=0",
	})
	if env[FargateIntentEnvVar] != "" || env[FargateAttemptEnvVar] != "" {
		t.Fatalf("factory environment can select a hosted intent: %+v", env)
	}
	if env[FargateSupervisorEnvVar] != "1" {
		t.Fatalf("factory environment disabled the supervisor entrypoint: %+v", env)
	}
}

func TestFargateHarnessEnvironmentDropsSupervisorCredentials(t *testing.T) {
	env := fargateHarnessEnvironment([]string{
		"PATH=/usr/bin", "AWS_REGION=us-east-1", "AWS_ACCESS_KEY_ID=task-key",
		"AWS_SECRET_ACCESS_KEY=task-secret", "AWS_SESSION_TOKEN=task-token",
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI=/v2/credentials",
		"ECS_CONTAINER_METADATA_URI_V4=http://169.254.170.2/v4",
		"SPINLOOP_FACTORY_ENV_SECRET_ARN=arn:aws:secretsmanager:us-east-1:123456789012:secret:runtime",
		"SPINLOOP_FACTORY_GATEWAY_TOKEN=gateway-secret", "SPINLOOP_FARGATE_LAUNCH={}",
		fargateLaunchRefEnv + `={"bucket":"workspace-bucket"}`,
		FargateSupervisorEnvVar + "=1", "OPENAI_API_KEY=old-token",
	}, []string{"OPENAI_API_KEY=gateway-token"})
	values := map[string]string{}
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	for _, key := range []string{
		"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "ECS_CONTAINER_METADATA_URI_V4",
		"SPINLOOP_FACTORY_ENV_SECRET_ARN", "SPINLOOP_FACTORY_GATEWAY_TOKEN",
		"SPINLOOP_FARGATE_LAUNCH", fargateLaunchRefEnv, FargateSupervisorEnvVar,
	} {
		if _, present := values[key]; present {
			t.Errorf("harness inherited supervisor variable %s", key)
		}
	}
	if values["AWS_REGION"] != "us-east-1" || values["PATH"] != "/usr/bin" || values["OPENAI_API_KEY"] != "gateway-token" {
		t.Fatalf("safe harness environment was lost: %+v", values)
	}
	if values["AWS_EC2_METADATA_DISABLED"] != "true" {
		t.Fatalf("metadata credential fallback was not disabled: %+v", values)
	}
	if _, present := values["AWS_CONTAINER_CREDENTIALS_FULL_URI"]; present {
		t.Fatalf("harness received a credential endpoint: %+v", values)
	}
}

func TestFargateWorkspaceBracketLeavesTransfersToSupervisor(t *testing.T) {
	launcher, _, work := newFargateTestLauncher(t)
	store := &countingStore{Store: &workspace.LocalStore{}}
	wrapped := WithWorkspace(launcher, store, "", true)
	item := fargateTestItem(t, work, "a")
	child, _, err := wrapped.Launch(item, filepath.Join(work, "a.log"))
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	if store.mirrors != 0 || store.syncs != 0 || store.hasCalls != 0 {
		t.Fatalf("host repeated the supervisor's workspace transfers: snapshots=%d mirrors=%d syncs=%d", store.hasCalls, store.mirrors, store.syncs)
	}
}

func TestExecuteFargateSpecWritesAttemptAndLatestStepLogs(t *testing.T) {
	objects := newMemObjects()
	oldObjects := newLogObjects
	newLogObjects = func(context.Context, string, string) (logObjectStore, error) { return objects, nil }
	t.Cleanup(func() { newLogObjects = oldObjects })
	dir := t.TempDir()
	spec := fargateLaunchSpec{
		ItemID: "wf", AttemptID: "att_new", Kind: fargateLaunchKindShell, Harness: fargateLaunchKindShell,
		Run: "printf 'attempt output'", Command: []string{"/bin/sh", "-c", "printf 'attempt output'"},
		WorkspaceDir: filepath.Join(dir, "workspace"), LogPath: filepath.Join(dir, "step.log"),
		LogBucket: "logs", LogKey: hostedFargateStepLogKey("wf", "design", "att_new"), LatestLogKey: "wf/design.log",
	}
	if err := executeFargateSpec(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{spec.LogKey, spec.LatestLogKey} {
		if !strings.Contains(objects.objs[key], "attempt output") {
			t.Errorf("log object %q = %q", key, objects.objs[key])
		}
	}
}

func TestExecuteFargateSpecLogFailureAfterWorkspaceCommitDoesNotFailAttempt(t *testing.T) {
	dir := t.TempDir()
	fakeWorkspace := &fakeFargateWorkspace{has: true}
	logStore := &correctnessLogStore{err: errors.New("log put denied")}
	oldWorkspace, oldObjects, oldInterval := newFargateWorkspace, newLogObjects, fargateLogShipInterval
	newFargateWorkspace = func(fargateLaunchSpec) (workspace.Store, error) { return fakeWorkspace, nil }
	newLogObjects = func(context.Context, string, string) (logObjectStore, error) { return logStore, nil }
	fargateLogShipInterval = time.Hour
	t.Cleanup(func() {
		newFargateWorkspace, newLogObjects, fargateLogShipInterval = oldWorkspace, oldObjects, oldInterval
	})
	spec := fargateLaunchSpec{
		ItemID: "a", AttemptID: "att_commit", Kind: fargateLaunchKindShell, Harness: fargateLaunchKindShell,
		Run: "printf synced > result.txt", Command: []string{"/bin/sh", "-c", "printf synced > result.txt"},
		WorkspaceDir: filepath.Join(dir, "workspace"), ItemDir: dir, LogPath: filepath.Join(dir, "item.log"),
		WorkspaceStore: "s3", LogBucket: "logs", LogKey: "a.log",
	}
	if err := executeFargateSpec(context.Background(), spec); err != nil {
		t.Fatalf("a post-commit log error failed the attempt: %v", err)
	}
	if fakeWorkspace.syncCalls != 1 {
		t.Fatalf("workspace sync calls = %d, want one commit boundary", fakeWorkspace.syncCalls)
	}
	if len(logStore.snapshot()) == 0 {
		t.Fatal("the durable log shipping path was not exercised")
	}
}

func TestExecuteFargateSpecShipsFailureWhenWorkspaceStoreCannotOpen(t *testing.T) {
	dir := t.TempDir()
	logStore := &correctnessLogStore{}
	oldWorkspace, oldObjects, oldInterval := newFargateWorkspace, newLogObjects, fargateLogShipInterval
	newFargateWorkspace = func(fargateLaunchSpec) (workspace.Store, error) { return nil, errors.New("workspace denied") }
	newLogObjects = func(context.Context, string, string) (logObjectStore, error) { return logStore, nil }
	fargateLogShipInterval = time.Hour
	t.Cleanup(func() {
		newFargateWorkspace, newLogObjects, fargateLogShipInterval = oldWorkspace, oldObjects, oldInterval
	})
	spec := fargateLaunchSpec{
		ItemID: "a", AttemptID: "att_open_error", StartNote: "launch\n", Kind: fargateLaunchKindShell, Harness: fargateLaunchKindShell,
		Run: "exit 0", Command: []string{"/bin/sh", "-c", "exit 0"},
		WorkspaceDir: filepath.Join(dir, "workspace"), LogPath: filepath.Join(dir, "item.log"),
		WorkspaceStore: "s3", LogBucket: "logs", LogKey: "a.log",
	}
	if err := executeFargateSpec(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "workspace denied") {
		t.Fatalf("workspace open failure = %v", err)
	}
	bodies := logStore.snapshot()
	if len(bodies) < 2 || !strings.Contains(bodies[len(bodies)-1], "failed") || !strings.Contains(bodies[len(bodies)-1], "workspace denied") {
		t.Fatalf("workspace open failure was not shipped: %+v", bodies)
	}
}

func TestExecuteFargateSpecShipsInitialPeriodicAndFinalLogs(t *testing.T) {
	dir := t.TempDir()
	logStore := &correctnessLogStore{}
	workspaceDir := filepath.Join(dir, "workspace")
	release := filepath.Join(workspaceDir, "release")
	script := `printf first; while [ ! -f "$SPINLOOP_WORKSPACE/release" ]; do sleep 0.01; done; printf second`
	oldObjects, oldInterval := newLogObjects, fargateLogShipInterval
	newLogObjects = func(context.Context, string, string) (logObjectStore, error) { return logStore, nil }
	fargateLogShipInterval = 5 * time.Millisecond
	t.Cleanup(func() { newLogObjects, fargateLogShipInterval = oldObjects, oldInterval })
	spec := fargateLaunchSpec{
		ItemID: "a", AttemptID: "att_logs", StartNote: "launch note\n", Kind: fargateLaunchKindShell, Harness: fargateLaunchKindShell,
		Run: script, Command: []string{"/bin/sh", "-c", script},
		Environment:  []string{"SPINLOOP_WORKSPACE=" + workspaceDir},
		WorkspaceDir: workspaceDir, LogPath: filepath.Join(dir, "item.log"), LogBucket: "logs", LogKey: "a.log",
	}
	if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- executeFargateSpec(context.Background(), spec) }()
	deadline := time.Now().Add(3 * time.Second)
	for len(logStore.snapshot()) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(logStore.snapshot()) < 2 {
		_ = os.WriteFile(release, []byte("go"), 0o600)
		<-done
		t.Fatal("no periodic durable log ship was observed")
	}
	if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	bodies := logStore.snapshot()
	if len(bodies) < 3 {
		t.Fatalf("got %d log ships, want initial, periodic and final", len(bodies))
	}
	if !strings.Contains(bodies[0], "launch note") {
		t.Fatalf("initial ship did not contain the launch note: %q", bodies[0])
	}
	final := bodies[len(bodies)-1]
	if !strings.Contains(final, "first") || !strings.Contains(final, "second") || !strings.Contains(final, "done") {
		t.Fatalf("final ship is incomplete: %q", final)
	}
}

func TestExecuteFargateSpecCancellationStillShipsFinalLog(t *testing.T) {
	dir := t.TempDir()
	logStore := &correctnessLogStore{}
	oldObjects, oldInterval := newLogObjects, fargateLogShipInterval
	newLogObjects = func(context.Context, string, string) (logObjectStore, error) { return logStore, nil }
	fargateLogShipInterval = time.Hour
	t.Cleanup(func() { newLogObjects, fargateLogShipInterval = oldObjects, oldInterval })
	logPath := filepath.Join(dir, "item.log")
	spec := fargateLaunchSpec{
		ItemID: "a", AttemptID: "att_cancel", Kind: fargateLaunchKindShell, Harness: fargateLaunchKindShell,
		Run: "printf started; exec sleep 30", Command: []string{"/bin/sh", "-c", "printf started; exec sleep 30"},
		WorkspaceDir: filepath.Join(dir, "workspace"), LogPath: logPath, LogBucket: "logs", LogKey: "a.log",
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- executeFargateSpec(ctx, spec) }()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(logPath); err == nil && strings.Contains(string(data), "started") {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err == nil {
		t.Fatal("a cancelled harness was reported as clean")
	}
	bodies := logStore.snapshot()
	if len(bodies) == 0 || !strings.Contains(bodies[len(bodies)-1], "started") || !strings.Contains(bodies[len(bodies)-1], "failed") {
		t.Fatalf("cancellation did not produce a final durable log: %+v", bodies)
	}
}

func TestFargateChildMergesHostAndRemoteLogs(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "item.log")
	if err := os.WriteFile(logPath, []byte("host note\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	objects := newMemObjects()
	objects.objs["a.log"] = "remote output\n"
	child := newFargateChild(&fakeFargateECS{}, "cluster", fargateTestTaskARN, "a", "att_test", "", logPath, "supervisor", 0)
	child.logObjects, child.logKey, child.remoteLog = objects, "a.log", true
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	local, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"host note", "remote output", "ended"} {
		if !strings.Contains(string(local), want) {
			t.Errorf("merged host log lacks %q: %s", want, local)
		}
		if !strings.Contains(objects.objs["a.log"], want) {
			t.Errorf("uploaded log lacks %q: %s", want, objects.objs["a.log"])
		}
	}
	merged := mergeFargateLogContents("start\nhost\n", "start\nremote\n")
	if strings.Count(merged, "start\n") != 1 || !strings.Contains(merged, "host") || !strings.Contains(merged, "remote") {
		t.Fatalf("common launch prefix was duplicated or output lost: %q", merged)
	}
}

func TestFargateChildLogMergeErrorRespectsWorkspaceCommitBoundary(t *testing.T) {
	logStore := &correctnessLogStore{fetchErr: errors.New("log fetch denied")}
	newChild := func(sessionSynced bool) *fargateChild {
		child := newFargateChild(&fakeFargateECS{}, "cluster", fargateTestTaskARN, "a", "att_test", "", filepath.Join(t.TempDir(), "item.log"), "supervisor", 0)
		child.logObjects, child.logKey, child.remoteLog = logStore, "a.log", true
		child.workspaceSessionSynced = sessionSynced
		return child
	}
	if err := newChild(true).Wait(); err != nil {
		t.Fatalf("a host log error failed a committed remote workspace: %v", err)
	}
	if err := newChild(false).Wait(); err == nil || !strings.Contains(err.Error(), "log fetch denied") {
		t.Fatalf("a log error without a workspace commit was hidden: %v", err)
	}
}

func TestFargateChildRejectsUnknownStopCodeAndMismatchedTask(t *testing.T) {
	unknown := fargateTestDescribeOutput("STOPPED", aws.Int32(0))
	unknown.Tasks[0].StopCode = ecstypes.TaskStopCode("future-stop-code")
	child := newFargateChild(&fakeFargateECS{describeOutputs: []*ecs.DescribeTasksOutput{unknown}}, "cluster", fargateTestTaskARN, "a", "att_test", "", "", "supervisor", 0)
	if err := child.Wait(); err == nil || !strings.Contains(err.Error(), "unknown ECS stop code") {
		t.Fatalf("unknown stop code was accepted: %v", err)
	}

	other := fargateTestDescribeOutput("STOPPED", aws.Int32(0))
	other.Tasks[0].TaskArn = aws.String("arn:aws:ecs:us-east-1:123456789012:task/cluster/other")
	child = newFargateChild(&fakeFargateECS{describeOutputs: []*ecs.DescribeTasksOutput{other, other, other}}, "cluster", fargateTestTaskARN, "a", "att_test", "", "", "supervisor", 0)
	if err := child.Wait(); err == nil || !strings.Contains(err.Error(), "returned no task") {
		t.Fatalf("a different task was accepted as the watched task: %v", err)
	}
}

func TestFargateChildRetriesDescribeAndReturnsStopErrors(t *testing.T) {
	transient := errors.New("transient describe failure")
	fake := &fakeFargateECS{describeErrs: []error{transient, transient}}
	child := newFargateChild(fake, "cluster", fargateTestTaskARN, "a", "att_test", "", "", "supervisor", 0)
	if err := child.Wait(); err != nil {
		t.Fatalf("transient describe errors were not retried: %v", err)
	}

	persistent := &fakeFargateECS{describeErr: errors.New("describe unavailable")}
	logStore := &correctnessLogStore{}
	child = newFargateChild(persistent, "cluster", fargateTestTaskARN, "a", "att_test", "", filepath.Join(t.TempDir(), "item.log"), "supervisor", 0)
	child.logObjects, child.logKey, child.remoteLog = logStore, "a.log", true
	if err := child.Wait(); err == nil {
		t.Fatal("a persistent describe failure was reported as clean")
	}
	if len(logStore.snapshot()) != 0 {
		t.Fatal("a partial log was uploaded after the watch failed")
	}

	stopFailure := errors.New("stop denied")
	fake = &fakeFargateECS{stopErr: stopFailure}
	child = newFargateChild(fake, "cluster", fargateTestTaskARN, "a", "att_test", "", "", "supervisor", 0)
	child.Stop()
	if err := child.Wait(); !errors.Is(err, stopFailure) {
		t.Fatalf("StopTask failure was lost: %v", err)
	}
}

func TestCompleteHostedFargateAttemptJoinsExecutionAndCompletionErrors(t *testing.T) {
	tbl := newHostedMemTable()
	runErr := errors.New("harness failed")
	completionErr := errors.New("completion failed")
	tbl.transactErr = completionErr
	run := &hostedFargateRun{
		intent: DispatchIntent{Namespace: "ns", ItemID: "a", AttemptID: "att_a", Operation: OutboxOperationDispatch, Dispatch: true, Item: DispatchItem{ID: "a"}},
		state:  ItemState{State: StateRunning}, startedAt: "2026-01-01T00:00:00Z",
	}
	err := completeHostedFargateAttempt(context.Background(), tbl, run, runErr)
	if !errors.Is(err, runErr) || !errors.Is(err, completionErr) {
		t.Fatalf("completion error = %v, want both causes", err)
	}
}
