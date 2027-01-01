package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/runtime"
)

// recordedCall is one external command or workspace/secret seam invocation.
type recordedCall struct {
	Args []string
	Dir  string
	Env  []string
}

// stubRuntimeSeams keeps deploy tests hermetic. The fake add-runtime command
// updates the registry just enough for ConfigureRuntime to reconcile it.
func stubRuntimeSeams(t *testing.T) *[]recordedCall {
	t.Helper()
	var calls []recordedCall
	origStep, origCapture, origNPM := runRuntimeStep, runRuntimeCapture, runRuntimeNPM
	origBucket, origSecret, origFactorySecret := ensureWorkspaceBucket, ensureGatewaySecret, ensureFactoryAPISecret
	origCallerAccount := runtimeCallerAccountFn
	origPackageManager := checkRuntimePackageManager
	origDownload, origSourceDir := runtimeHarnessDownload, runtimeHarnessSourceDir
	t.Cleanup(func() {
		runRuntimeStep, runRuntimeCapture, runRuntimeNPM = origStep, origCapture, origNPM
		ensureWorkspaceBucket, ensureGatewaySecret, ensureFactoryAPISecret = origBucket, origSecret, origFactorySecret
		runtimeCallerAccountFn = origCallerAccount
		checkRuntimePackageManager = origPackageManager
		runtimeHarnessDownload, runtimeHarnessSourceDir = origDownload, origSourceDir
	})
	sourceDir := runtimeTestHarnessDir(t)
	runtimeHarnessSourceDir = func(string) (string, error) { return sourceDir, nil }
	runtimeHarnessDownload = func(context.Context, string, string) error { return nil }
	checkRuntimePackageManager = func([]string) error { return nil }
	runtimeCallerAccountFn = func(context.Context, string) (string, error) { return "123456789012", nil }
	runRuntimeStep = func(project string, args []string, _ []byte, env []string) error {
		calls = append(calls, recordedCall{Args: append([]string(nil), args...), Dir: project, Env: append([]string(nil), env...)})
		if len(args) >= 2 && args[0] == "create" {
			name := ""
			for i, arg := range args {
				if arg == "--name" && i+1 < len(args) {
					name = args[i+1]
				}
			}
			if name == "" {
				return errors.New("create requires a name")
			}
			dir := filepath.Join(project, name)
			if err := os.MkdirAll(filepath.Join(dir, "agentcore"), 0o755); err != nil {
				return err
			}
			body := fmt.Sprintf(`{"name":%q,"runtimes":[],"harnesses":[]}`, name)
			return os.WriteFile(filepath.Join(dir, "agentcore", "agentcore.json"), []byte(body), 0o600)
		}
		if len(args) >= 2 && args[0] == "add" && args[1] == "runtime" {
			name := ""
			for i, arg := range args {
				if arg == "--name" && i+1 < len(args) {
					name = args[i+1]
				}
			}
			path := filepath.Join(project, "agentcore", "agentcore.json")
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			var doc map[string]any
			if err := json.Unmarshal(data, &doc); err != nil {
				return err
			}
			doc["runtimes"] = append(doc["runtimes"].([]any), map[string]any{"name": name})
			data, err = json.Marshal(doc)
			if err != nil {
				return err
			}
			return os.WriteFile(path, data, 0o600)
		}
		return nil
	}
	runRuntimeCapture = func(project string, args []string, env []string) (string, error) {
		calls = append(calls, recordedCall{Args: append([]string{"agentcore"}, args...), Dir: project, Env: append([]string(nil), env...)})
		data, err := os.ReadFile(filepath.Join(project, "agentcore", "agentcore.json"))
		if err != nil {
			return "", err
		}
		var doc struct {
			Runtimes []struct {
				Name string `json:"name"`
			} `json:"runtimes"`
		}
		if err := json.Unmarshal(data, &doc); err != nil {
			return "", err
		}
		name := "strands"
		if len(doc.Runtimes) > 0 {
			name = doc.Runtimes[0].Name
		}
		return fmt.Sprintf(`{"projectName":"p","target":"default","region":"us-east-1","resources":[{"resourceType":"runtime","name":%q,"deploymentState":"deployed","arn":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/%s-abc"}]}`, name, name), nil
	}
	runRuntimeNPM = func(dir string, args []string, env []string) error {
		calls = append(calls, recordedCall{Args: append([]string{"npm"}, args...), Dir: dir, Env: append([]string(nil), env...)})
		return nil
	}
	ensureWorkspaceBucket = func(bucket, _ string, create bool, region string) error {
		calls = append(calls, recordedCall{Args: []string{"workspace-bucket", bucket, fmt.Sprintf("create=%v", create), region}})
		return nil
	}
	ensureGatewaySecret = func(_ context.Context, region, name, _ string) (string, error) {
		calls = append(calls, recordedCall{Args: []string{"gateway-secret", name, region}})
		return fmt.Sprintf("arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/%s/gateway-abc123", name), nil
	}
	ensureFactoryAPISecret = func(_ context.Context, region, name string) (string, error) {
		calls = append(calls, recordedCall{Args: []string{"factory-api-secret", name, region}})
		return fmt.Sprintf("arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/%s/factory-api-abc123", name), nil
	}
	return &calls
}

func runtimeTestHarnessDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := goruntime.Caller(0)
	if !ok {
		t.Fatal("locating the harness source directory")
	}
	return filepath.Join(filepath.Dir(file), "..", "..", "harness")
}

func runtimeProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"name":"p","runtimes":[],"harnesses":[]}`
	if err := os.WriteFile(filepath.Join(dir, "agentcore", "agentcore.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runtimeFleet(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fleet.yaml")
	body := `gateway:
  url: https://abc123.lambda-url.us-east-1.on.aws
  tokenEnv: FLEET_GATEWAY_TOKEN
nodes:
  - name: qwen
    kind: cloud
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_GATEWAY_TOKEN", "the-gateway-token")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_DEFAULT_REGION", "")
	return path
}

func writeRuntimeFactory(t *testing.T, project, extra string) {
	t.Helper()
	body := "dispatch: agentcore\n" +
		"dispatch-agentcore-project: " + project + "\n" +
		"dispatch-agentcore-runtime: strands\n" +
		"model: qwen3.6-27b\n" + extra +
		"workspace:\n  store: s3\n  bucket: ws-bucket\n"
	mustWrite(t, "factory.yaml", body)
}

func TestValidateRuntimeHTTPURL(t *testing.T) {
	if err := validateRuntimeHTTPURL("https://factory.example/v1", "factory"); err != nil {
		t.Fatalf("valid URL refused: %v", err)
	}
	for _, raw := range []string{"not-a-url", "ftp://factory.example", "https://user:pass@factory.example", "https://factory.example?x=1"} {
		if err := validateRuntimeHTTPURL(raw, "factory"); err == nil {
			t.Errorf("invalid URL %q was accepted", raw)
		}
	}
}

