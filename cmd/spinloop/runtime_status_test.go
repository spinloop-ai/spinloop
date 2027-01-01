package main

import (
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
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
	runRuntimeCapture = func(_ string, args []string, _ []string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		return doc, err
	}
	return &calls
}

func execStatus(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	originalHosted := runFactoryHostedStatusFn
	runFactoryHostedStatusFn = func(factoryStatusOptions) error { return nil }
	t.Cleanup(func() { runFactoryHostedStatusFn = originalHosted })
	var out string
	var err error
	stderr := captureStderr(t, func() {
		out, err = rootExec(t, append([]string{"factory", "status"}, args...)...)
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
	if len(*calls) != 1 || (*calls)[0] != "status --target default --region us-east-1 --json" {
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
	_, _, err := execStatus(t, "--name", "strands")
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
	if err == nil || !strings.Contains(err.Error(), "spinloop factory deploy") {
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
	if !strings.Contains(out, "state:       local-only (not deployed)") || !strings.Contains(stderr, "spinloop factory deploy") {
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

func TestRuntimeStatus_PropagatesSelectedTargetAndRegion(t *testing.T) {
	isolateConfig(t)
	project := statusProject(t)
	deployment, err := runtime.ReadDeployment(project)
	if err != nil {
		t.Fatal(err)
	}
	deployment.Target = "prod"
	deployment.Region = "eu-west-1"
	deployment.RuntimeArn = "arn:aws:bedrock-agentcore:eu-west-1:123456789012:runtime/strands-abc"
	if err := runtime.WriteDeployment(project, deployment); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(project, "agentcore", "aws-targets.json"), `[{"name":"prod","region":"eu-west-1","account":"123456789012"}]`)
	calls := stubRuntimeStatusRead(t, `{"projectName":"myproject","target":"prod","region":"eu-west-1","resources":[{"resourceType":"runtime","name":"strands","deploymentState":"deployed","arn":"arn:aws:bedrock-agentcore:eu-west-1:123456789012:runtime/strands-abc"}]}`, nil)
	out, _, err := execStatus(t, "--project", project, "--name", "strands", "--target", "prod", "--region", "eu-west-1")
	if err != nil {
		t.Fatalf("runtime status: %v", err)
	}
	if len(*calls) != 1 || (*calls)[0] != "status --target prod --region eu-west-1 --json" {
		t.Errorf("status calls = %v", *calls)
	}
	for _, want := range []string{"target:      prod", "region:      eu-west-1", "arn:         arn:aws:bedrock-agentcore:eu-west-1:123456789012:runtime/strands-abc"} {
		if !strings.Contains(out, want) {
			t.Errorf("status missing %q:\n%s", want, out)
		}
	}
}

func TestRuntimeStatus_RejectsMismatchedLiveIdentity(t *testing.T) {
	for _, test := range []struct {
		name string
		doc  string
		want string
	}{
		{
			name: "target and region",
			doc:  `{"projectName":"myproject","target":"prod","region":"eu-west-1","resources":[{"resourceType":"runtime","name":"strands","deploymentState":"deployed","arn":"arn:aws:bedrock-agentcore:eu-west-1:123456789012:runtime/strands-abc"}]}`,
			want: "does not match the recorded runtime",
		},
		{
			name: "runtime ARN",
			doc:  strings.Replace(statusDocument("deployed"), "runtime/strands-abc", "runtime/strands-other", 1),
			want: "is not the recorded ARN",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			isolateConfig(t)
			project := statusProject(t)
			stubRuntimeStatusRead(t, test.doc, nil)
			_, _, err := execStatus(t, "--project", project, "--name", "strands")
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("status error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestRuntimeStatus_ResolvesSoleTargetWithoutMetadata(t *testing.T) {
	isolateConfig(t)
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	project := runtimeProject(t)
	mustWrite(t, filepath.Join(project, "agentcore", "aws-targets.json"), `[{"name":"prod","region":"eu-west-1","account":"123456789012"}]`)
	calls := stubRuntimeStatusRead(t, `{"projectName":"myproject","target":"prod","region":"eu-west-1","resources":[{"resourceType":"runtime","name":"strands","deploymentState":"deployed","arn":"arn:aws:bedrock-agentcore:eu-west-1:123456789012:runtime/strands-abc"}]}`, nil)
	out, _, err := execStatus(t, "--project", project, "--name", "strands")
	if err != nil {
		t.Fatalf("runtime status: %v", err)
	}
	if len(*calls) != 1 || (*calls)[0] != "status --target prod --region eu-west-1 --json" {
		t.Errorf("status calls = %v", *calls)
	}
	if !strings.Contains(out, "target:      prod") || !strings.Contains(out, "region:      eu-west-1") {
		t.Errorf("status did not use the sole target:\n%s", out)
	}
}

func TestRuntimeStatus_RejectsRecordedRuntimeMismatch(t *testing.T) {
	isolateConfig(t)
	project := statusProject(t)
	stubRuntimeStatusRead(t, statusDocument("deployed"), nil)
	_, _, err := execStatus(t, "--project", project, "--name", "other")
	if err == nil || !strings.Contains(err.Error(), "recorded custom runtime") {
		t.Fatalf("runtime mismatch error = %v", err)
	}
}

func TestRuntimeStatus_RejectsDeployedResourceWithoutARN(t *testing.T) {
	isolateConfig(t)
	project := statusProject(t)
	stubRuntimeStatusRead(t, `{"projectName":"myproject","target":"default","region":"us-east-1","resources":[{"resourceType":"runtime","name":"strands","deploymentState":"deployed"}]}`, nil)
	_, _, err := execStatus(t, "--project", project, "--name", "strands")
	if err == nil || !strings.Contains(err.Error(), "has no ARN") {
		t.Fatalf("missing live ARN error = %v", err)
	}
}

func TestRuntimeStatus_LiveReplyWithoutRequestedRuntimeFailsWithLocalRecord(t *testing.T) {
	for _, test := range []struct {
		name string
		doc  string
	}{
		{
			name: "absent",
			doc:  `{"projectName":"myproject","target":"default","region":"us-east-1","resources":[]}`,
		},
		{
			name: "different runtime",
			doc:  `{"projectName":"myproject","target":"default","region":"us-east-1","resources":[{"resourceType":"runtime","name":"other","deploymentState":"deployed","arn":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/other-abc"}]}`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			isolateConfig(t)
			project := statusProject(t)
			stubRuntimeStatusRead(t, test.doc, nil)
			_, _, err := execStatus(t, "--project", project, "--name", "strands")
			if err == nil || !strings.Contains(err.Error(), "does not name requested runtime") || !strings.Contains(err.Error(), "spinloop factory deploy") {
				t.Fatalf("missing live runtime error = %v", err)
			}
		})
	}
}

func TestRuntimeStatus_RejectsInvalidRecordedIdentityBeforeLiveRead(t *testing.T) {
	isolateConfig(t)
	project := statusProject(t)
	deployment, err := runtime.ReadDeployment(project)
	if err != nil {
		t.Fatal(err)
	}
	deployment.Account = "999999999999"
	if err := runtime.WriteDeployment(project, deployment); err != nil {
		t.Fatal(err)
	}
	calls := stubRuntimeStatusRead(t, statusDocument("deployed"), nil)
	_, _, err = execStatus(t, "--project", project, "--name", "strands")
	if err == nil || !strings.Contains(err.Error(), "recorded custom runtime deployment is invalid") {
		t.Fatalf("invalid recorded identity error = %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("live status was read before recorded identity validation: %v", *calls)
	}
}

func TestRuntimeStatus_RejectsTargetAccountMismatchBeforeLiveRead(t *testing.T) {
	isolateConfig(t)
	project := statusProject(t)
	mustWrite(t, filepath.Join(project, "agentcore", "aws-targets.json"), `[{"name":"default","region":"us-east-1","account":"999999999999"}]`)
	calls := stubRuntimeStatusRead(t, statusDocument("deployed"), nil)
	_, _, err := execStatus(t, "--project", project, "--name", "strands")
	if err == nil || !strings.Contains(err.Error(), "account") {
		t.Fatalf("target account mismatch error = %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("live status was read after target account mismatch: %v", *calls)
	}
}

func TestRuntimeStatus_RejectsLiveAccountMismatch(t *testing.T) {
	isolateConfig(t)
	project := statusProject(t)
	doc := strings.Replace(statusDocument("deployed"), "123456789012", "999999999999", 1)
	stubRuntimeStatusRead(t, doc, nil)
	_, _, err := execStatus(t, "--project", project, "--name", "strands")
	if err == nil || !strings.Contains(err.Error(), "account") {
		t.Fatalf("live account mismatch error = %v", err)
	}
}

func TestRuntimeStatusHelpAndCompletion(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, statusDocument("deployed"), nil)
	out, err := rootExec(t, "factory", "--help")
	if err != nil {
		t.Fatalf("factory help: %v", err)
	}
	for _, want := range []string{"init", "bootstrap", "deploy", "status", "destroy"} {
		if !strings.Contains(out, want) {
			t.Errorf("help missing %q", want)
		}
	}
	candidates, _ := complete(t, "factory", "")
	if !hasAll(candidates, "init", "bootstrap", "deploy", "status", "destroy") {
		t.Errorf("completion = %v", candidates)
	}
}
