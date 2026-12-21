package factory

import (
	"context"
	"encoding/json"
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
	"github.com/spinloop-ai/spinloop/internal/harness"
)

const fargateTestTaskARN = "arn:aws:ecs:us-east-1:123456789012:task/cluster/task-id"

// fakeFargateECS is the only AWS boundary the tests cross. It records every
// request and answers DescribeTasks from a configurable sequence, so no test
// needs credentials, a region, or a network connection.
type fakeFargateECS struct {
	mu sync.Mutex

	runInputs       []*ecs.RunTaskInput
	runOutput       *ecs.RunTaskOutput
	runErr          error
	describeInputs  []*ecs.DescribeTasksInput
	describeOutputs []*ecs.DescribeTasksOutput
	describeErr     error
	describeErrs    []error
	stopInputs      []*ecs.StopTaskInput
	stopErr         error
}

func (f *fakeFargateECS) RunTask(_ context.Context, in *ecs.RunTaskInput, _ ...func(*ecs.Options)) (*ecs.RunTaskOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runInputs = append(f.runInputs, in)
	if f.runErr != nil {
		return nil, f.runErr
	}
	if f.runOutput != nil {
		return f.runOutput, nil
	}
	return &ecs.RunTaskOutput{Tasks: []ecstypes.Task{{TaskArn: aws.String(fargateTestTaskARN)}}}, nil
}

func (f *fakeFargateECS) DescribeTasks(_ context.Context, in *ecs.DescribeTasksInput, _ ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.describeInputs = append(f.describeInputs, in)
	if f.describeErr != nil {
		return nil, f.describeErr
	}
	if len(f.describeErrs) > 0 {
		err := f.describeErrs[0]
		f.describeErrs = f.describeErrs[1:]
		return nil, err
	}
	if len(f.describeOutputs) > 0 {
		out := f.describeOutputs[0]
		f.describeOutputs = f.describeOutputs[1:]
		return out, nil
	}
	return fargateTestDescribeOutput("STOPPED", aws.Int32(0)), nil
}

func (f *fakeFargateECS) StopTask(_ context.Context, in *ecs.StopTaskInput, _ ...func(*ecs.Options)) (*ecs.StopTaskOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopInputs = append(f.stopInputs, in)
	if f.stopErr != nil {
		return nil, f.stopErr
	}
	return &ecs.StopTaskOutput{}, nil
}

func fargateTestDescribeOutput(status string, exitCode *int32) *ecs.DescribeTasksOutput {
	container := ecstypes.Container{Name: aws.String("supervisor"), ExitCode: exitCode}
	return &ecs.DescribeTasksOutput{Tasks: []ecstypes.Task{{
		TaskArn:    aws.String(fargateTestTaskARN),
		LastStatus: aws.String(status),
		Containers: []ecstypes.Container{container},
	}}}
}

func newFargateTestLauncher(t *testing.T) (*fargateLauncher, *fakeFargateECS, string) {
	t.Helper()
	oldLogObjects := newFargateLogObjects
	newFargateLogObjects = func(context.Context, string, string) (logObjectStore, error) {
		return newMemObjects(), nil
	}
	t.Cleanup(func() { newFargateLogObjects = oldLogObjects })
	h, ok := harness.Lookup("opencode")
	if !ok {
		t.Fatal("opencode should be registered")
	}
	fake := &fakeFargateECS{}
	l := NewFargateLauncher(h, "http://gateway:4000", "gw", "the-token", FargateConfig{
		Cluster:         "cluster",
		TaskDefinition:  "spinloop-supervisor:1",
		ContainerName:   "supervisor",
		Region:          "us-east-1",
		Subnets:         []string{"subnet-a", "subnet-b"},
		SecurityGroups:  []string{"sg-a"},
		PlatformVersion: "1.4.0",
		LogGroup:        "log-group",
	}, false).WithECSClient(fake)
	return l, fake, t.TempDir()
}

