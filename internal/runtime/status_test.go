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
	report, err := ParseStatus(`{"runtimes":[{"name":"strands","type":"runtime","state":"deployed","runtimeArn":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc"}]}`)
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

func TestValidateStatusDeploymentIdentity(t *testing.T) {
	report, err := ParseStatus(customStatusDocument)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateStatusTarget(report, "default", "us-east-1"); err != nil {
		t.Fatal(err)
	}
	if err := ValidateStatusTarget(report, "prod", "us-east-1"); err == nil {
		t.Fatal("a different target was accepted")
	}
	if err := ValidateStatusTarget(report, "default", "eu-west-1"); err == nil {
		t.Fatal("a different region was accepted")
	}
	const raw = "arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc"
	if err := ValidateRuntimeARNRegion(raw, "us-east-1"); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRuntimeARNRegion(raw, "eu-west-1"); err == nil {
		t.Fatal("a cross-region runtime ARN was accepted")
	}
	if err := ValidateRuntimeARNRegion("arn:aws:bedrock-agentcore:us-east-1:123456789012:harness/strands-abc", "us-east-1"); err == nil {
		t.Fatal("a managed harness ARN was accepted")
	}
	for _, raw := range []string{
		"arn:aws:lambda:us-east-1:123456789012:runtime/strands-abc",
		"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc/endpoint/default",
		"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/other-abc",
		"arn:aws:bedrock-agentcore:us-east-1:210987654321:runtime/strands-abc",
	} {
		if err := ValidateRuntimeARNIdentity(raw, "us-east-1", "123456789012", "strands"); err == nil {
			t.Errorf("invalid runtime identity was accepted: %s", raw)
		}
	}
}

func TestValidateRuntimeARNIdentityRequiresIdentityFields(t *testing.T) {
	for _, raw := range []string{
		"arn::bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc",
		"arn:aws:bedrock-agentcore::123456789012:runtime/strands-abc",
		"arn:aws:bedrock-agentcore:us-east-1::runtime/strands-abc",
	} {
		if err := ValidateRuntimeARNIdentity(raw, "", "", ""); err == nil {
			t.Errorf("runtime ARN with an empty identity field was accepted: %s", raw)
		}
	}
}

func TestValidateRuntimeARNIdentityAllowsValidPartitionsAndResourceForms(t *testing.T) {
	for _, raw := range []string{
		"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc",
		"arn:aws:bedrock-agentcore:us-east-1:123456789012:agent/strands-abc",
		"arn:aws-us-gov:bedrock-agentcore:us-gov-west-1:123456789012:runtime/strands-abc",
		"arn:aws-cn:bedrock-agentcore:cn-north-1:123456789012:agent/strands-abc",
	} {
		if err := ValidateRuntimeARNIdentity(raw, "", "", ""); err != nil {
			t.Errorf("valid runtime ARN was rejected: %s: %v", raw, err)
		}
	}
}

func TestValidateRuntimeARNIdentityAcceptsProjectQualifiedRuntime(t *testing.T) {
	for _, raw := range []string{
		"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/myproject_default_strands-abc",
		"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/myproject_prod_strands-abc",
	} {
		if err := ValidateRuntimeARNIdentity(raw, "us-east-1", "123456789012", "strands"); err != nil {
			t.Errorf("qualified runtime ARN was rejected: %s: %v", raw, err)
		}
	}
	for _, raw := range []string{
		"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/myproject_default_other-abc",
		"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/myproject_strands-abc",
		"arn:aws:bedrock-agentcore:us-east-1:123456789012:harness/myproject_default_strands-abc",
		"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/myproject_default_strands-abc/endpoint/default",
	} {
		if err := ValidateRuntimeARNIdentity(raw, "us-east-1", "123456789012", "strands"); err == nil {
			t.Errorf("invalid qualified runtime identity was accepted: %s", raw)
		}
	}
}

func TestFindRuntimeARN_RejectsHarnessAndFindsRuntime(t *testing.T) {
	doc := map[string]any{
		"resources": []any{
			map[string]any{"name": "strands", "arn": "arn:aws:bedrock-agentcore:us-east-1:123456789012:harness/strands-abc"},
			map[string]any{"name": "strands", "runtimeArn": "arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc"},
		},
	}
	if got := FindRuntimeARN(doc, "strands"); !strings.Contains(got, ":runtime/") {
		t.Fatalf("fallback returned %q", got)
	}
	harnessOnly := map[string]any{"resources": []any{map[string]any{"name": "strands", "arn": "arn:aws:bedrock-agentcore:us-east-1:123456789012:harness/strands-abc"}}}
	if got := FindRuntimeARN(harnessOnly, "strands"); got != "" {
		t.Fatalf("a managed harness ARN must not be used: %q", got)
	}
}
