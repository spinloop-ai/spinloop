package factory

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockagentcore"
)

type recordingAgentcoreInvokeClient struct {
	input       *bedrockagentcore.InvokeAgentRuntimeInput
	sawDeadline bool
	calls       int
}

func (c *recordingAgentcoreInvokeClient) InvokeAgentRuntime(ctx context.Context, input *bedrockagentcore.InvokeAgentRuntimeInput, _ ...func(*bedrockagentcore.Options)) (*bedrockagentcore.InvokeAgentRuntimeOutput, error) {
	c.calls++
	c.input = input
	_, c.sawDeadline = ctx.Deadline()
	return &bedrockagentcore.InvokeAgentRuntimeOutput{StatusCode: aws.Int32(202)}, nil
}

func TestAgentcoreInvokeUsesTargetAndBoundedContext(t *testing.T) {
	for _, test := range []struct {
		target string
		want   string
	}{
		{target: "prod", want: "prod"},
		{target: "default", want: "DEFAULT"},
		{target: "", want: "DEFAULT"},
	} {
		client := &recordingAgentcoreInvokeClient{}
		_, err := invokeAgentcoreRuntimeWithClient(context.Background(), agentcoreRuntimeInvocation{
			arn: "arn", region: "us-east-1", target: test.target, sessionID: "session",
		}, client)
		if err != nil {
			t.Fatalf("target %q: %v", test.target, err)
		}
		if got := aws.ToString(client.input.Qualifier); got != test.want {
			t.Fatalf("target %q produced qualifier %q, want %q", test.target, got, test.want)
		}
		if !client.sawDeadline {
			t.Fatalf("target %q invoke had no deadline", test.target)
		}
	}
	client := &recordingAgentcoreInvokeClient{}
	if _, err := invokeAgentcoreRuntimeWithClient(context.Background(), agentcoreRuntimeInvocation{target: "../bad"}, client); err == nil {
		t.Fatal("an unsafe target was accepted")
	}
	if client.calls != 0 {
		t.Fatal("an unsafe target reached the AgentCore client")
	}
}

type recordingAgentcoreStopClient struct {
	input       *bedrockagentcore.StopRuntimeSessionInput
	sawDeadline bool
}

func (c *recordingAgentcoreStopClient) StopRuntimeSession(ctx context.Context, input *bedrockagentcore.StopRuntimeSessionInput, _ ...func(*bedrockagentcore.Options)) (*bedrockagentcore.StopRuntimeSessionOutput, error) {
	c.input = input
	_, c.sawDeadline = ctx.Deadline()
	return &bedrockagentcore.StopRuntimeSessionOutput{StatusCode: aws.Int32(200), RuntimeSessionId: input.RuntimeSessionId}, nil
}

func TestAgentcoreStopUsesTargetAndBoundedContext(t *testing.T) {
	client := &recordingAgentcoreStopClient{}
	err := stopAgentcoreRuntimeSessionWithClient(context.Background(), agentcoreRuntimeStopInvocation{
		arn: "arn", region: "us-east-1", target: "prod", sessionID: "session", clientToken: "stop-token",
	}, client)
	if err != nil {
		t.Fatal(err)
	}
	if got := aws.ToString(client.input.Qualifier); got != "prod" || !client.sawDeadline {
		t.Fatalf("stop qualifier/deadline = %q/%v", aws.ToString(client.input.Qualifier), client.sawDeadline)
	}
}

func testRecordedAgentcoreDeployment() agentcoreDeploymentMetadata {
	return agentcoreDeploymentMetadata{
		ScaffoldContractVersion: contextBundleContractVersion,
		Runtime:                 "strands", RuntimeARN: "arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc",
		Region: "us-east-1", Account: "123456789012", Target: "prod", State: "deployed",
		FactoryAPIURL:       "https://factory.test",
		FactoryAPISecretArn: "arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123",
	}
}

func TestAgentcorePayloadBindsRecordedDeploymentAndRejectsStaleAttempt(t *testing.T) {
	launcher, _ := testCustomAgentcoreLauncher(t)
	deployment := testRecordedAgentcoreDeployment()
	launcher.deployment = &deployment
	launcher.factoryAPIURL = deployment.FactoryAPIURL
	attempt := Attempt{AttemptRecord: AttemptRecord{
		AttemptID: "att_a", ClaimID: "claim_a", SessionID: "ses_a",
		FactoryAPIURL: deployment.FactoryAPIURL, CredentialRef: deployment.FactoryAPISecretArn,
		CredentialHash: "stored-hash", CredentialVersion: "version-1",
	}}
	data, err := launcher.runtimePayload(Item{ID: "a", Prompt: "do"}, attempt)
	if err != nil {
		t.Fatal(err)
	}
	var input agentcoreRuntimeInput
	if err := json.Unmarshal(data, &input); err != nil {
		t.Fatal(err)
	}
	if input.FactoryAPIURL != deployment.FactoryAPIURL || input.FactoryAPISecretArn != deployment.FactoryAPISecretArn || input.FactoryAPISecretVersion != "version-1" {
		t.Fatalf("payload did not use recorded deployment and pinned version: %+v", input)
	}

	stale := attempt
	stale.FactoryAPIURL = "https://stale.test"
	if _, err := launcher.runtimePayload(Item{ID: "a"}, stale); err == nil || !strings.Contains(err.Error(), "recorded deployment") {
		t.Fatalf("stale attempt URL was not refused: %v", err)
	}
	stale = attempt
	stale.CredentialRef = "arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-other"
	if _, err := launcher.runtimePayload(Item{ID: "a"}, stale); err == nil || !strings.Contains(err.Error(), "credential reference") {
		t.Fatalf("stale credential reference was not refused: %v", err)
	}
}