func fargateTestItem(t *testing.T, work, id string) Item {
	t.Helper()
	dir := filepath.Join(work, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return Item{ID: id, Instructions: "fix it", Dir: dir, Model: "org/model"}
}

func fargateTestEnvironment(t *testing.T, in *ecs.RunTaskInput) map[string]string {
	t.Helper()
	if in == nil || in.Overrides == nil || len(in.Overrides.ContainerOverrides) != 1 {
		t.Fatalf("RunTask input has no single container override: %+v", in)
	}
	env := map[string]string{}
	for _, pair := range in.Overrides.ContainerOverrides[0].Environment {
		env[aws.ToString(pair.Name)] = aws.ToString(pair.Value)
	}
	return env
}

func fargateTestSpec(t *testing.T, env map[string]string) fargateLaunchSpec {
	t.Helper()
	var spec fargateLaunchSpec
	if err := json.Unmarshal([]byte(env[fargateLaunchEnv]), &spec); err != nil {
		t.Fatalf("decoding %s: %v", fargateLaunchEnv, err)
	}
	return spec
}

func TestFargateLaunch_BuildsTheECSRunTaskAndCarriesTheContainerContract(t *testing.T) {
	l, fake, work := newFargateTestLauncher(t)
	l.config.SupervisorCommand = []string{"/supervisor", "--once"}
	l.WithFactoryConfig(FactoryConfig{
		Env: map[string]string{"FOO": "bar"},
		Workspace: &WorkspaceConfig{
			Store: "s3", Bucket: "workspace-bucket", Prefix: "workspace-prefix",
			Excludes: []string{"node_modules"},
		},
		State: &StateConfig{
			Store: StateDynamoDB, Table: "factory-table", Namespace: "factory-ns",
			LogsBucket: "logs-bucket", LogsPrefix: "logs-prefix",
		},
	})
	item := fargateTestItem(t, work, "a")
	logPath := filepath.Join(work, "a.log")

	child, sessionID, err := l.Launch(item, logPath)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if !strings.HasPrefix(sessionID, "ses_") {
		t.Fatalf("session ID = %q, want the harness session", sessionID)
	}
	if len(fake.runInputs) != 1 {
		t.Fatalf("RunTask calls = %d, want 1", len(fake.runInputs))
	}
	in := fake.runInputs[0]
	if got := aws.ToString(in.Cluster); got != "cluster" {
		t.Errorf("cluster = %q", got)
	}
	if got := aws.ToString(in.TaskDefinition); got != "spinloop-supervisor:1" {
		t.Errorf("task definition = %q", got)
	}
	if in.LaunchType != ecstypes.LaunchTypeFargate || aws.ToInt32(in.Count) != 1 {
		t.Errorf("launch type/count = %s/%d, want FARGATE/1", in.LaunchType, aws.ToInt32(in.Count))
	}
	if in.NetworkConfiguration == nil || in.NetworkConfiguration.AwsvpcConfiguration == nil {
		t.Fatal("Fargate launch has no awsvpc network configuration")
	}
	network := in.NetworkConfiguration.AwsvpcConfiguration
	if len(network.Subnets) != 2 || network.Subnets[0] != "subnet-a" || len(network.SecurityGroups) != 1 || network.SecurityGroups[0] != "sg-a" {
		t.Errorf("network = %+v, want configured subnets and security group", network)
	}
	if network.AssignPublicIp != ecstypes.AssignPublicIpDisabled {
		t.Errorf("AssignPublicIp = %q, want DISABLED", network.AssignPublicIp)
	}
	if aws.ToString(in.PlatformVersion) != "1.4.0" {
		t.Errorf("platform version = %q", aws.ToString(in.PlatformVersion))
	}
	if len(in.Overrides.ContainerOverrides) != 1 {
		t.Fatalf("container overrides = %d", len(in.Overrides.ContainerOverrides))
	}
	override := in.Overrides.ContainerOverrides[0]
	if got := aws.ToString(override.Name); got != "supervisor" {
		t.Errorf("container name = %q", got)
	}
	if got := strings.Join(override.Command, " "); got != "/supervisor --once" {
		t.Errorf("supervisor command = %q", got)
	}

	env := fargateTestEnvironment(t, in)
	spec := fargateTestSpec(t, env)
	if spec.ItemID != "a" || spec.AttemptID == "" || spec.SessionID != sessionID {
		t.Errorf("item/attempt/session = %q/%q/%q, want a/<fresh>/returned session", spec.ItemID, spec.AttemptID, spec.SessionID)
	}
	if spec.WorkspaceDir != dockerWorkspaceRoot || spec.ConfigFile != dockerConfigRoot+"/opencode/opencode.json" {
		t.Errorf("workspace/config = %q/%q", spec.WorkspaceDir, spec.ConfigFile)
	}
	if spec.LogPath != logPath || spec.LogKey != "a.log" || spec.LogBucket != "logs-bucket" || spec.LogPrefix != "logs-prefix" || spec.LogGroup != "log-group" {
		t.Errorf("log configuration = %+v", spec)
	}
	if spec.WorkspaceStore != "s3" || spec.WorkspaceBucket != "workspace-bucket" || spec.WorkspacePrefix != "workspace-prefix" {
		t.Errorf("workspace store configuration = %+v", spec)
	}
	if spec.StateStore != StateDynamoDB || spec.StateTable != "factory-table" || spec.StateNamespace != "factory-ns" {
		t.Errorf("state configuration = %+v", spec)
	}
	if !strings.Contains(strings.Join(spec.Command, " "), "opencode run") || !strings.Contains(strings.Join(spec.Command, " "), sessionID) {
		t.Errorf("harness command does not carry the one-shot form and session: %v", spec.Command)
	}
	if !strings.Contains(spec.Config, "gateway-gw") || strings.Contains(env[fargateLaunchEnv], "the-token") {
		t.Errorf("launch document should carry the scoped gateway config but no token: %s", env[fargateLaunchEnv])
	}
	if env["OPENAI_API_KEY"] != "the-token" || env["FOO"] != "bar" || env["SPINLOOP_ATTEMPT_ID"] != spec.AttemptID {
		t.Errorf("container environment is missing provider/factory/metadata values: %+v", env)
	}
	if env["XDG_CONFIG_HOME"] != dockerConfigRoot || spec.ContainerLogPath == "" || spec.ContainerLogPath == spec.LogPath {
		t.Errorf("config redirect or container-local log path is missing: env=%+v spec=%+v", env, spec)
	}
	if aws.ToString(in.ClientToken) != spec.AttemptID || aws.ToString(in.StartedBy) != spec.AttemptID {
		t.Errorf("ECS idempotency identity = %q/%q, want attempt %q", aws.ToString(in.ClientToken), aws.ToString(in.StartedBy), spec.AttemptID)
	}
	if _, err := os.Stat(filepath.Join(ItemConfigDir(item.Dir), "opencode.json")); err != nil {
		t.Errorf("the same scoped config file should be kept beside the item: %v", err)
	}

	// A clean ECS exit is a clean Child result, and the existing log-copy
	// wrapper keeps the launch and recovery metadata in the item's own log.
	if err := child.Wait(); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	kept, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{fargateTestTaskARN, spec.AttemptID, sessionID} {
		if !strings.Contains(string(kept), want) {
			t.Errorf("kept log does not contain %q:\n%s", want, kept)
		}
	}
	copied, err := os.ReadFile(ItemLogFile(item.Dir))
	if err != nil || string(copied) != string(kept) {
		t.Errorf("item log copy = %q, %v; canonical log = %q", copied, err, kept)
	}
}

func TestFargateLaunch_LoopbackGatewayIsRefusedBeforeRunTask(t *testing.T) {
	l, fake, work := newFargateTestLauncher(t)
	l.gateway = "http://127.0.0.1:4000"
	item := fargateTestItem(t, work, "a")
	_, _, err := l.Launch(item, filepath.Join(work, "a.log"))
	if err == nil || !strings.Contains(err.Error(), "loopback") || !strings.Contains(err.Error(), "FargateConfig.Gateway") {
		t.Fatalf("loopback refusal = %v, want the reachable-gateway fix", err)
	}
	if len(fake.runInputs) != 0 {
		t.Fatal("a loopback refusal must not start an ECS task")
	}

	// An explicit routable override is the supported escape hatch.
	l.config.Gateway = "http://gateway.internal:4000"
	if _, _, err := l.Launch(item, filepath.Join(work, "a.log")); err != nil {
		t.Fatalf("Launch with gateway override: %v", err)
	}
	if len(fake.runInputs) != 1 {
		t.Fatalf("RunTask calls = %d, want 1", len(fake.runInputs))
	}
	spec := fargateTestSpec(t, fargateTestEnvironment(t, fake.runInputs[0]))
	if spec.Gateway != "http://gateway.internal:4000" {
		t.Errorf("gateway = %q, want the override", spec.Gateway)
	}
}

func TestFargateChild_WaitTracksDescribeTasksAndExitCode(t *testing.T) {
	fake := &fakeFargateECS{describeOutputs: []*ecs.DescribeTasksOutput{
		fargateTestDescribeOutput("RUNNING", nil),
		fargateTestDescribeOutput("STOPPED", aws.Int32(7)),
	}}
	child := newFargateChild(fake, "cluster", fargateTestTaskARN, "a", "att_test", "ses_test", "", "supervisor", 0)
	err := child.Wait()
	if err == nil {
		t.Fatal("a non-zero ECS container exit should fail Wait")
	}
	var exit exitCoder
	if !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Errorf("Wait error = %v, want exit code 7", err)
	}
	if len(fake.describeInputs) != 2 {
		t.Errorf("DescribeTasks calls = %d, want running then stopped", len(fake.describeInputs))
	}
	for _, in := range fake.describeInputs {
		if aws.ToString(in.Cluster) != "cluster" || len(in.Tasks) != 1 || in.Tasks[0] != fargateTestTaskARN {
			t.Errorf("DescribeTasks input = %+v", in)
		}
	}
}

