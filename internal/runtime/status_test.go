package runtime

import (
	"strings"
	"testing"
)

const customStatusDocument = `{
  "projectName":"myproject",
  "target":"default",
  "region":"us-east-1",
  "resources":[
    {"resourceType":"runtime","name":"strands","deploymentState":"deployed",
     "arn":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc",
     "children":[{"resourceType":"runtime-endpoint","name":"default","deploymentState":"deployed",
                  "arn":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc/endpoint/default"}]},
    {"resourceType":"memory","name":"agent-memory","deploymentState":"local-only"}
  ]
}`

func TestParseStatus_CustomRuntime(t *testing.T) {
	report, err := ParseStatus(customStatusDocument)
	if err != nil {
		t.Fatal(err)
	}
	if report.Project != "myproject" || report.Target != "default" || report.Region != "us-east-1" {
		t.Errorf("project target = %+v", report)
	}
	runtime, ok := report.Runtime("strands")
	if !ok || !runtime.Deployed() || runtime.Type != "runtime" {
		t.Fatalf("custom runtime not found: %+v, %v", runtime, ok)
	}
	if !strings.Contains(runtime.Arn, ":runtime/") {
		t.Errorf("runtime ARN = %q", runtime.Arn)
	}
	if len(report.Resources) != 3 {
		t.Errorf("resources and children should be retained, got %d", len(report.Resources))
	}
}

func TestParseStatus_AcceptsRuntimesAndRuntimeArn(t *testing.T) {
	report, err := ParseStatus(`{"runtimes":[{"name":"strands","type":"runtime","state":"deployed","runtimeArn":"arn:aws:bedrock-agentcore:us-east-1:1:runtime/strands-abc"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	resource, ok := report.Runtime("strands")
	if !ok || resource.Arn == "" || resource.State != DeployedState {
		t.Fatalf("alternate status shape was not read: %+v, %v", resource, ok)
	}
}

func TestParseStatus_EmptyAndInvalid(t *testing.T) {
	report, err := ParseStatus(`{"projectName":"p"}`)
	if err != nil || len(report.Resources) != 0 {
		t.Fatalf("empty status = %+v, %v", report, err)
	}
	if _, err := ParseStatus("not json"); err == nil {
		t.Fatal("invalid JSON should fail")
	}
}

func TestFindRuntimeARN_RejectsHarnessAndFindsRuntime(t *testing.T) {
	doc := map[string]any{
		"resources": []any{
			map[string]any{"name": "strands", "arn": "arn:aws:bedrock-agentcore:us-east-1:1:harness/strands-abc"},
			map[string]any{"name": "strands", "runtimeArn": "arn:aws:bedrock-agentcore:us-east-1:1:runtime/strands-abc"},
		},
	}
	if got := FindRuntimeARN(doc, "strands"); !strings.Contains(got, ":runtime/") {
		t.Fatalf("fallback returned %q", got)
	}
	harnessOnly := map[string]any{"resources": []any{map[string]any{"name": "strands", "arn": "arn:aws:bedrock-agentcore:us-east-1:1:harness/strands-abc"}}}
	if got := FindRuntimeARN(harnessOnly, "strands"); got != "" {
		t.Fatalf("a managed harness ARN must not be used: %q", got)
	}
}
