package runtime

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestS3KeyAndPrefixValidationIsCanonical(t *testing.T) {
	for _, key := range []string{".", "..", "./item", "../item", "a/./b", "a/../b", "/a", "a//b", "a/%2e%2e/b", "a/%2e%2e%2fb", `a\\b`} {
		if err := ValidateS3Key(key); err == nil {
			t.Errorf("unsafe S3 key %q was accepted", key)
		}
	}
	for _, key := range []string{"workspaces/items/a.tar.gz", "attempts/a/transcript.json"} {
		if err := ValidateS3Key(key); err != nil {
			t.Errorf("safe S3 key %q was rejected: %v", key, err)
		}
	}
	prefix, err := NormalizeS3Prefix("/team/workspaces/", DefaultWorkspacePrefix)
	if err != nil || prefix != "team/workspaces" {
		t.Fatalf("normalized prefix = %q, %v", prefix, err)
	}
	key, err := JoinS3Key("/team/workspaces/", "items/a.tar.gz")
	if err != nil || key != "team/workspaces/items/a.tar.gz" {
		t.Fatalf("joined key = %q, %v", key, err)
	}
	config, err := NormalizeWorkspaceConfig(WorkspaceConfig{Bucket: "bucket", Prefix: "/workspaces/", LogsPrefix: "/logs/"})
	if err != nil || config.Prefix != "workspaces" || config.LogsBucket != "bucket" || config.LogsPrefix != "logs" {
		t.Fatalf("normalized workspace = %+v, %v", config, err)
	}
	if _, err := NormalizeWorkspaceConfig(WorkspaceConfig{Bucket: "bucket", Prefix: "../escape"}); err == nil {
		t.Fatal("dot-segment workspace prefix was accepted")
	}
}

func TestRuntimePolicyUsesSelectedPartitionAndCanonicalPrefixes(t *testing.T) {
	opts := testRuntimeOptions(t.TempDir())
	opts.Region = "us-gov-west-1"
	opts.GatewaySecretArn = "arn:aws-us-gov:secretsmanager:us-gov-west-1:123456789012:secret:spinloop/runtime/strands/gateway-abc123"
	opts.FactoryAPISecretArn = "arn:aws-us-gov:secretsmanager:us-gov-west-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123"
	opts.Workspace.Prefix = "/team/workspaces/"
	opts.Workspace.LogsPrefix = "/audit/logs/"
	data, err := json.Marshal(RuntimePolicy(opts))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"arn:aws-us-gov:s3:::workspaces/team/workspaces/*", "arn:aws-us-gov:s3:::logs/audit/logs/*"} {
		if !strings.Contains(text, want) {
			t.Errorf("policy missing %q: %s", want, text)
		}
	}
	if strings.Contains(text, "arn:aws:s3") {
		t.Fatalf("policy used the wrong partition: %s", text)
	}
}

func TestRuntimePolicyHeadObjectAndNormalizedListConditions(t *testing.T) {
	opts := testRuntimeOptions(t.TempDir())
	opts.Workspace.Prefix = "/team/workspaces/"
	opts.Workspace.LogsPrefix = "/audit/logs/"
	data, err := json.Marshal(RuntimePolicy(opts))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Statement []struct {
			Sid       string                         `json:"Sid"`
			Action    []string                       `json:"Action"`
			Resource  []string                       `json:"Resource"`
			Condition map[string]map[string][]string `json:"Condition"`
		} `json:"Statement"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	var getObject, workspaceList, logsList bool
	for _, statement := range document.Statement {
		switch statement.Sid {
		case "SpinloopWorkspaceObjects":
			for _, action := range statement.Action {
				if action == "s3:GetObject" && len(statement.Resource) == 1 && statement.Resource[0] == "arn:aws:s3:::workspaces/team/workspaces/*" {
					getObject = true
				}
			}
		case "SpinloopWorkspaceList":
			workspaceList = len(statement.Condition["StringLike"]["s3:prefix"]) == 1 && statement.Condition["StringLike"]["s3:prefix"][0] == "team/workspaces/*"
		case "SpinloopLogsList":
			logsList = len(statement.Condition["StringLike"]["s3:prefix"]) == 1 && statement.Condition["StringLike"]["s3:prefix"][0] == "audit/logs/*"
		}
	}
	if !getObject || !workspaceList || !logsList {
		t.Fatalf("HeadObject/ListBucket policy mismatch: getObject=%v workspaceList=%v logsList=%v\n%s", getObject, workspaceList, logsList, data)
	}
}

func TestRuntimePolicyFailsClosedForInvalidDestination(t *testing.T) {
	opts := testRuntimeOptions(t.TempDir())
	opts.Workspace.Prefix = "../escape"
	policy := RuntimePolicy(opts)
	if len(policy.Statement) != 0 {
		t.Fatalf("invalid destination produced permissions: %+v", policy.Statement)
	}
}

func TestRecordedIdentityValidationRejectsInvalidARNs(t *testing.T) {
	for _, raw := range []string{
		"arn:aws:bedrock-agentcore:us-east-1:1:runtime/strands-abc",
		"arn:aws-iso:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc",
		"arn:aws:bedrock-agentcore:us-gov-west-1:123456789012:runtime/strands-abc",
		"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-..",
	} {
		if err := ValidateRuntimeARNIdentity(raw, "", "", "strands"); err == nil {
			t.Errorf("invalid runtime ARN %q was accepted", raw)
		}
	}
	deployment := NewDeployment(testRuntimeOptions(t.TempDir()), DeployedState)
	deployment.RuntimeArn = "arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc"
	deployment.Target = "default"
	deployment.Account = "123456789012"
	if err := ValidateDeploymentIdentity(deployment); err != nil {
		t.Fatalf("valid deployment identity rejected: %v", err)
	}
	deployment.FactoryAPISecretArn = "arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api"
	if err := ValidateDeploymentIdentity(deployment); err == nil {
		t.Fatal("bare deterministic secret resource was accepted")
	}
}