func TestFargateChild_StopAndKillUseTheECSTaskLifecycle(t *testing.T) {
	fake := &fakeFargateECS{describeOutputs: []*ecs.DescribeTasksOutput{
		fargateTestDescribeOutput("STOPPED", aws.Int32(0)),
	}}
	child := newFargateChild(fake, "cluster", fargateTestTaskARN, "a", "att_test", "ses_test", "", "supervisor", 0)
	child.Stop()
	child.Kill()
	if err := child.Wait(); err == nil {
		t.Fatal("a factory-stopped task should not report a clean item result")
	}
	if len(fake.stopInputs) != 2 {
		t.Fatalf("StopTask calls = %d, want Stop and Kill", len(fake.stopInputs))
	}
	for i, wantReason := range []string{"stop requested by the factory", "kill requested by the factory"} {
		in := fake.stopInputs[i]
		if aws.ToString(in.Cluster) != "cluster" || aws.ToString(in.Task) != fargateTestTaskARN || aws.ToString(in.Reason) != wantReason {
			t.Errorf("StopTask[%d] = %+v, want reason %q", i, in, wantReason)
		}
	}
}

func TestFargateChildContextWaitsForActualStopAfterStopError(t *testing.T) {
	t.Run("running then stopped", func(t *testing.T) {
		fake := &fakeFargateECS{
			stopErr: errors.New("lost StopTask response"),
			describeOutputs: []*ecs.DescribeTasksOutput{
				fargateTestDescribeOutput("RUNNING", nil),
				fargateTestDescribeOutput("STOPPED", aws.Int32(0)),
			},
		}
		child := newFargateChild(fake, "cluster", fargateTestTaskARN, "a", "att_test", "", "", "supervisor", 0)
		child.Stop()
		if err := child.waitForTaskContext(context.Background()); err == nil {
			t.Fatal("a factory-stopped task reported a clean result")
		}
		if len(fake.describeInputs) != 2 {
			t.Fatalf("DescribeTasks calls = %d, want running then stopped", len(fake.describeInputs))
		}
		child.mu.Lock()
		stopped := child.taskStopped
		child.mu.Unlock()
		if !stopped {
			t.Fatal("Wait returned before ECS reported STOPPED")
		}
	})

	t.Run("already stopped", func(t *testing.T) {
		fake := &fakeFargateECS{
			stopErr:         errors.New("task was already stopped"),
			describeOutputs: []*ecs.DescribeTasksOutput{fargateTestDescribeOutput("STOPPED", aws.Int32(0))},
		}
		child := newFargateChild(fake, "cluster", fargateTestTaskARN, "a", "att_test", "", "", "supervisor", 0)
		child.Stop()
		_ = child.waitForTaskContext(context.Background())
		child.mu.Lock()
		stopped := child.taskStopped
		child.mu.Unlock()
		if !stopped || len(fake.describeInputs) != 1 {
			t.Fatalf("already-stopped task was not confirmed: stopped=%v describes=%d", stopped, len(fake.describeInputs))
		}
	})
}

