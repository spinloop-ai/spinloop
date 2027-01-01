package factory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/spinloop-ai/spinloop/internal/workspace"
)

func TestFargateShellLaunchUsesDurableDocumentAndFilteredMetadata(t *testing.T) {
	l, fake, work := newFargateTestLauncher(t)
	objects := newMemObjects()
	oldLogObjects, oldLaunchWriter := newFargateLogObjects, newFargateLaunchWriter
	newFargateLogObjects = func(context.Context, string, string) (logObjectStore, error) {
		return objects, nil
	}
	newFargateLaunchWriter = newFargateLogObjects
	t.Cleanup(func() { newFargateLogObjects, newFargateLaunchWriter = oldLogObjects, oldLaunchWriter })

	l.gateway = "http://127.0.0.1:4000"
	l.token = "provider-secret"
	l.WithFactoryConfig(FactoryConfig{
		Env:      map[string]string{"FACTORY_ENV": "factory-secret"},
		Startup:  "printf 'startup\\n'",
		Shutdown: "printf 'shutdown\\n'",
		Workspace: &WorkspaceConfig{
			Store: "s3", Bucket: "workspace-bucket", Prefix: "workspaces",
		},
		State: &StateConfig{
			Store: StateDynamoDB, Table: "factory-table", Namespace: "factory-ns",
			LogsBucket: "logs-bucket", LogsPrefix: "logs-prefix",
		},
	})
	t.Setenv("OPENAI_API_KEY", "host-provider-secret")
	t.Setenv("FACTORY_ENV", "host-factory-secret")
	t.Setenv("HOST_ONLY", "host-only-secret")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "aws-secret")

	script := strings.Repeat("# a large multiline comment\n", 500) + "printf 'shell-ran\\n'\n"
	if len(script) <= fargateOverrideLimit {
		t.Fatalf("test script is only %d characters", len(script))
	}
	item := Item{
		ID: "wf", Run: script, Dir: work, Workflow: "release",
		Step: "build", StepIndex: 2, StepCount: 3,
	}
	logPath := filepath.Join(work, "wf.log")
	child, sessionID, err := l.Launch(item, logPath)
	if err != nil {
		t.Fatalf("shell Launch: %v", err)
	}
	if child == nil || sessionID != "" {
		t.Fatalf("shell launch returned child/session %v/%q, want a child and no agent session", child, sessionID)
	}
	if len(fake.runInputs) != 1 {
		t.Fatalf("RunTask calls = %d, want one", len(fake.runInputs))
	}

	overrideJSON, err := json.Marshal(fake.runInputs[0].Overrides)
	if err != nil {
		t.Fatal(err)
	}
	if len(overrideJSON) > fargateOverrideLimit {
		t.Fatalf("ECS override is %d characters, want at most %d", len(overrideJSON), fargateOverrideLimit)
	}
	if strings.Contains(string(overrideJSON), script) || strings.Contains(string(overrideJSON), "provider-secret") || strings.Contains(string(overrideJSON), "factory-secret") {
		t.Fatal("the ECS override contains the script or a credential")
	}
	env := fargateTestEnvironment(t, fake.runInputs[0])
	if env[fargateLaunchEnv] != "" {
		t.Fatal("a shell launch still inlines the raw launch document")
	}
	for _, key := range []string{
		fargateLaunchDocumentBucketEnv, fargateLaunchDocumentPrefixEnv, fargateLaunchDocumentKeyEnv,
	} {
		if env[key] == "" {
			t.Errorf("shell supervisor is missing durable document location %s", key)
		}
	}
	wantMetadata := map[string]string{
		"SPINLOOP_WORKFLOW":   "release",
		"SPINLOOP_STEP":       "build",
		"SPINLOOP_ITEM_ID":    "wf",
		"SPINLOOP_WORKSPACE":  dockerWorkspaceRoot,
		"SPINLOOP_STEP_INDEX": "2",
		"SPINLOOP_STEP_COUNT": "3",
		"SPINLOOP_DISPATCH":   "fargate",
	}
	for key, want := range wantMetadata {
		if got := env[key]; got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	for _, key := range []string{"OPENAI_API_KEY", "FACTORY_ENV", "HOST_ONLY", "AWS_SECRET_ACCESS_KEY", "SPINLOOP_FACTORY_GATEWAY_TOKEN"} {
		if _, present := env[key]; present {
			t.Errorf("shell supervisor received credential/environment variable %s", key)
		}
	}
	if env["STARTUP"] == "" || env["SHUTDOWN"] == "" {
		t.Error("shell supervisor lost its lifecycle scripts")
	}

	documentKey := env[fargateLaunchDocumentKeyEnv]
	document, ok := objects.objs[documentKey]
	if !ok {
		t.Fatalf("durable launch document %q was not written", documentKey)
	}
	var spec fargateLaunchSpec
	if err := json.Unmarshal([]byte(document), &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Run != script || spec.SessionID != "" || spec.ConfigFile != "" || spec.Config != "" {
		t.Errorf("shell launch document has unexpected agent configuration: %+v", spec)
	}
	if len(spec.Command) < 2 || spec.Command[0] != "/bin/sh" || spec.Command[1] != "-c" {
		t.Errorf("shell command = %q, want /bin/sh -c", spec.Command)
	}
	if !strings.Contains(strings.Join(spec.Command, " "), script) {
		t.Error("the durable launch document does not carry the complete shell command")
	}
	if _, err := os.Stat(ItemConfigDir(work)); !os.IsNotExist(err) {
		t.Errorf("shell launch rendered provider config: %v", err)
	}

	// The returned child is the same ECS-fenced child used by agent launches.
	child.Stop()
	if len(fake.stopInputs) != 1 || aws.ToString(fake.stopInputs[0].Task) != fargateTestTaskARN {
		t.Fatalf("shell child did not stop its ECS task: %+v", fake.stopInputs)
	}
	if err := child.Wait(); err == nil {
		t.Fatal("a stopped shell task was reported as clean")
	}
}

func TestExecuteFargateSpecShellMetadataWorkspaceAndDurableLog(t *testing.T) {
	dir := t.TempDir()
	workspaceDir := filepath.Join(dir, "workspace")
	logPath := filepath.Join(dir, "step.log")
	objects := newMemObjects()
	fakeWorkspace := &fakeFargateWorkspace{has: true}
	oldObjects, oldWorkspace, oldInterval := newLogObjects, newFargateWorkspace, fargateLogShipInterval
	newLogObjects = func(context.Context, string, string) (logObjectStore, error) { return objects, nil }
	newFargateWorkspace = func(fargateLaunchSpec) (workspace.Store, error) { return fakeWorkspace, nil }
	fargateLogShipInterval = time.Hour
	t.Cleanup(func() {
		newLogObjects, newFargateWorkspace, fargateLogShipInterval = oldObjects, oldWorkspace, oldInterval
	})
	t.Setenv("OPENAI_API_KEY", "host-provider-secret")
	t.Setenv("FACTORY_ENV", "host-factory-secret")
	t.Setenv("HOST_ONLY", "host-only-secret")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "aws-secret")

	script := `cat from-store.txt
{
  printf 'workflow=%s\n' "$SPINLOOP_WORKFLOW"
  printf 'step=%s\n' "$SPINLOOP_STEP"
  printf 'item=%s\n' "$SPINLOOP_ITEM_ID"
  printf 'workspace=%s\n' "$SPINLOOP_WORKSPACE"
  printf 'step.index=%s\n' "$SPINLOOP_STEP_INDEX"
  printf 'step.count=%s\n' "$SPINLOOP_STEP_COUNT"
  printf 'dispatch=%s\n' "$SPINLOOP_DISPATCH"
  printf 'provider=%s\n' "${OPENAI_API_KEY-}"
  printf 'factory=%s\n' "${FACTORY_ENV-}"
  printf 'host=%s\n' "${HOST_ONLY-}"
  printf 'aws=%s\n' "${AWS_SECRET_ACCESS_KEY-}"
} > result.txt
printf 'shell-output\n'
`
	item := Item{
		ID: "wf", Run: script, Dir: dir, Workflow: "release",
		Step: "build", StepIndex: 2, StepCount: 3,
	}
	hc := FactoryConfig{
		Startup: "printf 'startup\\n'", Shutdown: "printf 'shutdown\\n'",
		Workspace: &WorkspaceConfig{Store: "s3", Bucket: "workspace-bucket", Prefix: "workspaces"},
		State: &StateConfig{
			Store: StateDynamoDB, Table: "factory-table", Namespace: "factory-ns",
			LogsBucket: "logs-bucket", LogsPrefix: "logs-prefix",
		},
	}
	spec := newFargateShellSpec(hc, item, "att_shell", dir, workspaceDir, logPath, "wf/build/att_shell.log", "wf/build.log", "logs-bucket", "logs-prefix")
	spec.ContainerLogPath = logPath
	// Even a malformed document must not turn this into a general environment
	// forwarder. The command-side allowlist removes these values.
	spec.Environment = append(spec.Environment,
		"AWS_SECRET_ACCESS_KEY=malformed-secret",
		"FACTORY_ENV=malformed-factory-secret",
		"HOST_ONLY=malformed-host-secret",
		"SPINLOOP_FACTORY_GATEWAY_TOKEN=malformed-gateway-secret",
	)
	if err := executeFargateSpec(context.Background(), spec); err != nil {
		t.Fatalf("execute shell spec: %v", err)
	}
	if fakeWorkspace.mirrorCalls != 1 || fakeWorkspace.syncCalls != 1 {
		t.Fatalf("workspace calls = mirror %d sync %d, want one each", fakeWorkspace.mirrorCalls, fakeWorkspace.syncCalls)
	}
	result, err := os.ReadFile(filepath.Join(workspaceDir, "result.txt"))
	if err != nil {
		t.Fatal(err)
	}
	want := "workflow=release\n" +
		"step=build\n" +
		"item=wf\n" +
		"workspace=" + workspaceDir + "\n" +
		"step.index=2\n" +
		"step.count=3\n" +
		"dispatch=fargate\n" +
		"provider=\n" +
		"factory=\n" +
		"host=\n" +
		"aws=\n"
	if string(result) != want {
		t.Errorf("shell metadata/environment =\n%s\nwant:\n%s", result, want)
	}
	if fakeWorkspace.synced != want {
		t.Errorf("workspace sync-back = %q, want %q", fakeWorkspace.synced, want)
	}
	for _, key := range []string{spec.LogKey, spec.LatestLogKey} {
		if !strings.Contains(objects.objs[key], "shell-output") || !strings.Contains(objects.objs[key], "done") {
			t.Errorf("durable log %q = %q", key, objects.objs[key])
		}
		if !strings.Contains(objects.objs[key], "from store") || !strings.Contains(objects.objs[key], "startup") || !strings.Contains(objects.objs[key], "shutdown") {
			t.Errorf("durable log %q lost mirror/lifecycle output: %q", key, objects.objs[key])
		}
	}
}