func TestRuntimeDeploy_CustomHappyPath(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	writeRuntimeFactory(t, project, "")

	stdout := captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	joined := ""
	for _, call := range *calls {
		joined += strings.Join(call.Args, " ") + "\n"
		if strings.Contains(strings.Join(call.Args, " "), "the-gateway-token") {
			t.Errorf("credential appeared in an external argument: %v", call.Args)
		}
		if call.Env == nil {
			continue
		}
		for _, entry := range call.Env {
			name, value, ok := strings.Cut(entry, "=")
			if ok && (name == "FLEET_GATEWAY_TOKEN" || value == "the-gateway-token") {
				t.Errorf("credential appeared in subprocess environment variable %s", name)
			}
		}
		if len(call.Args) > 0 && call.Args[0] == "npm" {
			if got, want := strings.Join(call.Args, " "), "npm install --ignore-scripts --no-audit --no-fund --workspaces=false --prefix ."; got != want {
				t.Errorf("npm install arguments = %q, want %q", got, want)
			}
			for _, entry := range call.Env {
				name, _, ok := strings.Cut(entry, "=")
				if ok && strings.HasPrefix(strings.ToUpper(name), "AWS_") {
					t.Errorf("npm subprocess inherited AWS setting %s", name)
				}
			}
			continue
		}
		if region, ok := envValue(call.Env, "AWS_REGION"); !ok || region != "us-east-1" {
			t.Errorf("AWS_REGION was not preserved for %v", call.Args)
		}
	}
	for _, want := range []string{"add runtime", "--language typescript", "--platform-version V2", "npm install --ignore-scripts", "build", "deploy"} {
		if !strings.Contains(joined, want) {
			t.Errorf("deploy calls missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "add harness") || strings.Contains(joined, "harness.yaml") {
		t.Errorf("managed harness flow was invoked:\n%s", joined)
	}
	if !strings.Contains(stdout, "Deployed custom runtime") || !strings.Contains(stdout, ":runtime/strands-abc") || !strings.Contains(stdout, "--dispatch-agentcore-runtime strands") {
		t.Errorf("deploy output missing custom runtime facts:\n%s", stdout)
	}
	if strings.Contains(stdout, "the-gateway-token") {
		t.Error("credential appeared in deploy output")
	}
	deployment, err := runtime.ReadDeployment(project)
	if err != nil {
		t.Fatal(err)
	}
	if deployment.State != runtime.DeployedState || !strings.Contains(deployment.RuntimeArn, ":runtime/") || deployment.Region != "us-east-1" || deployment.Target != "default" {
		t.Errorf("deployment metadata = %+v", deployment)
	}
}

func TestRuntimeDeploy_PropagatesSelectedTargetAndRegion(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	writeRuntimeFactory(t, project, "dispatch-agentcore-target: prod\n"+
		"dispatch-agentcore-region: eu-west-1\n"+
		"dispatch-agentcore-factory-api-url: https://factory.example\n")
	targets := `[{"name":"prod","region":"eu-west-1","account":"123456789012"}]`
	if err := os.WriteFile(filepath.Join(project, "agentcore", "aws-targets.json"), []byte(targets), 0o600); err != nil {
		t.Fatal(err)
	}
	ensureGatewaySecret = func(_ context.Context, region, name, _ string) (string, error) {
		*calls = append(*calls, recordedCall{Args: []string{"gateway-secret", name, region}})
		return "arn:aws:secretsmanager:eu-west-1:123456789012:secret:spinloop/runtime/strands/gateway-abc123", nil
	}
	ensureFactoryAPISecret = func(_ context.Context, region, name string) (string, error) {
		*calls = append(*calls, recordedCall{Args: []string{"factory-api-secret", name, region}})
		return "arn:aws:secretsmanager:eu-west-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123", nil
	}
	runRuntimeCapture = func(project string, args []string, env []string) (string, error) {
		*calls = append(*calls, recordedCall{Args: append([]string{"agentcore"}, args...), Dir: project, Env: append([]string(nil), env...)})
		return `{"projectName":"p","target":"prod","region":"eu-west-1","resources":[{"resourceType":"runtime","name":"strands","deploymentState":"deployed","arn":"arn:aws:bedrock-agentcore:eu-west-1:123456789012:runtime/strands-abc"}]}`, nil
	}
	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	joined := ""
	for _, call := range *calls {
		joined += strings.Join(call.Args, " ") + "\n"
	}
	for _, want := range []string{
		"build --region eu-west-1",
		"deploy --target prod --region eu-west-1",
		"status --target prod --region eu-west-1 --json",
		"workspace-bucket ws-bucket create=false eu-west-1",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("deploy calls missing %q:\n%s", want, joined)
		}
	}
	deployment, err := runtime.ReadDeployment(project)
	if err != nil {
		t.Fatal(err)
	}
	if deployment.Target != "prod" || deployment.Region != "eu-west-1" {
		t.Fatalf("deployment target/region = %+v", deployment)
	}
}

func TestRuntimeDeploy_AccountMismatchFailsBeforeProvisioning(t *testing.T) {
	calls := stubRuntimeSeams(t)
	runtimeCallerAccountFn = func(context.Context, string) (string, error) { return "999999999999", nil }
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	writeRuntimeFactory(t, project, "dispatch-agentcore-target: prod\ndispatch-agentcore-region: eu-west-1\n")
	mustWrite(t, filepath.Join(project, "agentcore", "aws-targets.json"), `[{"name":"prod","region":"eu-west-1","account":"123456789012"}]`)
	if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err == nil || !strings.Contains(err.Error(), "AWS caller is account 999999999999") {
		t.Fatalf("account mismatch error = %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("provisioning occurred after account mismatch: %+v", *calls)
	}
}

func TestRuntimeDeploy_RedeployInheritsFactoryAPIURL(t *testing.T) {
	stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	writeRuntimeFactory(t, project, "dispatch-agentcore-factory-api-url: https://factory.example\n")
	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err != nil {
			t.Fatalf("first deploy: %v", err)
		}
	})
	writeRuntimeFactory(t, project, "")
	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err != nil {
			t.Fatalf("redeploy: %v", err)
		}
	})
	deployment, err := runtime.ReadDeployment(project)
	if err != nil {
		t.Fatal(err)
	}
	if deployment.FactoryAPIURL != "https://factory.example" {
		t.Fatalf("redeploy lost the factory API URL: %+v", deployment)
	}
}

