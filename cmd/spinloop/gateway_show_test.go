package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/spinloop-ai/spinloop/internal/cloud"
)

// stubGatewayShowSeams wires the show command's read seams to hermetic fakes:
// the stack read answers with a fixed URL and state, the function read with a
// fixed config, and the health probe answers with a fixed version. It returns
// the recorded calls.
func stubGatewayShowSeams(t *testing.T) {
	t.Helper()
	origStack, origFn, origHealth := stackInfoFn, functionInfoFn, fetchShowHealth
	t.Cleanup(func() { stackInfoFn, functionInfoFn, fetchShowHealth = origStack, origFn, origHealth })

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
	fetchShowHealth = func(_ context.Context, _, _ string) (string, string) {
		return "1.56.0", ""
	}
}

// gatewayShowEnv isolates the config and pins the credential chain, the way
// the deploy tests do.
func gatewayShowEnv(t *testing.T) {
	t.Helper()
	isolateConfig(t)
	stubAWSEnv(t)
}

// The health probe against a real server: one GET /health, the token as the
// bearer, the version read back — the production path the stubbed tests never
// reach.
func TestFetchShowHealth_ReportsTheGatewayVersion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true,"version":"1.56.0"}`))
	}))
	defer srv.Close()

	version, reason := fetchShowHealth(context.Background(), srv.URL, "secret")
	if reason != "" {
		t.Fatalf("reason = %q, want none", reason)
	}
	if version != "1.56.0" {
		t.Errorf("version = %q, want %q", version, "1.56.0")
	}
}

func TestFetchShowHealth_RefusingHealthPathReportsTheReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	version, reason := fetchShowHealth(context.Background(), srv.URL, "secret")
	if version != "" {
		t.Errorf("version = %q, want none", version)
	}
	if reason == "" {
		t.Fatal("the reason should be named")
	}
}

func TestFetchShowHealth_AnAnswerWithoutAVersionReportsTheReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	version, reason := fetchShowHealth(context.Background(), srv.URL, "")
	if version != "" {
		t.Errorf("version = %q, want none", version)
	}
	if reason == "" {
		t.Fatal("the reason should be named")
	}
}

func TestFetchShowHealth_AnUnreachableGatewayReportsTheReason(t *testing.T) {
	version, reason := fetchShowHealth(context.Background(), "http://127.0.0.1:1", "secret")
	if version != "" {
		t.Errorf("version = %q, want none", version)
	}
	if reason == "" {
		t.Fatal("the reason should be named")
	}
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

func TestGatewayShow_PrintsTheVersionTheGatewayReported(t *testing.T) {
	gatewayShowEnv(t)
	stubGatewayShowSeams(t)

	out := captureStdout(t, func() {
		if err := cmdGateway([]string{"show", "--region", "us-east-1", "--api-token", "tok"}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "version:     1.56.0") {
		t.Errorf("show output missing the version:\n%s", out)
	}
}

func TestGatewayShow_VerboseAddsDiagnostics(t *testing.T) {
	gatewayShowEnv(t)
	stubGatewayShowSeams(t)

	out := captureStdout(t, func() {
		if err := cmdGateway([]string{"show", "--region", "us-east-1", "--verbose", "--api-token", "tok"}); err != nil {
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
		"version:     1.56.0",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("verbose show output missing %q:\n%s", want, out)
		}
	}
}

func TestGatewayShow_ProbeFailureOmitsTheVersion(t *testing.T) {
	gatewayShowEnv(t)
	stubGatewayShowSeams(t)
	origHealth := fetchShowHealth
	t.Cleanup(func() { fetchShowHealth = origHealth })
	fetchShowHealth = func(_ context.Context, _, _ string) (string, string) {
		return "", "answered 401 Unauthorized"
	}

	var out string
	note := captureStderr(t, func() {
		out = captureStdout(t, func() {
			if err := cmdGateway([]string{"show", "--region", "us-east-1", "--api-token", "tok"}); err != nil {
				t.Fatal(err)
			}
		})
	})
	// The deploy facts still print; the version line is omitted, and the
	// reason is noted to stderr.
	if !strings.Contains(out, "https://abc123.lambda-url.us-east-1.on.aws/") {
		t.Errorf("the URL should still print:\n%s", out)
	}
	if strings.Contains(out, "version:") {
		t.Errorf("the version line should be omitted:\n%s", out)
	}
	if !strings.Contains(note, "answered 401 Unauthorized") {
		t.Errorf("stderr should name the probe failure, got:\n%s", note)
	}
}

func TestGatewayShow_NoTokenSkipsTheProbe(t *testing.T) {
	gatewayShowEnv(t)
	stubGatewayShowSeams(t)

	var out string
	note := captureStderr(t, func() {
		out = captureStdout(t, func() {
			if err := cmdGateway([]string{"show", "--region", "us-east-1"}); err != nil {
				t.Fatal(err)
			}
		})
	})
	if strings.Contains(out, "version:") {
		t.Errorf("the version line should be omitted without a token:\n%s", out)
	}
	if !strings.Contains(note, "no caller token available") {
		t.Errorf("stderr should name the missing token, got:\n%s", note)
	}
}

func TestGatewayShow_StackAbsentShowsFleetGateway(t *testing.T) {
	gatewayShowEnv(t)
	origStack, origHealth := stackInfoFn, fetchShowHealth
	t.Cleanup(func() { stackInfoFn, fetchShowHealth = origStack, origHealth })
	stackInfoFn = func(_ context.Context, _ aws.Config, stack string) (cloud.StackInfo, error) {
		return cloud.StackInfo{}, errors.New("stack \"cloud-vm-llm-gateway\" is not deployed")
	}
	fetchShowHealth = func(_ context.Context, _, _ string) (string, string) {
		return "1.56.0", ""
	}

	writeFleetFile(t, "nodes:\n  - name: box\n    host: 127.0.0.1\n    port: 1\ngateway:\n  url: http://gateway.internal:4000\n  tokenEnv: GATEWAY_TOKEN\n")
	t.Setenv("GATEWAY_TOKEN", "secret")

	out := captureStdout(t, func() {
		if err := cmdGateway([]string{"show"}); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{
		"gateway:     http://gateway.internal:4000",
		"version:     1.56.0",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("non-cloud show output missing %q:\n%s", want, out)
		}
	}
	// No stack state and no diagnostics — there is no stack to report.
	if strings.Contains(out, "stack:") || strings.Contains(out, "region:") {
		t.Errorf("non-cloud show should not print the stack or the region:\n%s", out)
	}
}

func TestGatewayShow_StackAbsentAndGatewayUnreachableStillPrintsAddress(t *testing.T) {
	gatewayShowEnv(t)
	origStack, origHealth := stackInfoFn, fetchShowHealth
	t.Cleanup(func() { stackInfoFn, fetchShowHealth = origStack, origHealth })
	stackInfoFn = func(_ context.Context, _ aws.Config, stack string) (cloud.StackInfo, error) {
		return cloud.StackInfo{}, errors.New("stack \"cloud-vm-llm-gateway\" is not deployed")
	}
	fetchShowHealth = func(_ context.Context, _, _ string) (string, string) {
		return "", "dial tcp: connect: connection refused"
	}

	writeFleetFile(t, "nodes:\n  - name: box\n    host: 127.0.0.1\n    port: 1\ngateway:\n  url: http://gateway.internal:4000\n  tokenEnv: GATEWAY_TOKEN\n")
	t.Setenv("GATEWAY_TOKEN", "secret")

	var out string
	note := captureStderr(t, func() {
		out = captureStdout(t, func() {
			if err := cmdGateway([]string{"show"}); err != nil {
				t.Fatal(err)
			}
		})
	})
	// The address is the fact worth printing; the version is best-effort.
	if !strings.Contains(out, "gateway:     http://gateway.internal:4000") {
		t.Errorf("the address should still print:\n%s", out)
	}
	if strings.Contains(out, "version:") {
		t.Errorf("the version line should be omitted:\n%s", out)
	}
	if !strings.Contains(note, "connection refused") {
		t.Errorf("stderr should name the probe failure, got:\n%s", note)
	}
}

func TestGatewayShow_StackAbsentAndUnresolvableTokenStillPrintsAddress(t *testing.T) {
	gatewayShowEnv(t)
	origStack := stackInfoFn
	t.Cleanup(func() { stackInfoFn = origStack })
	stackInfoFn = func(_ context.Context, _ aws.Config, stack string) (cloud.StackInfo, error) {
		return cloud.StackInfo{}, errors.New("stack \"cloud-vm-llm-gateway\" is not deployed")
	}

	writeFleetFile(t, "nodes:\n  - name: box\n    host: 127.0.0.1\n    port: 1\ngateway:\n  url: http://gateway.internal:4000\n  tokenEnv: GATEWAY_TOKEN\n")
	t.Setenv("GATEWAY_TOKEN", "")

	var out string
	note := captureStderr(t, func() {
		out = captureStdout(t, func() {
			if err := cmdGateway([]string{"show"}); err != nil {
				t.Fatal(err)
			}
		})
	})
	// The address is still printed; the token is never set, so the probe is
	// never made and the version line is omitted with the reason noted.
	if !strings.Contains(out, "gateway:     http://gateway.internal:4000") {
		t.Errorf("the address should still print:\n%s", out)
	}
	if strings.Contains(out, "version:") {
		t.Errorf("the version line should be omitted:\n%s", out)
	}
	if !strings.Contains(note, "GATEWAY_TOKEN") {
		t.Errorf("stderr should name the missing variable, got:\n%s", note)
	}
}

func TestGatewayShow_StackAbsentAndNoFleetFileFails(t *testing.T) {
	gatewayShowEnv(t)
	origStack := stackInfoFn
	t.Cleanup(func() { stackInfoFn = origStack })
	stackInfoFn = func(_ context.Context, _ aws.Config, stack string) (cloud.StackInfo, error) {
		return cloud.StackInfo{}, errors.New("stack \"cloud-vm-llm-gateway\" is not deployed")
	}
	// A directory with no fleet.yaml.
	t.Chdir(t.TempDir())

	err := cmdGateway([]string{"show"})
	if err == nil {
		t.Fatal("a missing fleet file should fail")
	}
	if !strings.Contains(err.Error(), "fleet.yaml") {
		t.Errorf("error should name the expected path, got: %v", err)
	}
}

func TestGatewayShow_StackAbsentAndNoGatewaySectionFails(t *testing.T) {
	gatewayShowEnv(t)
	origStack := stackInfoFn
	t.Cleanup(func() { stackInfoFn = origStack })
	stackInfoFn = func(_ context.Context, _ aws.Config, stack string) (cloud.StackInfo, error) {
		return cloud.StackInfo{}, errors.New("stack \"cloud-vm-llm-gateway\" is not deployed")
	}

	writeFleetFile(t, "nodes:\n  - name: box\n    host: 127.0.0.1\n    port: 1\n")

	err := cmdGateway([]string{"show"})
	if err == nil {
		t.Fatal("a fleet file with no gateway section should fail")
	}
	if !strings.Contains(err.Error(), "gateway section") {
		t.Errorf("error should name the missing gateway section, got: %v", err)
	}
}

func TestGatewayShow_CredentialsAbsentShowsFleetGateway(t *testing.T) {
	isolateConfig(t)
	// No credentials anywhere: the show must not fail — the fleet file's
	// gateway is read instead, and the stderr note says so.
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_CONFIG_FILE", "/nonexistent")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/nonexistent")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	origHealth := fetchShowHealth
	t.Cleanup(func() { fetchShowHealth = origHealth })
	fetchShowHealth = func(_ context.Context, _, _ string) (string, string) {
		return "1.56.0", ""
	}

	writeFleetFile(t, "nodes:\n  - name: box\n    host: 127.0.0.1\n    port: 1\ngateway:\n  url: http://gateway.internal:4000\n  tokenEnv: GATEWAY_TOKEN\n")
	t.Setenv("GATEWAY_TOKEN", "secret")

	var out string
	note := captureStderr(t, func() {
		out = captureStdout(t, func() {
			if err := cmdGateway([]string{"show"}); err != nil {
				t.Fatal(err)
			}
		})
	})
	for _, want := range []string{
		"gateway:     http://gateway.internal:4000",
		"version:     1.56.0",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("credentials-absent show output missing %q:\n%s", want, out)
		}
	}
	if !strings.Contains(note, "could not read the gateway stack") {
		t.Errorf("stderr should note the stack could not be read, got:\n%s", note)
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