func TestAgentcorePayloadRefusesFallbackWithoutScaffoldContract(t *testing.T) {
	launcher, _ := testCustomAgentcoreLauncher(t)
	launcher.contractVersion = 0
	attempt := Attempt{AttemptRecord: AttemptRecord{
		AttemptID: "att_a", ClaimID: "claim_a", FactoryAPIURL: "http://factory.test", CredentialRef: "memory://attempt",
	}}
	if _, err := launcher.runtimePayload(Item{ID: "a"}, attempt); err == nil || !strings.Contains(err.Error(), "scaffold contract version") {
		t.Fatalf("dispatch without a scaffold contract was accepted: %v", err)
	}
}

func TestAgentcorePayloadRefusesUnversionedDurableSecretAttempt(t *testing.T) {
	launcher, _ := testCustomAgentcoreLauncher(t)
	deployment := testRecordedAgentcoreDeployment()
	launcher.deployment = &deployment
	launcher.factoryAPIURL = deployment.FactoryAPIURL
	attempt := Attempt{AttemptRecord: AttemptRecord{
		AttemptID: "att_a", ClaimID: "claim_a", FactoryAPIURL: deployment.FactoryAPIURL,
		CredentialRef: deployment.FactoryAPISecretArn, CredentialHash: "stored-hash",
	}}
	if _, err := launcher.runtimePayload(Item{ID: "a"}, attempt); err == nil || !strings.Contains(err.Error(), "pinned factory API secret version") {
		t.Fatalf("unversioned durable secret attempt was accepted: %v", err)
	}
}

func TestAgentcorePayloadCarriesShellStepAndRequiresCurrentScaffold(t *testing.T) {
	launcher, _ := testCustomAgentcoreLauncher(t)
	deployment := testRecordedAgentcoreDeployment()
	deployment.ScaffoldContractVersion = 2
	launcher.deployment = &deployment
	launcher.factoryAPIURL = deployment.FactoryAPIURL
	attempt := Attempt{AttemptRecord: AttemptRecord{
		AttemptID: "att_shell", ClaimID: "claim_shell", SessionID: "ses_shell",
		FactoryAPIURL: deployment.FactoryAPIURL, CredentialRef: deployment.FactoryAPISecretArn,
		CredentialHash: "stored-hash", CredentialVersion: "version-1",
	}, Credential: "raw-attempt-secret"}
	item := Item{
		ID: "wf", Workflow: "release", Run: "printf 'one\\ntwo\\n'",
		Step: "prepare", StepIndex: 2, StepCount: 3, Dir: t.TempDir(),
	}
	data, err := launcher.runtimePayload(item, attempt)
	if err != nil {
		t.Fatal(err)
	}
	var input agentcoreRuntimeInput
	if err := json.Unmarshal(data, &input); err != nil {
		t.Fatal(err)
	}
	if input.Run != item.Run || input.Prompt != "" || input.Workflow != item.Workflow || input.Step != item.Step || input.StepIndex != 2 || input.StepCount != 3 {
		t.Fatalf("shell payload = %+v", input)
	}
	if strings.Contains(string(data), attempt.Credential) {
		t.Fatal("raw attempt credential appeared in the shell payload")
	}

	deployment.ScaffoldContractVersion = 1
	launcher.deployment = &deployment
	if _, err := launcher.runtimePayload(item, attempt); err == nil || !strings.Contains(err.Error(), "redeploy") {
		t.Fatalf("an old runtime accepted a shell step: %v", err)
	}
}

func TestAgentcorePayloadUsesAttemptFallbackOnlyWhenMetadataOmitsValue(t *testing.T) {
	launcher, _ := testCustomAgentcoreLauncher(t)
	deployment := testRecordedAgentcoreDeployment()
	deployment.FactoryAPIURL = ""
	deployment.FactoryAPISecretArn = ""
	launcher.deployment = &deployment
	launcher.factoryAPIURL = ""
	launcher.factoryConfig.DispatchAgentcoreFactoryAPIURL = ""
	attempt := Attempt{AttemptRecord: AttemptRecord{
		AttemptID: "att_a", ClaimID: "claim_a", FactoryAPIURL: "http://attempt.test", CredentialRef: "memory://attempt",
	}}
	data, err := launcher.runtimePayload(Item{ID: "a"}, attempt)
	if err != nil {
		t.Fatal(err)
	}
	var input agentcoreRuntimeInput
	if err := json.Unmarshal(data, &input); err != nil {
		t.Fatal(err)
	}
	if input.FactoryAPIURL != "http://attempt.test" || input.FactoryAPISecretArn != "memory://attempt" {
		t.Fatalf("legacy fallback was not preserved: %+v", input)
	}
}
