package runtime

import (
	"os"
	"path/filepath"
	"testing"
)

// The document `agentcore status --json` answers with: the names it was read
// against, and one record per resource the project declares — the harness
// deployed, a memory the stack never published, and a runtime carrying a
// child endpoint the reader has no use for.
const statusDocument = `{
  "projectName": "myproject",
  "target": "default",
  "region": "us-east-1",
  "resources": [
    {"resourceType": "runtime", "name": "agent", "deploymentState": "deployed",
     "arn": "arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/agent-abc",
     "children": [{"resourceType": "runtime-endpoint", "name": "default",
                   "deploymentState": "deployed",
                   "arn": "arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/agent-abc/endpoint/default"}]},
    {"resourceType": "harness", "name": "strands", "deploymentState": "deployed",
     "arn": "arn:aws:bedrock-agentcore:us-east-1:123456789012:harness/myproject-default-strands"},
    {"resourceType": "memory", "name": "agent-memory", "deploymentState": "local-only"}
  ]
}`

func TestParseStatus_ReadsTheProjectAndItsHarness(t *testing.T) {
	report, err := ParseStatus(statusDocument)
	if err != nil {
		t.Fatal(err)
	}
	if report.Project != "myproject" || report.Target != "default" || report.Region != "us-east-1" {
		t.Errorf("the names it was read against: %+v", report)
	}
	harness, ok := report.Resource("strands")
	if !ok {
		t.Fatal("the harness the project carries should be found by name")
	}
	if !harness.Deployed() || harness.Type != "harness" {
		t.Errorf("the deployed harness: %+v", harness)
	}
	if harness.Arn == "" {
		t.Error("a deployed resource should carry the ARN the stack published")
	}
	if len(report.Resources) != 3 {
		t.Errorf("every resource the project declares should be listed, got %d", len(report.Resources))
	}
}

// A resource the project carries without a deployment is not deployed: that
// distinction is the answer the status command exists to give.
func TestParseStatus_DistinguishesTheUndeployed(t *testing.T) {
	report, err := ParseStatus(statusDocument)
	if err != nil {
		t.Fatal(err)
	}
	memory, ok := report.Resource("agent-memory")
	if !ok {
		t.Fatal("a local-only resource is still a resource the project carries")
	}
	if memory.Deployed() || memory.State != LocalState {
		t.Errorf("a resource the stack never published is not deployed: %+v", memory)
	}
	if _, ok := report.Resource("nope"); ok {
		t.Error("a resource the project does not carry is not found")
	}
}

// A document that names no resources is a project with nothing deployed — not
// a failure. An answer that is not the document at all is.
func TestParseStatus_EmptyAndUnparsable(t *testing.T) {
	report, err := ParseStatus(`{"projectName":"myproject","target":"default","region":"us-east-1"}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Resources) != 0 {
		t.Errorf("a project with no resources should read as none, got %+v", report.Resources)
	}
	if _, err := ParseStatus("not the document"); err == nil {
		t.Error("an answer that is not JSON should fail")
	}
}

// stageScaffold writes app/<name>/harness.yaml under a project directory and
// returns the project.
func stageScaffold(t *testing.T, body string) string {
	t.Helper()
	project := t.TempDir()
	dir := filepath.Join(project, "app", "strands")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "harness.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return project
}

// The scaffold the deploy wrote is what the status command reads: the model
// without the proxy prefix the CLI puts on it, the gateway it carries, the
// credential provider's ARN, and the limits.
func TestReadScaffold_ReadsWhatTheDeployWrote(t *testing.T) {
	body, err := HarnessYAML(AddHarnessOptions{
		Name:           "strands",
		Model:          "qwen3.6-27b",
		GatewayURL:     "https://gw.lambda-url.us-east-1.on.aws/v1",
		CredentialArn:  "arn:aws:bedrock-agentcore:us-east-1:1:token-vault/default/apikeycredentialprovider/strands-gateway",
		Skills:         `[{"type":"awsSkills","name":"docx"}]`,
		MaxIterations:  25,
		MaxTokens:      4096,
		TimeoutSeconds: 600,
	})
	if err != nil {
		t.Fatal(err)
	}
	project := stageScaffold(t, body)

	scaffold, ok := ReadScaffold(project, "strands")
	if !ok {
		t.Fatal("the scaffold the deploy wrote should read back")
	}
	if scaffold.Model != "qwen3.6-27b" {
		t.Errorf("the proxy prefix belongs to the CLI's scaffold, not the operator's model: %q", scaffold.Model)
	}
	if scaffold.APIBase != "https://gw.lambda-url.us-east-1.on.aws/v1" {
		t.Errorf("apiBase = %q", scaffold.APIBase)
	}
	if scaffold.CredentialArn == "" {
		t.Error("the credential provider's ARN is a resource address and reads back")
	}
	if scaffold.Memory != "on" {
		t.Errorf("the managed memory is on: %q", scaffold.Memory)
	}
	if scaffold.MaxIterations != 25 || scaffold.MaxTokens != 4096 || scaffold.TimeoutSeconds != 600 {
		t.Errorf("the limits: %+v", scaffold)
	}
	if scaffold.Skills != 1 {
		t.Errorf("skills = %d, want 1", scaffold.Skills)
	}
}

func TestReadScaffold_MemoryOff(t *testing.T) {
	body, err := HarnessYAML(AddHarnessOptions{Name: "strands", Model: "m", Memory: "off"})
	if err != nil {
		t.Fatal(err)
	}
	scaffold, ok := ReadScaffold(stageScaffold(t, body), "strands")
	if !ok {
		t.Fatal("the scaffold should read back")
	}
	if scaffold.Memory != "off" {
		t.Errorf("a disabled memory is off, got %q", scaffold.Memory)
	}
	if scaffold.MaxIterations != 0 || scaffold.Skills != 0 {
		t.Errorf("limits and skills the deploy left out read as none: %+v", scaffold)
	}
}

// A harness spinloop did not deploy has no scaffold of the shape the deploy
// writes: the read says so, and the caller omits the lines it cannot name.
func TestReadScaffold_NoScaffold(t *testing.T) {
	if _, ok := ReadScaffold(t.TempDir(), "strands"); ok {
		t.Error("a project with no scaffold should read as none")
	}
	if _, ok := ReadScaffold(stageScaffold(t, "model: [unterminated\n"), "strands"); ok {
		t.Error("a scaffold that does not parse should read as none")
	}
	// A hand-written scaffold of the right shape but with none of the
	// gateway's plumbing reads back as the empty scaffold it is.
	scaffold, ok := ReadScaffold(stageScaffold(t, "name: strands\ntools: []\n"), "strands")
	if !ok {
		t.Fatal("a scaffold that parses reads back, even with nothing in it")
	}
	if scaffold.Model != "" || scaffold.APIBase != "" || scaffold.Memory != "" {
		t.Errorf("nothing behind a line should read as nothing: %+v", scaffold)
	}
}
