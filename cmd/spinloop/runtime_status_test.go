package main

import (
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/runtime"
)

func statusDocument(state string) string {
	arn := ""
	if state == "deployed" {
		arn = `,"arn":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc"`
	}
	return `{"projectName":"myproject","target":"default","region":"us-east-1","resources":[` +
		`{"resourceType":"runtime","name":"strands","deploymentState":"` + state + `"` + arn + `},` +
		`{"resourceType":"memory","name":"agent-memory","deploymentState":"local-only"}]}`
}

func TestStatusDocumentIsValid(t *testing.T) {
	for _, state := range []string{"deployed", "local-only"} {
		if !json.Valid([]byte(statusDocument(state))) {
			t.Errorf("invalid %s status fixture", state)
		}
	}
}

func statusProject(t *testing.T) string {
	t.Helper()
	project := runtimeProject(t)
	deployment := runtime.Deployment{
		Version: 1, Project: project, Runtime: "strands", State: runtime.DeployedState,
		RuntimeArn: "arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc",
		Region:     "us-east-1", Target: "default", Model: "qwen3.6-27b",
		Endpoint:      "https://gw.lambda-url.us-east-1.on.aws/v1",
		FactoryAPIURL: "https://factory.example",
		Workspace:     runtime.WorkspaceConfig{Bucket: "ws-bucket", Prefix: "workspaces", LogsBucket: "logs-bucket", LogsPrefix: "logs"},
		MaxIterations: 25, MaxTokens: 4096, TimeoutSeconds: 600,
	}
	if err := runtime.WriteDeployment(project, deployment); err != nil {
		t.Fatal(err)
	}
	return project
}

func stubRuntimeStatusRead(t *testing.T, doc string, err error) *[]string {
	t.Helper()
	var calls []string
	orig := runRuntimeCapture
	t.Cleanup(func() { runRuntimeCapture = orig })
	runRuntimeCapture = func(_ string, args []string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		return doc, err
	}
	return &calls
}

func execStatus(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var out string
	var err error
	stderr := captureStderr(t, func() {
		out, err = rootExec(t, append([]string{"runtime", "status"}, args...)...)
	})
	return out, stderr, err
}

func TestRuntimeStatus_DeployedCustomRuntime(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeStatusRead(t, statusDocument("deployed"), nil)
	project := statusProject(t)
	out, _, err := execStatus(t, "--project", project, "--name", "strands")
	if err != nil {
		t.Fatalf("runtime status: %v", err)
	}
	if len(*calls) != 1 || (*calls)[0] != "status --json" {
		t.Errorf("status calls = %v", *calls)
	}
	for _, want := range []string{
		"project:     " + project, "runtime:     strands", "target:      default",
		"region:      us-east-1", "state:       deployed",
		"arn:         arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc",
		"model:       qwen3.6-27b", "endpoint:    https://gw.lambda-url.us-east-1.on.aws/v1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status missing %q:\n%s", want, out)
		}
	}
	for _, forbidden := range []string{"harness:", "memory:", "credential:", "token-vault"} {
		if strings.Contains(out, forbidden) {
			t.Errorf("managed or secret output %q remains:\n%s", forbidden, out)
		}
	}
}

func TestRuntimeStatus_ResolvesCustomFactoryFields(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, statusDocument("deployed"), nil)
	project := statusProject(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "dispatch: agentcore\ndispatch-agentcore-project: "+project+"\ndispatch-agentcore-runtime: strands\nmodel: qwen3.6-27b\n")
	out, _, err := execStatus(t)
	if err != nil {
		t.Fatalf("runtime status: %v", err)
	}
	for _, want := range []string{"project:     " + project, "runtime:     strands", "state:       deployed"} {
		if !strings.Contains(out, want) {
			t.Errorf("status missing %q:\n%s", want, out)
		}
	}
}

func TestRuntimeStatus_MissingNamesUseCustomFields(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, statusDocument("deployed"), nil)
	t.Chdir(t.TempDir())
	_, _, err := execStatus(t)
	if err == nil || !strings.Contains(err.Error(), "dispatch-agentcore-project") {
		t.Fatalf("missing project error = %v", err)
	}
	project := statusProject(t)
	_, _, err = execStatus(t, "--project", project)
	if err == nil || !strings.Contains(err.Error(), "dispatch-agentcore-runtime") {
		t.Fatalf("missing runtime error = %v", err)
	}
}