func TestRuntimeDeploy_RedeployPreservesDestinationsAndRefusesChanges(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "dispatch: agentcore\n"+
		"dispatch-agentcore-project: "+project+"\n"+
		"dispatch-agentcore-runtime: strands\n"+
		"model: qwen3.6-27b\n"+
		"state:\n  store: dynamodb\n  table: state\n  namespace: ns\n"+
		"  logs-bucket: logs-bucket\n  logs-prefix: custom-logs\n"+
		"workspace:\n  store: s3\n  bucket: ws-bucket\n  prefix: custom-workspaces\n")
	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err != nil {
			t.Fatalf("first deploy: %v", err)
		}
	})
	writeRuntimeFactory(t, project, "")
	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err != nil {
			t.Fatalf("redeploy with omitted destinations: %v", err)
		}
	})
	deployment, err := runtime.ReadDeployment(project)
	if err != nil {
		t.Fatal(err)
	}
	if deployment.Workspace.LogsBucket != "logs-bucket" || deployment.Workspace.LogsPrefix != "custom-logs" || deployment.Workspace.Prefix != "custom-workspaces" {
		t.Fatalf("redeploy did not inherit destinations: %+v", deployment.Workspace)
	}

	// An explicit destination change is refused before any new provisioning
	// call and leaves the last good metadata untouched.
	*calls = nil
	mustWrite(t, "factory.yaml", "dispatch: agentcore\n"+
		"dispatch-agentcore-project: "+project+"\n"+
		"dispatch-agentcore-runtime: strands\n"+
		"model: qwen3.6-27b\n"+
		"state:\n  store: dynamodb\n  table: state\n  namespace: ns\n"+
		"  logs-bucket: other-logs\n  logs-prefix: custom-logs\n"+
		"workspace:\n  store: s3\n  bucket: ws-bucket\n  prefix: custom-workspaces\n")
	if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err == nil || !strings.Contains(err.Error(), "cannot change in place") {
		t.Fatalf("destination change error = %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("provisioning occurred after destination refusal: %+v", *calls)
	}
	after, err := runtime.ReadDeployment(project)
	if err != nil {
		t.Fatal(err)
	}
	if after.Workspace.LogsBucket != "logs-bucket" {
		t.Fatalf("destination refusal changed metadata: %+v", after.Workspace)
	}
}