func TestExecuteFargateSpecShellScriptLargerThanECSOverrideLimit(t *testing.T) {
	dir := t.TempDir()
	script := strings.Repeat("# comment over the ECS override limit\n", 400) + "printf large > large.txt\n"
	if len(script) <= fargateOverrideLimit {
		t.Fatalf("test script is only %d characters", len(script))
	}
	spec := fargateLaunchSpec{
		Kind: fargateLaunchKindShell, Harness: fargateLaunchKindShell,
		ItemID: "large", AttemptID: "att_large", Run: script,
		Command:      []string{"/bin/sh", "-c", script},
		WorkspaceDir: filepath.Join(dir, "workspace"),
		LogPath:      filepath.Join(dir, "large.log"),
	}
	if err := executeFargateSpec(context.Background(), spec); err != nil {
		t.Fatalf("execute large shell spec: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(spec.WorkspaceDir, "large.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "large" {
		t.Fatalf("large script output = %q", data)
	}
}

func TestFargateSpecForIntentShellSkipsHarnessAndGateway(t *testing.T) {
	index := 1
	script := "printf 'hosted shell\\n'\n"
	state := &ItemState{Steps: []StepState{
		{Name: "prepare", State: StepDone},
		{Name: "build", State: StepPending},
		{Name: "verify", State: StepPending},
	}}
	intent := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: "wf", AttemptID: "att_hosted",
		Operation: OutboxOperationDispatch, Dispatch: true,
		Item: DispatchItem{ID: "wf", Workflow: "release", Dir: "./wf", Model: "org/model"},
		Step: "build", StepIndex: &index, State: state,
	}
	workflows := map[string][]WorkflowStep{"release": {
		{Name: "prepare", Prompt: "prepare"},
		{Name: "build", Run: script},
		{Name: "verify", Prompt: "verify"},
	}}
	hc := FactoryConfig{
		Harness: "not-a-registered-harness",
		Env:     map[string]string{"FACTORY_ENV": "factory-secret"},
		Workspace: &WorkspaceConfig{
			Store: "s3", Bucket: "workspace-bucket", Prefix: "workspaces",
		},
		State: &StateConfig{
			Store: StateDynamoDB, Table: "factory-table", Namespace: "ns",
			LogsBucket: "logs-bucket", LogsPrefix: "logs-prefix",
		},
	}
	t.Setenv("SPINLOOP_FACTORY_GATEWAY_URL", "")
	t.Setenv("SPINLOOP_FACTORY_GATEWAY_TOKEN", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv(FargateItemRootEnv, "/item")
	tbl := newHostedMemTable()
	if err := saveDynamoWorkflowInputs(context.Background(), tbl, "ns", map[string]workflowDefinitionSnapshot{
		"wf": snapshotWorkflowDefinition("release", workflows["release"]),
	}); err != nil {
		t.Fatal(err)
	}
	spec, err := fargateSpecForIntent(hc, workflows, intent, tbl)
	if err != nil {
		t.Fatalf("hosted shell intent resolution: %v", err)
	}
	if spec.Run != script || spec.SessionID != "" || spec.Harness != "shell" || spec.Gateway != "" || spec.BaseURL != "" || spec.ConfigFile != "" {
		t.Errorf("hosted shell spec resolved agent configuration: %+v", spec)
	}
	if spec.ItemDir != "/item" || spec.WorkspaceDir != "/item/workspace" {
		t.Errorf("hosted shell paths = %q/%q", spec.ItemDir, spec.WorkspaceDir)
	}
	if spec.LogKey != "wf/build/att_hosted.log" || spec.LatestLogKey != "wf/build.log" {
		t.Errorf("hosted shell log identities = %q/%q", spec.LogKey, spec.LatestLogKey)
	}
	metadata := map[string]string{}
	for _, entry := range spec.Environment {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			metadata[key] = value
		}
	}
	for key, want := range map[string]string{
		"SPINLOOP_WORKFLOW": "release", "SPINLOOP_STEP": "build", "SPINLOOP_ITEM_ID": "wf",
		"SPINLOOP_WORKSPACE": "/item/workspace", "SPINLOOP_STEP_INDEX": "2", "SPINLOOP_STEP_COUNT": "3",
		"SPINLOOP_DISPATCH": "fargate",
	} {
		if metadata[key] != want {
			t.Errorf("%s = %q, want %q", key, metadata[key], want)
		}
	}
	for _, key := range []string{"FACTORY_ENV", "OPENAI_API_KEY", "SPINLOOP_FACTORY_GATEWAY_TOKEN", "AWS_SECRET_ACCESS_KEY"} {
		if _, present := metadata[key]; present {
			t.Errorf("hosted shell spec carries %s", key)
		}
	}
	if !strings.Contains(spec.StartNote, "shell step") || strings.Contains(spec.StartNote, "running against") {
		t.Errorf("hosted shell launch note = %q", spec.StartNote)
	}
}

func TestHostedFargateShellFailureFinishesStepWithoutSession(t *testing.T) {
	tbl := newHostedMemTable()
	index := 0
	script := "exit 7\n"
	intent := DispatchIntent{
		Version: 1, Namespace: "ns", ItemID: "wf", AttemptID: "att_shell_failure",
		Operation: OutboxOperationDispatch, Dispatch: true,
		Item: DispatchItem{ID: "wf", Workflow: "release", Dir: "./wf", Model: "org/model"},
		Step: "build", StepIndex: &index,
	}
	attrs, err := durableIntentRow(intent, OutboxStatusPending)
	if err != nil {
		t.Fatal(err)
	}
	if err := tbl.put(context.Background(), "ns", dynamoRowOutbox+intent.AttemptID, attrs); err != nil {
		t.Fatal(err)
	}
	workflows := map[string][]WorkflowStep{"release": {{Name: "build", Run: script}}}
	spec := fargateLaunchSpec{
		ItemID: "wf", AttemptID: intent.AttemptID, Run: script,
		LogKey: "wf/build.log",
	}
	run, err := beginHostedFargateRun(context.Background(), tbl, tbl, "ns", intent, spec, workflows)
	if err != nil {
		t.Fatalf("begin hosted shell run: %v", err)
	}
	if run.state.Session != "" || run.state.Steps[0].State != StepRunning {
		t.Fatalf("hosted shell begin state = %+v", run.state)
	}
	if err := finishHostedFargateRun(context.Background(), tbl, run, errors.New("exit 7")); err != nil {
		t.Fatalf("finish hosted shell run: %v", err)
	}
	stateRow, ok, err := tbl.get(context.Background(), "ns", dynamoRowState+"wf")
	if err != nil || !ok {
		t.Fatalf("shell state row missing: %v, %v", ok, err)
	}
	var state ItemState
	if err := json.Unmarshal([]byte(attrStr(stateRow, "doc")), &state); err != nil {
		t.Fatal(err)
	}
	if state.State != StateFailed || state.Session != "" || state.Steps[0].State != StepFailed {
		t.Errorf("hosted shell failure state = %+v", state)
	}
	outbox, ok, err := tbl.get(context.Background(), "ns", dynamoRowOutbox+intent.AttemptID)
	if err != nil || !ok || attrStr(outbox, "status") != OutboxStatusFailed {
		t.Errorf("hosted shell outbox = %q, ok=%v, err=%v", attrStr(outbox, "status"), ok, err)
	}
}

func TestFargateSupervisorRejectsLegacyLaunchAndIntentInstructions(t *testing.T) {
	for _, key := range []string{
		FargateIntentEnvVar, FargateAttemptEnvVar, fargateLaunchDocumentBucketEnv,
		fargateLaunchDocumentPrefixEnv, fargateLaunchDocumentKeyEnv,
	} {
		t.Setenv(key, "")
	}

	t.Run("raw launch JSON", func(t *testing.T) {
		t.Setenv(fargateLaunchEnv, `{"itemId":"a","attemptId":"att_a","instructions":"old"}`)
		err := RunFargateSupervisorFromEnvironment()
		if err == nil || !strings.Contains(err.Error(), "back up") || !strings.Contains(err.Error(), "rename instructions to prompt") {
			t.Fatalf("legacy launch error = %v, want actionable migration guidance", err)
		}
	})

	t.Run("raw durable intent JSON", func(t *testing.T) {
		t.Setenv(fargateLaunchEnv, "")
		t.Setenv(FargateIntentEnvVar, `{"itemId":"a","attemptId":"att_a","item":{"id":"a","instructions":""}}`)
		err := RunFargateSupervisorFromEnvironment()
		if err == nil || !strings.Contains(err.Error(), "back up") || !strings.Contains(err.Error(), "rename instructions to prompt") {
			t.Fatalf("legacy intent error = %v, want actionable migration guidance", err)
		}
	})
}

func TestFargateDurableRowsRejectLegacyInstructions(t *testing.T) {
	t.Run("outbox intent document", func(t *testing.T) {
		intent := DispatchIntent{
			Version: 1, Namespace: "ns", ItemID: "a", AttemptID: "att_a",
			Operation: OutboxOperationDispatch, Dispatch: true,
			Item: DispatchItem{ID: "a", Prompt: "new"},
		}
		row, err := durableIntentRow(intent, OutboxStatusPending)
		if err != nil {
			t.Fatal(err)
		}
		row["doc"] = sAttr(`{"itemId":"a","attemptId":"att_a","item":{"id":"a","instructions":"old"}}`)
		_, err = fargateIntentFromRow(row)
		if err == nil || !strings.Contains(err.Error(), "back up") || !strings.Contains(err.Error(), "rename instructions to prompt") {
			t.Fatalf("legacy outbox error = %v, want actionable migration guidance", err)
		}
	})

	t.Run("DynamoDB item row", func(t *testing.T) {
		tbl := newHostedMemTable()
		row := durableItemAttrs(fileItemFromItem(Item{ID: "a", Prompt: "new"}), 0, "2026-01-01T00:00:00Z")
		// Presence, including an empty legacy value, must be rejected rather
		// than silently decoded as a missing prompt.
		row["instructions"] = sAttr("")
		if err := tbl.put(context.Background(), "ns", dynamoRowItem+"a", row); err != nil {
			t.Fatal(err)
		}
		err := validateHostedItemIntent(context.Background(), tbl, "ns", DispatchIntent{
			ItemID: "a", Item: DispatchItem{ID: "a", Prompt: "new"},
		})
		if err == nil || !strings.Contains(err.Error(), "back up") || !strings.Contains(err.Error(), "rename instructions to prompt") {
			t.Fatalf("legacy item-row error = %v, want actionable migration guidance", err)
		}
	})
}

func TestFargateLaunchDocumentFromEnvironmentRejectsLegacyInstructions(t *testing.T) {
	objects := newMemObjects()
	objects.objs["launches/att_a.json"] = `{"itemId":"a","attemptId":"att_a","instructions":"old"}`
	oldReader := newFargateLaunchReader
	newFargateLaunchReader = func(context.Context, string, string) (logObjectStore, error) { return objects, nil }
	t.Cleanup(func() { newFargateLaunchReader = oldReader })
	t.Setenv(fargateLaunchDocumentBucketEnv, "logs-bucket")
	t.Setenv(fargateLaunchDocumentPrefixEnv, "logs")
	t.Setenv(fargateLaunchDocumentKeyEnv, "launches/att_a.json")
	t.Setenv("SPINLOOP_ITEM_ID", "a")
	t.Setenv("SPINLOOP_ATTEMPT_ID", "att_a")
	_, found, err := fargateLaunchDocumentFromEnvironment(context.Background())
	if !found || err == nil || !strings.Contains(err.Error(), "back up") || !strings.Contains(err.Error(), "rename instructions to prompt") {
		t.Fatalf("durable launch legacy result = found %v, err %v; want actionable migration guidance", found, err)
	}
}