func TestRuntimeStatus_UnreadableLiveKeepsLocalFacts(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, "", errors.New("no credentials"))
	project := statusProject(t)
	out, stderr, err := execStatus(t, "--project", project, "--name", "strands")
	if err != nil {
		t.Fatalf("offline status should degrade, not fail: %v", err)
	}
	if !strings.Contains(stderr, "the deployment state was not read") {
		t.Errorf("missing live-read note:\n%s", stderr)
	}
	for _, want := range []string{"runtime:     strands", "state:       deployed", ":runtime/strands-abc", "model:       qwen3.6-27b", "endpoint:    https://gw.lambda-url.us-east-1.on.aws/v1"} {
		if !strings.Contains(out, want) {
			t.Errorf("local facts missing %q:\n%s", want, out)
		}
	}
}

func TestRuntimeStatus_MissingRuntimeFailsNamingDeploy(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, `{"projectName":"p","resources":[]}`, nil)
	project := runtimeProject(t)
	_, _, err := execStatus(t, "--project", project, "--name", "strands")
	if err == nil || !strings.Contains(err.Error(), "spinloop runtime deploy") {
		t.Fatalf("missing runtime error = %v", err)
	}
}

func TestRuntimeStatus_LocalOnlyNamesDeploy(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, statusDocument("local-only"), nil)
	project := statusProject(t)
	out, stderr, err := execStatus(t, "--project", project, "--name", "strands")
	if err != nil {
		t.Fatalf("local-only status: %v", err)
	}
	if !strings.Contains(out, "state:       local-only (not deployed)") || !strings.Contains(stderr, "spinloop runtime deploy") {
		t.Errorf("local-only diagnostics = %q / %q", out, stderr)
	}
	if strings.Contains(out, "arn:") {
		t.Errorf("an undeployed runtime should not print an ARN:\n%s", out)
	}
}

func TestRuntimeStatus_CliAbsentStillPrintsMetadata(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, "", exec.ErrNotFound)
	project := statusProject(t)
	out, stderr, err := execStatus(t, "--project", project, "--name", "strands")
	if err != nil {
		t.Fatalf("missing CLI should degrade: %v", err)
	}
	if !strings.Contains(stderr, "agentcore not found") || !strings.Contains(out, "state:       deployed") {
		t.Errorf("missing CLI diagnostics = %q / %q", out, stderr)
	}
}

func TestRuntimeStatus_VerboseAddsNonSecretDetails(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, statusDocument("deployed"), nil)
	project := statusProject(t)
	out, _, err := execStatus(t, "--project", project, "--name", "strands", "--verbose")
	if err != nil {
		t.Fatalf("verbose status: %v", err)
	}
	for _, want := range []string{"max iterations: 25", "max tokens:  4096", "timeout:     600 s", "workspace:   s3://ws-bucket/workspaces/", "logs:        s3://logs-bucket/logs/", "factory API: https://factory.example", "runtime        strands"} {
		if !strings.Contains(out, want) {
			t.Errorf("verbose output missing %q:\n%s", want, out)
		}
	}
	for _, forbidden := range []string{"the-gateway-token", "credential:", "apiKey"} {
		if strings.Contains(out, forbidden) {
			t.Errorf("verbose output contains %q:\n%s", forbidden, out)
		}
	}
}

func TestRuntimeStatusHelpAndCompletion(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, statusDocument("deployed"), nil)
	out, err := rootExec(t, "runtime", "--help")
	if err != nil {
		t.Fatalf("runtime help: %v", err)
	}
	for _, want := range []string{"init", "deploy", "status"} {
		if !strings.Contains(out, want) {
			t.Errorf("help missing %q", want)
		}
	}
	candidates, _ := complete(t, "runtime", "")
	if !hasAll(candidates, "init", "deploy", "status") {
		t.Errorf("completion = %v", candidates)
	}
}