func TestRuntimeDeploy_PrefixOnlyDestinationChangeIsRefused(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	factoryBody := func(prefix string) string {
		return "dispatch: agentcore\n" +
			"dispatch-agentcore-project: " + project + "\n" +
			"dispatch-agentcore-runtime: strands\nmodel: m\n" +
			"state:\n  store: dynamodb\n  table: state\n  namespace: ns\n" +
			"  logs-bucket: logs-bucket\n  logs-prefix: " + prefix + "\n" +
			"workspace:\n  store: s3\n  bucket: ws-bucket\n"
	}
	mustWrite(t, "factory.yaml", factoryBody("custom-logs"))
	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err != nil {
			t.Fatalf("first deploy: %v", err)
		}
	})
	*calls = nil
	// Omit logs-bucket but explicitly change only its prefix. This must not be
	// silently ignored in favour of the recorded destination.
	mustWrite(t, "factory.yaml", "dispatch: agentcore\n"+
		"dispatch-agentcore-project: "+project+"\n"+
		"dispatch-agentcore-runtime: strands\nmodel: m\n"+
		"state:\n  store: dynamodb\n  table: state\n  namespace: ns\n"+
		"  logs-prefix: other-logs\n"+
		"workspace:\n  store: s3\n  bucket: ws-bucket\n")
	if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err == nil || !strings.Contains(err.Error(), "cannot change in place") {
		t.Fatalf("prefix-only destination change error = %v", err)
	}
	for _, call := range *calls {
		if len(call.Args) > 0 && (call.Args[0] == "workspace-bucket" || call.Args[0] == "gateway-secret" || call.Args[0] == "add" || call.Args[0] == "npm") {
			t.Fatalf("provisioning occurred after prefix-only refusal: %+v", call.Args)
		}
	}
}

func TestRuntimeDeploy_WorkspaceFailurePrecedesProvisioning(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	writeRuntimeFactory(t, project, "")
	ensureWorkspaceBucket = func(_, _ string, _ bool, _ string) error {
		return errors.New(`the workspace bucket "ws-bucket" does not exist — create it, or set workspace.create-if-not-exists: true`)
	}
	err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath})
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("workspace refusal = %v", err)
	}
	for _, call := range *calls {
		if call.Args[0] == "gateway-secret" || call.Args[0] == "add" || call.Args[0] == "npm" {
			t.Errorf("provisioning happened after workspace refusal: %v", call.Args)
		}
	}
}

func TestRuntimeDeploy_OmittedWorkspaceIsRefusedWithoutProvisioning(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "dispatch: agentcore\ndispatch-agentcore-project: "+project+"\ndispatch-agentcore-runtime: strands\nmodel: m\n")
	if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err == nil || !strings.Contains(err.Error(), "needs an S3 workspace") {
		t.Fatalf("omitted workspace error = %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("provisioning occurred without a workspace: %+v", *calls)
	}
}

func TestRuntimeDeploy_RequiresS3Workspace(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "dispatch-agentcore-project: "+project+"\ndispatch-agentcore-runtime: strands\nmodel: m\nworkspace:\n  store: local\n")
	err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath})
	if err == nil || !strings.Contains(err.Error(), "workspace.store") {
		t.Fatalf("local workspace should be refused: %v", err)
	}
	if len(*calls) != 0 {
		t.Errorf("no provisioning should happen for an invalid workspace: %v", *calls)
	}
}

func TestRuntimeDeploy_RefusesManagedHarnessConfig(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "dispatch-agentcore-project: "+project+"\ndispatch-agentcore-harness: strands\nmodel: m\n")
	err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath})
	if err == nil || !strings.Contains(err.Error(), "dispatch-agentcore-runtime") {
		t.Fatalf("managed config should name the custom replacement: %v", err)
	}
	if len(*calls) != 0 {
		t.Errorf("managed config invoked provisioning: %v", *calls)
	}
}

func TestRuntimeDeploy_FlagsWinOverCustomFactoryFields(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "dispatch-agentcore-project: "+project+"\ndispatch-agentcore-runtime: yaml_runtime\nmodel: yaml-model\nworkspace:\n  store: s3\n  bucket: ws-bucket\n")
	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath, name: "flag_runtime", model: "flag-model"}); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	joined := ""
	for _, call := range *calls {
		joined += strings.Join(call.Args, " ")
	}
	if !strings.Contains(joined, "flag_runtime") || !strings.Contains(joined, "flag-model") {
		t.Errorf("explicit flags did not win: %s", joined)
	}
}

