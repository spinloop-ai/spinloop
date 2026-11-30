package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/spinloop-ai/spinloop/internal/cloud"
)

// stubGatewayShowSeams wires the show command's read seams to hermetic fakes:
// the stack read answers with a fixed URL and state, the function read with a
// fixed config. It returns the recorded calls.
func stubGatewayShowSeams(t *testing.T) {
	t.Helper()
	origStack, origFn := stackInfoFn, functionInfoFn
	t.Cleanup(func() { stackInfoFn, functionInfoFn = origStack, origFn })

	stackInfoFn = func(_ context.Context, _ aws.Config, stack string) (cloud.StackInfo, error) {
		return cloud.StackInfo{
			Status:  "CREATE_COMPLETE",
			Outputs: map[string]string{"GatewayUrl": "https://abc123.lambda-url.us-east-1.on.aws/"},
		}, nil
	}
	functionInfoFn = func(_ context.Context, _ aws.Config) (cloud.GatewayFunctionInfo, error) {
		return cloud.GatewayFunctionInfo{
			Name:             "cloud-vm-llm-gateway-GatewayFn1123A784-DvoDsIcDfyS7",
			Runtime:          "provided.al2",
			MemoryMB:         512,
			TimeoutSeconds:   900,
			VpcId:            "vpc-abc123",
			SubnetIds:        []string{"subnet-a", "subnet-b"},
			SecurityGroupIds: []string{"sg-xyz789"},
			LogGroup:         "/cloud-vm-llm/lambda/gateway",
		}, nil
	}
}

// gatewayShowEnv isolates the config and pins the credential chain, the way
// the deploy tests do.
func gatewayShowEnv(t *testing.T) {
	t.Helper()
	isolateConfig(t)
	stubAWSEnv(t)
}

func TestGatewayShow_PrintsUrlAndStackState(t *testing.T) {
	gatewayShowEnv(t)
	stubGatewayShowSeams(t)

	out := captureStdout(t, func() {
		if err := cmdGateway([]string{"show", "--region", "us-east-1"}); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{
		"https://abc123.lambda-url.us-east-1.on.aws/",
		"cloud-vm-llm-gateway",
		"CREATE_COMPLETE",
		"us-east-1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("show output missing %q:\n%s", want, out)
		}
	}
	// The non-verbose output carries no diagnostics.
	if strings.Contains(out, "lambda:") || strings.Contains(out, "vpc:") {
		t.Errorf("non-verbose show should not print diagnostics:\n%s", out)
	}
}

func TestGatewayShow_VerboseAddsDiagnostics(t *testing.T) {
	gatewayShowEnv(t)
	stubGatewayShowSeams(t)

	out := captureStdout(t, func() {
		if err := cmdGateway([]string{"show", "--region", "us-east-1", "--verbose"}); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{
		"cloud-vm-llm-gateway-GatewayFn1123A784-DvoDsIcDfyS7",
		"provided.al2",
		"512 MB",
		"900 s",
		"vpc-abc123",
		"subnet-a, subnet-b",
		"sg-xyz789",
		"/cloud-vm-llm/lambda/gateway",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("verbose show output missing %q:\n%s", want, out)
		}
	}
}

func TestGatewayShow_NotDeployedNamesTheStack(t *testing.T) {
	gatewayShowEnv(t)
	origStack := stackInfoFn
	t.Cleanup(func() { stackInfoFn = origStack })
	stackInfoFn = func(_ context.Context, _ aws.Config, stack string) (cloud.StackInfo, error) {
		return cloud.StackInfo{}, errors.New("stack \"cloud-vm-llm-gateway\" is not deployed")
	}

	err := cmdGateway([]string{"show", "--region", "us-east-1"})
	if err == nil {
		t.Fatal("an undeployed stack should fail")
	}
	if !strings.Contains(err.Error(), "cloud-vm-llm-gateway") {
		t.Errorf("error should name the stack, got: %v", err)
	}
}

func TestGatewayShow_DeployedWithoutAUrlFails(t *testing.T) {
	gatewayShowEnv(t)
	origStack := stackInfoFn
	t.Cleanup(func() { stackInfoFn = origStack })
	stackInfoFn = func(_ context.Context, _ aws.Config, stack string) (cloud.StackInfo, error) {
		return cloud.StackInfo{Status: "CREATE_COMPLETE", Outputs: map[string]string{}}, nil
	}

	err := cmdGateway([]string{"show", "--region", "us-east-1"})
	if err == nil {
		t.Fatal("a stack without a Function URL should fail")
	}
	if !strings.Contains(err.Error(), "Function URL") {
		t.Errorf("error should name the missing URL, got: %v", err)
	}
}

func TestGatewayShow_MissingCredentialsFails(t *testing.T) {
	isolateConfig(t)
	// No credentials anywhere: the show fails rather than reporting an
	// empty plane.
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_CONFIG_FILE", "/nonexistent")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/nonexistent")

	err := cmdGateway([]string{"show", "--region", "us-east-1"})
	if err == nil {
		t.Fatal("a missing credential chain should fail")
	}
	if !strings.Contains(err.Error(), "credential") {
		t.Errorf("error should name credentials, got: %v", err)
	}
}

func TestGatewayShow_NoVerboseDiagnosticsWhenTheFunctionReadFails(t *testing.T) {
	gatewayShowEnv(t)
	origStack, origFn := stackInfoFn, functionInfoFn
	t.Cleanup(func() { stackInfoFn, functionInfoFn = origStack, origFn })
	stackInfoFn = func(_ context.Context, _ aws.Config, stack string) (cloud.StackInfo, error) {
		return cloud.StackInfo{
			Status:  "CREATE_COMPLETE",
			Outputs: map[string]string{"GatewayUrl": "https://abc123.lambda-url.us-east-1.on.aws/"},
		}, nil
	}
	functionInfoFn = func(_ context.Context, _ aws.Config) (cloud.GatewayFunctionInfo, error) {
		return cloud.GatewayFunctionInfo{}, errors.New("reading the gateway function: boom")
	}

	// The non-verbose output is the URL and stack state; it prints before the
	// function read, so the error surfaces without a partial verbose dump.
	out := captureStdout(t, func() {
		err := cmdGateway([]string{"show", "--region", "us-east-1", "--verbose"})
		if err == nil {
			t.Error("a failed function read should fail the verbose show")
		}
	})
	if !strings.Contains(out, "https://abc123.lambda-url.us-east-1.on.aws/") {
		t.Errorf("the URL should be printed before the function read:\n%s", out)
	}
}
