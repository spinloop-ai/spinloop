package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/runtime"
)

// recordedCall is one external command or workspace/secret seam invocation.
type recordedCall struct {
	Args []string
	Dir  string
}

// stubRuntimeSeams keeps deploy tests hermetic. The fake add-runtime command
// updates the registry just enough for ConfigureRuntime to reconcile it.
func stubRuntimeSeams(t *testing.T) *[]recordedCall {
	t.Helper()
	var calls []recordedCall
	origStep, origCapture, origNPM := runRuntimeStep, runRuntimeCapture, runRuntimeNPM
	origBucket, origSecret, origFactorySecret := ensureWorkspaceBucket, ensureGatewaySecret, ensureFactoryAPISecret
	t.Cleanup(func() {
		runRuntimeStep, runRuntimeCapture, runRuntimeNPM = origStep, origCapture, origNPM
		ensureWorkspaceBucket, ensureGatewaySecret, ensureFactoryAPISecret = origBucket, origSecret, origFactorySecret
	})
	runRuntimeStep = func(project string, args []string, _ []byte) error {
		calls = append(calls, recordedCall{Args: append([]string(nil), args...), Dir: project})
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
	runRuntimeCapture = func(project string, _ []string) (string, error) {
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
	runRuntimeNPM = func(dir string, args []string) error {
		calls = append(calls, recordedCall{Args: append([]string{"npm"}, args...), Dir: dir})
		return nil
	}
	ensureWorkspaceBucket = func(bucket string, create bool) error {
		calls = append(calls, recordedCall{Args: []string{"workspace-bucket", bucket, fmt.Sprintf("create=%v", create)}})
		return nil
	}
	ensureGatewaySecret = func(_ context.Context, region, name, _ string) (string, error) {
		calls = append(calls, recordedCall{Args: []string{"gateway-secret", name, region}})
		return "arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop-runtime-strands-gateway", nil
	}
	ensureFactoryAPISecret = func(_ context.Context, region, name string) (string, error) {
		calls = append(calls, recordedCall{Args: []string{"factory-api-secret", name, region}})
		return "arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop-runtime-strands-factory-api", nil
	}
	return &calls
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
	}
	for _, want := range []string{"add runtime", "--language typescript", "--platform-version V2", "npm install", "build", "deploy"} {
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

func TestRuntimeDeploy_WorkspaceFailurePrecedesProvisioning(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	writeRuntimeFactory(t, project, "")
	ensureWorkspaceBucket = func(_ string, _ bool) error {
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
	runRuntimeCapture = func(_ string, _ []string) (string, error) {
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
	runRuntimeCapture = func(_ string, _ []string) (string, error) {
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

func TestRuntimeInit_CreatesCustomConfiguration(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeSeams(t)
	t.Chdir(t.TempDir())
	out, err := rootExec(t, "runtime", "init")
	if err != nil {
		t.Fatalf("runtime init: %v", err)
	}
	data, err := os.ReadFile("factory.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"dispatch: agentcore", "dispatch-agentcore-project:", "dispatch-agentcore-runtime:", "model:", "workspace:", "store: s3"} {
		if !strings.Contains(text, want) {
			t.Errorf("factory.yaml missing %q:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{"dispatch-agentcore-harness", "harness.yaml", "memory:", "skills:"} {
		if strings.Contains(text, forbidden) {
			t.Errorf("managed configuration remains in factory.yaml: %q", forbidden)
		}
	}
	hc, err := factory.LoadFactoryConfig("factory.yaml", "")
	if err != nil {
		t.Fatal(err)
	}
	if hc.Dispatch != "agentcore" || hc.Workspace.StoreName() != "s3" {
		t.Errorf("custom scaffold did not parse: %+v", hc)
	}
	for _, want := range []string{"agentcore create --name myproject --template empty", "spinloop runtime deploy", "spinloop runtime status"} {
		if !strings.Contains(out, want) {
			t.Errorf("init output missing %q:\n%s", want, out)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("init invoked external commands: %v", *calls)
	}
}

func TestRuntimeInit_RefusesExistingFactory(t *testing.T) {
	isolateConfig(t)
	stubRuntimeSeams(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "harness: opencode\n")
	if _, err := rootExec(t, "runtime", "init"); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("existing config refusal = %v", err)
	}
	data, err := os.ReadFile("factory.yaml")
	if err != nil || string(data) != "harness: opencode\n" {
		t.Fatalf("existing config changed: %q, %v", data, err)
	}
}

func TestRuntimeGroupDoesNotDeploy(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeSeams(t)
	out, err := rootExec(t, "runtime")
	if err != nil || !strings.Contains(out, "Available Commands") {
		t.Fatalf("bare runtime help = %q, %v", out, err)
	}
	if len(*calls) != 0 {
		t.Errorf("bare runtime deployed something: %v", *calls)
	}
}