func TestRuntimeDeploy_MissingRuntimeARNIsAnError(t *testing.T) {
	stubRuntimeSeams(t)
	runRuntimeCapture = func(_ string, _ []string, _ []string) (string, error) {
		return `{"projectName":"p","resources":[]}`, nil
	}
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	writeRuntimeFactory(t, project, "")
	err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath})
	if err == nil || !strings.Contains(err.Error(), "no Runtime V2 ARN") {
		t.Fatalf("missing ARN should not be reported as a successful deploy: %v", err)
	}
	deployment, readErr := runtime.ReadDeployment(project)
	if readErr != nil || deployment.State != "failed" {
		t.Errorf("failed deployment metadata = %+v, %v", deployment, readErr)
	}
}

func TestRuntimeDeploy_FailedRedeployPreservesLastGoodMetadata(t *testing.T) {
	stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	writeRuntimeFactory(t, project, "")
	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err != nil {
			t.Fatalf("first deploy: %v", err)
		}
	})
	before, err := runtime.ReadDeployment(project)
	if err != nil {
		t.Fatal(err)
	}
	runRuntimeCapture = func(_ string, _ []string, _ []string) (string, error) {
		return `{"projectName":"p","resources":[]}`, nil
	}
	if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err == nil {
		t.Fatal("redeploy without an ARN unexpectedly succeeded")
	}
	after, err := runtime.ReadDeployment(project)
	if err != nil {
		t.Fatal(err)
	}
	if after.State != before.State || after.RuntimeArn != before.RuntimeArn || after.FactoryAPISecretArn != before.FactoryAPISecretArn || after.Workspace.LogsBucket != before.Workspace.LogsBucket {
		t.Fatalf("failed redeploy changed last good metadata: before=%+v after=%+v", before, after)
	}
}