func TestFargateChildWaitForStopDoesNotConfirmRunningTask(t *testing.T) {
	oldTimeout := fargateStopWaitTimeout
	fargateStopWaitTimeout = time.Millisecond
	t.Cleanup(func() { fargateStopWaitTimeout = oldTimeout })
	fake := &fakeFargateECS{
		stopErr: errors.New("stop denied"),
		describeOutputs: []*ecs.DescribeTasksOutput{
			fargateTestDescribeOutput("RUNNING", nil),
		},
	}
	child := newFargateChild(fake, "cluster", fargateTestTaskARN, "a", "att_test", "", "", "supervisor", time.Hour)
	child.Stop()
	if err := child.WaitForStop(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitForStop error = %v, want the confirmation deadline", err)
	}
	child.mu.Lock()
	stopped := child.taskStopped
	child.mu.Unlock()
	if stopped {
		t.Fatal("WaitForStop confirmed a task that was still running")
	}
	if len(fake.describeInputs) != 1 {
		t.Fatalf("DescribeTasks calls = %d, want one running observation", len(fake.describeInputs))
	}
}

func TestFargateLaunchAttempt_PreservesAttemptAndSessionForRecovery(t *testing.T) {
	l, fake, work := newFargateTestLauncher(t)
	item := fargateTestItem(t, work, "a")
	child, sessionID, err := l.LaunchAttempt(item, filepath.Join(work, "a.log"), "attempt-from-durable-state")
	if err != nil {
		t.Fatalf("LaunchAttempt: %v", err)
	}
	if child == nil || sessionID == "" {
		t.Fatal("LaunchAttempt should return a child and the harness session")
	}
	spec := fargateTestSpec(t, fargateTestEnvironment(t, fake.runInputs[0]))
	if spec.AttemptID != "attempt-from-durable-state" || spec.SessionID != sessionID {
		t.Errorf("launch identity = %+v, want explicit attempt and returned session", spec)
	}
	// The explicit attempt is not a valid ECS client token, but its stable
	// token-safe form is used without losing the original in the document.
	if got := aws.ToString(fake.runInputs[0].ClientToken); got == spec.AttemptID || len(got) != 36 {
		t.Errorf("ClientToken = %q, want a stable token-safe attempt identity", got)
	}

	records := map[string]ItemState{"a": {State: StateRunning, Session: sessionID}}
	changed, recovered, _ := recoverRecords(records)
	if !changed || len(recovered) != 1 || recovered[0] != "a" {
		t.Fatalf("recoverRecords = changed %v, recovered %v", changed, recovered)
	}
	if why := records["a"].Why; !strings.Contains(why, sessionID) {
		t.Errorf("recovery reason %q does not preserve session %q", why, sessionID)
	}
}

func TestFargateLaunch_RunTaskFailureNamesTheItem(t *testing.T) {
	l, fake, work := newFargateTestLauncher(t)
	fake.runErr = errors.New("ECS unavailable")
	item := fargateTestItem(t, work, "a")
	_, _, err := l.Launch(item, filepath.Join(work, "a.log"))
	if err == nil || !strings.Contains(err.Error(), `item "a"`) || !strings.Contains(err.Error(), "ECS unavailable") {
		t.Fatalf("RunTask failure = %v, want item and cause", err)
	}
}