func writeInitProject(t *testing.T, name, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(name, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(name, "agentcore", "agentcore.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeInit_CreatesCustomConfiguration(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeSeams(t)
	t.Chdir(t.TempDir())
	out, err := rootExec(t, "factory", "init", "myproject")
	if err != nil {
		t.Fatalf("runtime init: %v", err)
	}
	if _, err := os.Stat(filepath.Join("myproject", "agentcore", "agentcore.json")); err != nil {
		t.Fatalf("created project marker: %v", err)
	}
	data, err := os.ReadFile("factory.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"dispatch: agentcore", "dispatch-agentcore-project: ./myproject", "dispatch-agentcore-runtime:", "model:", "workspace:", "store: s3", "logs-bucket: my-factory-logs", "logs-prefix: logs", "context.yaml", "# skills:", "# repos:", "#   - id: documentation", "#   - id: shared-library"} {
		if !strings.Contains(text, want) {
			t.Errorf("factory.yaml missing %q:\n%s", want, text)
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for _, forbidden := range []string{"dispatch-agentcore-harness", "harness.yaml", "memory:", "skills:"} {
			if strings.Contains(line, forbidden) {
				t.Errorf("managed configuration remains in factory.yaml: %q", line)
			}
		}
	}
	workflowData, err := os.ReadFile("workflows.yaml")
	if err != nil {
		t.Fatal(err)
	}
	workflowText := string(workflowData)
	for _, want := range []string{"design-with-context:", "#   context:", "#     - documentation", "#     - shared-library"} {
		if !strings.Contains(workflowText, want) {
			t.Errorf("workflows.yaml missing %q:\n%s", want, workflowText)
		}
	}
	if _, err := os.Stat("context.yaml"); !os.IsNotExist(err) {
		t.Errorf("init created context.yaml implicitly: %v", err)
	}
	if workflows, err := factory.LoadWorkflows("workflows.yaml", "."); err != nil || len(workflows) != 0 {
		t.Errorf("commented workflow examples should remain inert: workflows=%v, err=%v", workflows, err)
	}
	hc, err := factory.LoadFactoryConfig("factory.yaml", "")
	if err != nil {
		t.Fatal(err)
	}
	if hc.Dispatch != "agentcore" || hc.Workspace.StoreName() != "s3" || hc.DispatchAgentcoreProject != "./myproject" || hc.State.LogsBucket != "my-factory-logs" || hc.State.LogPrefix() != "logs" {
		t.Errorf("custom scaffold did not parse with hosted log destinations: %+v", hc)
	}
	for _, want := range []string{"Created empty AgentCore project \"myproject\"", "spinloop factory deploy", "spinloop factory status"} {
		if !strings.Contains(out, want) {
			t.Errorf("init output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "agentcore create --name") {
		t.Errorf("init output still asks for manual project creation:\n%s", out)
	}
	if len(*calls) != 1 || strings.Join((*calls)[0].Args, " ") != "create --name myproject --template empty" {
		t.Errorf("init external calls = %v", *calls)
	}
}

func TestRuntimeInit_RefusesExistingConfiguration(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeSeams(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "harness: opencode\n")
	if _, err := rootExec(t, "factory", "init", "myproject"); err == nil || !strings.Contains(err.Error(), "--overwrite") {
		t.Fatalf("existing config refusal = %v", err)
	}
	data, err := os.ReadFile("factory.yaml")
	if err != nil || string(data) != "harness: opencode\n" {
		t.Fatalf("existing config changed: %q, %v", data, err)
	}
	if len(*calls) != 0 {
		t.Errorf("refused init invoked external commands: %v", *calls)
	}
}

func TestRuntimeInit_RefusesExistingProject(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeSeams(t)
	t.Chdir(t.TempDir())
	writeInitProject(t, "myproject", `{"name":"myproject","runtimes":[]}`)
	if _, err := rootExec(t, "factory", "init", "myproject"); err == nil || !strings.Contains(err.Error(), "--overwrite") {
		t.Fatalf("existing project refusal = %v", err)
	}
	if len(*calls) != 0 {
		t.Errorf("refused init invoked external commands: %v", *calls)
	}
}

func TestRuntimeInit_RefusesOverwriteOfNonProjectDirectory(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeSeams(t)
	t.Chdir(t.TempDir())
	if err := os.MkdirAll("myproject", 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join("myproject", "keep.txt"), "keep\n")
	if _, err := rootExec(t, "factory", "init", "myproject", "--overwrite"); err == nil || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Fatalf("non-project overwrite error = %v", err)
	}
	if data, err := os.ReadFile(filepath.Join("myproject", "keep.txt")); err != nil || string(data) != "keep\n" {
		t.Fatalf("non-project directory changed: %q, %v", data, err)
	}
	if len(*calls) != 0 {
		t.Errorf("unsafe overwrite invoked external commands: %v", *calls)
	}
}

func TestRuntimeInit_CreationWithoutMarkerRollsBack(t *testing.T) {
	isolateConfig(t)
	stubRuntimeSeams(t)
	runRuntimeStep = func(string, []string, []byte, []string) error {
		return os.MkdirAll("myproject", 0o755)
	}
	t.Chdir(t.TempDir())
	if _, err := rootExec(t, "factory", "init", "myproject"); err == nil || !strings.Contains(err.Error(), "validating created AgentCore project") {
		t.Fatalf("missing marker error = %v", err)
	}
	for _, name := range []string{factoryConfigName, workflowsConfigName, "myproject"} {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Errorf("%s exists after invalid creation: %v", name, err)
		}
	}
}

func TestRuntimeInit_OverwriteReplacesProjectAndConfiguration(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeSeams(t)
	t.Chdir(t.TempDir())
	writeInitProject(t, "myproject", `{"name":"old","runtimes":[]}`)
	mustWrite(t, "factory.yaml", "old factory\n")
	mustWrite(t, "workflows.yaml", "old workflows\n")
	if _, err := rootExec(t, "factory", "init", "myproject", "--overwrite"); err != nil {
		t.Fatalf("runtime init --overwrite: %v", err)
	}
	factoryData, err := os.ReadFile("factory.yaml")
	if err != nil || !strings.Contains(string(factoryData), "dispatch: agentcore") || !strings.Contains(string(factoryData), "# repos:") {
		t.Fatalf("overwritten factory = %q, %v", factoryData, err)
	}
	workflowData, err := os.ReadFile("workflows.yaml")
	if err != nil || string(workflowData) == "old workflows\n" || !strings.Contains(string(workflowData), "#   context:") {
		t.Fatalf("overwritten workflows = %q, %v", workflowData, err)
	}
	projectData, err := os.ReadFile(filepath.Join("myproject", "agentcore", "agentcore.json"))
	if err != nil || strings.Contains(string(projectData), `"name":"old"`) {
		t.Fatalf("overwritten project = %q, %v", projectData, err)
	}
	if len(*calls) != 1 {
		t.Errorf("overwrite external calls = %v", *calls)
	}
	backups, err := filepath.Glob(".spinloop-init-backup-*")
	if err != nil || len(backups) != 0 {
		t.Errorf("overwrite left backups %v, %v", backups, err)
	}
}

func TestRuntimeInit_Help(t *testing.T) {
	isolateConfig(t)
	out, err := rootExec(t, "factory", "init", "--help")
	if err != nil {
		t.Fatalf("runtime init --help: %v", err)
	}
	for _, want := range []string{"init <project-name>", "--overwrite"} {
		if !strings.Contains(out, want) {
			t.Errorf("init help missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "--force") {
		t.Errorf("init help still advertises --force:\n%s", out)
	}
}

func TestRuntimeInit_RejectsForceFlag(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeSeams(t)
	t.Chdir(t.TempDir())
	if _, err := rootExec(t, "factory", "init", "myproject", "--force"); err == nil || !strings.Contains(err.Error(), "unknown flag") {
		t.Fatalf("old force flag error = %v", err)
	}
	if len(*calls) != 0 {
		t.Errorf("old force flag invoked external commands: %v", *calls)
	}
}

func TestRuntimeInit_RejectsInvalidProjectName(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeSeams(t)
	t.Chdir(t.TempDir())
	if _, err := rootExec(t, "factory", "init", "bad-name"); err == nil || !strings.Contains(err.Error(), "invalid AgentCore project name") {
		t.Fatalf("invalid project name error = %v", err)
	}
	if len(*calls) != 0 {
		t.Errorf("invalid name invoked external commands: %v", *calls)
	}
}

func TestRuntimeInit_CreationFailureLeavesNoConfiguration(t *testing.T) {
	isolateConfig(t)
	stubRuntimeSeams(t)
	runRuntimeStep = func(string, []string, []byte, []string) error { return errors.New("create failed") }
	t.Chdir(t.TempDir())
	if _, err := rootExec(t, "factory", "init", "myproject"); err == nil || !strings.Contains(err.Error(), "creating AgentCore project") {
		t.Fatalf("creation failure error = %v", err)
	}
	for _, name := range []string{factoryConfigName, workflowsConfigName, "myproject"} {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Errorf("%s exists after failed creation: %v", name, err)
		}
	}
}

func TestRuntimeDeploy_MissingProjectSuggestsInit(t *testing.T) {
	isolateConfig(t)
	t.Chdir(t.TempDir())
	if err := runRuntimeDeploy(runtimeDeployFlags{project: "missingproject"}); err == nil || !strings.Contains(err.Error(), "spinloop factory init missingproject") {
		t.Fatalf("missing project hint = %v", err)
	}
	if err := os.MkdirAll("incomplete", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runRuntimeDeploy(runtimeDeployFlags{project: "incomplete"}); err == nil || !strings.Contains(err.Error(), "spinloop factory init incomplete") {
		t.Fatalf("missing project marker hint = %v", err)
	}
	if err := runRuntimeDeploy(runtimeDeployFlags{}); err == nil || !strings.Contains(err.Error(), "--project is required") {
		t.Fatalf("missing project flag error = %v", err)
	}
}

func TestRuntimeCommandIsRemoved(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeSeams(t)
	_, err := rootExec(t, "runtime")
	if err == nil || !strings.Contains(err.Error(), `unknown command "runtime"`) {
		t.Fatalf("removed runtime command error = %v", err)
	}
	if len(*calls) != 0 {
		t.Errorf("removed runtime command invoked deployment: %v", *calls)
	}
}
