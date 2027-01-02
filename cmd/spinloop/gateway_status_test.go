package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/spinloop-ai/spinloop/internal/cloud"
)

// stubGatewayStatusSeams wires the status command's read seams to hermetic fakes:
// the stack read answers with a fixed URL and state, the function read with a
// fixed config, the health probe with a fixed version, and the topology
// probe with a fixed node list. It returns the recorded calls.
func stubGatewayStatusSeams(t *testing.T) {
	t.Helper()
	origStack, origFn, origHealth, origProbe := stackInfoFn, functionInfoFn, fetchStatusHealth, fetchGatewayTopology
	t.Cleanup(func() {
		stackInfoFn, functionInfoFn, fetchStatusHealth, fetchGatewayTopology = origStack, origFn, origHealth, origProbe
	})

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
	fetchStatusHealth = func(_ context.Context, _, _ string) (string, string) {
		return "1.56.0", ""
	}
	fetchGatewayTopology = func(_ context.Context, _, _ string) ([]string, error) {
		return []string{"alpha-node", "beta-node", "gamma-node"}, nil
	}
}

// gatewayStatusEnv isolates the config and pins the credential chain and the
// caller token, the way the deploy tests do.
func gatewayStatusEnv(t *testing.T) {
	t.Helper()
	isolateConfig(t)
	stubAWSEnv(t)
	clearGatewayTokens(t)
	t.Setenv("SPINLOOP_GATEWAY_API_TOKEN", "sekrit-token")
}

// `show` is the verb `status` replaced, and no alias was kept: the group
// answers it with its unknown-subcommand error and reads nothing.
func TestGatewayStatus_RemovedVerbIsUnknown(t *testing.T) {
	gatewayStatusEnv(t)
	stubGatewayStatusSeams(t)

	err := cmdGateway([]string{"show"})
	if err == nil || !strings.Contains(err.Error(), `unknown command "show"`) {
		t.Fatalf(`gateway show: err = %v, want the unknown-subcommand error`, err)
	}
}

// The health probe against a real server: one GET /health, the token as the
// bearer, the version read back — the production path the stubbed tests never
// reach.
func TestFetchStatusHealth_ReportsTheGatewayVersion(t *testing.T) {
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

	version, reason := fetchStatusHealth(context.Background(), srv.URL, "secret")
	if reason != "" {
		t.Fatalf("reason = %q, want none", reason)
	}
	if version != "1.56.0" {
		t.Errorf("version = %q, want %q", version, "1.56.0")
	}
}

func TestFetchStatusHealth_RefusingHealthPathReportsTheReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	version, reason := fetchStatusHealth(context.Background(), srv.URL, "secret")
	if version != "" {
		t.Errorf("version = %q, want none", version)
	}
	if reason == "" {
		t.Fatal("the reason should be named")
	}
}

func TestFetchStatusHealth_AnAnswerWithoutAVersionReportsTheReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	version, reason := fetchStatusHealth(context.Background(), srv.URL, "")
	if version != "" {
		t.Errorf("version = %q, want none", version)
	}
	if reason == "" {
		t.Fatal("the reason should be named")
	}
}

func TestFetchStatusHealth_AnUnreachableGatewayReportsTheReason(t *testing.T) {
	version, reason := fetchStatusHealth(context.Background(), "http://127.0.0.1:1", "secret")
	if version != "" {
		t.Errorf("version = %q, want none", version)
	}
	if reason == "" {
		t.Fatal("the reason should be named")
	}
}

func TestGatewayStatus_PrintsUrlAndStackState(t *testing.T) {
	gatewayStatusEnv(t)
	stubGatewayStatusSeams(t)

	out := captureStdout(t, func() {
		if err := cmdGateway([]string{"status", "--region", "us-east-1"}); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{
		"https://abc123.lambda-url.us-east-1.on.aws/",
		"cloud-vm-llm-gateway",
		"CREATE_COMPLETE",
		"us-east-1",
		"alpha-node, beta-node, gamma-node",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status output missing %q:\n%s", want, out)
		}
	}
	// The non-verbose output carries no diagnostics.
	if strings.Contains(out, "lambda:") || strings.Contains(out, "vpc:") {
		t.Errorf("non-verbose status should not print diagnostics:\n%s", out)
	}
}

func TestGatewayStatus_PrintsTheVersionTheGatewayReported(t *testing.T) {
	gatewayStatusEnv(t)
	stubGatewayStatusSeams(t)

	out := captureStdout(t, func() {
		if err := cmdGateway([]string{"status", "--region", "us-east-1", "--api-token", "tok"}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "version:     1.56.0") {
		t.Errorf("status output missing the version:\n%s", out)
	}
}

func TestGatewayStatus_VerboseAddsDiagnostics(t *testing.T) {
	gatewayStatusEnv(t)
	stubGatewayStatusSeams(t)

	out := captureStdout(t, func() {
		if err := cmdGateway([]string{"status", "--region", "us-east-1", "--verbose", "--api-token", "tok"}); err != nil {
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
			t.Errorf("verbose status output missing %q:\n%s", want, out)
		}
	}
}

func TestGatewayStatus_ProbeFailureOmitsTheVersion(t *testing.T) {
	gatewayStatusEnv(t)
	stubGatewayStatusSeams(t)
	origHealth := fetchStatusHealth
	t.Cleanup(func() { fetchStatusHealth = origHealth })
	fetchStatusHealth = func(_ context.Context, _, _ string) (string, string) {
		return "", "answered 401 Unauthorized"
	}

	var out string
	note := captureStderr(t, func() {
		out = captureStdout(t, func() {
			if err := cmdGateway([]string{"status", "--region", "us-east-1", "--api-token", "tok"}); err != nil {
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

func TestGatewayStatus_NoTokenOmitsTheProbes(t *testing.T) {
	gatewayStatusEnv(t)
	clearGatewayTokens(t)
	stubGatewayStatusSeams(t)

	var out string
	note := captureStderr(t, func() {
		out = captureStdout(t, func() {
			if err := cmdGateway([]string{"status", "--region", "us-east-1"}); err != nil {
				t.Fatal(err)
			}
		})
	})
	// The deploy facts stand; the probes are omitted and the reason is noted.
	if !strings.Contains(out, "https://abc123.lambda-url.us-east-1.on.aws/") {
		t.Errorf("the URL should still print:\n%s", out)
	}
	if !strings.Contains(out, "cloud-vm-llm-gateway") {
		t.Errorf("the stack should still print:\n%s", out)
	}
	if strings.Contains(out, "version:") {
		t.Errorf("the version line should be omitted without a token:\n%s", out)
	}
	if strings.Contains(out, "nodes:") {
		t.Errorf("the node list should be omitted without a token:\n%s", out)
	}
	if !strings.Contains(note, "SPINLOOP_GATEWAY_API_TOKEN") {
		t.Errorf("stderr should name the missing token, got:\n%s", note)
	}
}

func TestGatewayStatus_StackAbsentShowsFleetGateway(t *testing.T) {
	gatewayStatusEnv(t)
	origStack, origHealth, origProbe := stackInfoFn, fetchStatusHealth, fetchGatewayTopology
	t.Cleanup(func() { stackInfoFn, fetchStatusHealth, fetchGatewayTopology = origStack, origHealth, origProbe })
	stackInfoFn = func(_ context.Context, _ aws.Config, stack string) (cloud.StackInfo, error) {
		return cloud.StackInfo{}, errors.New("stack \"cloud-vm-llm-gateway\" is not deployed")
	}
	fetchStatusHealth = func(_ context.Context, _, _ string) (string, string) {
		return "1.56.0", ""
	}
	fetchGatewayTopology = func(_ context.Context, _, _ string) ([]string, error) {
		return []string{"alpha-node", "beta-node"}, nil
	}

	writeFleetFile(t, "nodes:\n  - name: box\n    host: 127.0.0.1\n    port: 1\ngateway:\n  url: http://gateway.internal:4000\n  tokenEnv: GATEWAY_TOKEN\n")
	t.Setenv("GATEWAY_TOKEN", "secret")

	out := captureStdout(t, func() {
		if err := cmdGateway([]string{"status"}); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{
		"gateway:     http://gateway.internal:4000",
		"version:     1.56.0",
		"alpha-node, beta-node",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("non-cloud status output missing %q:\n%s", want, out)
		}
	}
	// No stack state and no diagnostics — there is no stack to report.
	if strings.Contains(out, "stack:") || strings.Contains(out, "region:") {
		t.Errorf("non-cloud status should not print the stack or the region:\n%s", out)
	}
}

// A gateway that fronts an empty fleet says so — an empty list and "none" are
// different answers, and the one that reads as a state is the second.
func TestGatewayStatus_AGatewayWithNoNodesSaysNone(t *testing.T) {
	gatewayStatusEnv(t)
	origStack, origHealth, origProbe := stackInfoFn, fetchStatusHealth, fetchGatewayTopology
	t.Cleanup(func() { stackInfoFn, fetchStatusHealth, fetchGatewayTopology = origStack, origHealth, origProbe })
	stackInfoFn = func(_ context.Context, _ aws.Config, stack string) (cloud.StackInfo, error) {
		return cloud.StackInfo{}, errors.New("stack \"cloud-vm-llm-gateway\" is not deployed")
	}
	fetchStatusHealth = func(_ context.Context, _, _ string) (string, string) { return "1.56.0", "" }
	fetchGatewayTopology = func(_ context.Context, _, _ string) ([]string, error) { return nil, nil }

	writeFleetFile(t, "nodes:\n  - name: box\n    host: 127.0.0.1\n    port: 1\ngateway:\n  url: http://gateway.internal:4000\n  tokenEnv: GATEWAY_TOKEN\n")
	t.Setenv("GATEWAY_TOKEN", "secret")

	out := captureStdout(t, func() {
		if err := cmdGateway([]string{"status"}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "nodes:       (none)") {
		t.Errorf("a gateway fronting an empty fleet should read as none:\n%s", out)
	}
}

func TestGatewayStatus_StackAbsentAndGatewayUnreachableStillPrintsAddress(t *testing.T) {
	gatewayStatusEnv(t)
	origStack, origHealth, origProbe := stackInfoFn, fetchStatusHealth, fetchGatewayTopology
	t.Cleanup(func() { stackInfoFn, fetchStatusHealth, fetchGatewayTopology = origStack, origHealth, origProbe })
	stackInfoFn = func(_ context.Context, _ aws.Config, stack string) (cloud.StackInfo, error) {
		return cloud.StackInfo{}, errors.New("stack \"cloud-vm-llm-gateway\" is not deployed")
	}
	fetchStatusHealth = func(_ context.Context, _, _ string) (string, string) {
		return "", "dial tcp: connect: connection refused"
	}
	fetchGatewayTopology = func(_ context.Context, _, _ string) ([]string, error) {
		return nil, errors.New("dial tcp: connect: connection refused")
	}

	writeFleetFile(t, "nodes:\n  - name: box\n    host: 127.0.0.1\n    port: 1\ngateway:\n  url: http://gateway.internal:4000\n  tokenEnv: GATEWAY_TOKEN\n")
	t.Setenv("GATEWAY_TOKEN", "secret")

	var out string
	note := captureStderr(t, func() {
		out = captureStdout(t, func() {
			if err := cmdGateway([]string{"status"}); err != nil {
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

func TestGatewayStatus_StackAbsentAndUnresolvableTokenStillPrintsAddress(t *testing.T) {
	gatewayStatusEnv(t)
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
			if err := cmdGateway([]string{"status"}); err != nil {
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

func TestGatewayStatus_StackAbsentAndNoFleetFileFails(t *testing.T) {
	gatewayStatusEnv(t)
	origStack := stackInfoFn
	t.Cleanup(func() { stackInfoFn = origStack })
	stackInfoFn = func(_ context.Context, _ aws.Config, stack string) (cloud.StackInfo, error) {
		return cloud.StackInfo{}, errors.New("stack \"cloud-vm-llm-gateway\" is not deployed")
	}
	// A directory with no fleet.yaml.
	t.Chdir(t.TempDir())

	err := cmdGateway([]string{"status"})
	if err == nil {
		t.Fatal("a missing fleet file should fail")
	}
	if !strings.Contains(err.Error(), "fleet.yaml") {
		t.Errorf("error should name the expected path, got: %v", err)
	}
}

func TestGatewayStatus_StackAbsentAndNoGatewaySectionFails(t *testing.T) {
	gatewayStatusEnv(t)
	origStack := stackInfoFn
	t.Cleanup(func() { stackInfoFn = origStack })
	stackInfoFn = func(_ context.Context, _ aws.Config, stack string) (cloud.StackInfo, error) {
		return cloud.StackInfo{}, errors.New("stack \"cloud-vm-llm-gateway\" is not deployed")
	}

	writeFleetFile(t, "nodes:\n  - name: box\n    host: 127.0.0.1\n    port: 1\n")

	err := cmdGateway([]string{"status"})
	if err == nil {
		t.Fatal("a fleet file with no gateway section should fail")
	}
	if !strings.Contains(err.Error(), "gateway section") {
		t.Errorf("error should name the missing gateway section, got: %v", err)
	}
}

func TestGatewayStatus_CredentialsAbsentShowsFleetGateway(t *testing.T) {
	isolateConfig(t)
	// No credentials anywhere: the status read must not fail — the fleet file's
	// gateway is read instead, and the stderr note says so.
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_CONFIG_FILE", "/nonexistent")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/nonexistent")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	origHealth, origProbe := fetchStatusHealth, fetchGatewayTopology
	t.Cleanup(func() { fetchStatusHealth, fetchGatewayTopology = origHealth, origProbe })
	fetchStatusHealth = func(_ context.Context, _, _ string) (string, string) {
		return "1.56.0", ""
	}
	fetchGatewayTopology = func(_ context.Context, _, _ string) ([]string, error) {
		return []string{"alpha-node", "beta-node"}, nil
	}

	writeFleetFile(t, "nodes:\n  - name: box\n    host: 127.0.0.1\n    port: 1\ngateway:\n  url: http://gateway.internal:4000\n  tokenEnv: GATEWAY_TOKEN\n")
	t.Setenv("GATEWAY_TOKEN", "secret")

	var out string
	note := captureStderr(t, func() {
		out = captureStdout(t, func() {
			if err := cmdGateway([]string{"status"}); err != nil {
				t.Fatal(err)
			}
		})
	})
	for _, want := range []string{
		"gateway:     http://gateway.internal:4000",
		"version:     1.56.0",
		"alpha-node, beta-node",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("credentials-absent status output missing %q:\n%s", want, out)
		}
	}
	if !strings.Contains(note, "could not read the gateway stack") {
		t.Errorf("stderr should note the stack could not be read, got:\n%s", note)
	}
}

func TestGatewayStatus_DeployedWithoutAUrlFails(t *testing.T) {
	gatewayStatusEnv(t)
	origStack := stackInfoFn
	t.Cleanup(func() { stackInfoFn = origStack })
	stackInfoFn = func(_ context.Context, _ aws.Config, stack string) (cloud.StackInfo, error) {
		return cloud.StackInfo{Status: "CREATE_COMPLETE", Outputs: map[string]string{}}, nil
	}

	err := cmdGateway([]string{"status", "--region", "us-east-1"})
	if err == nil {
		t.Fatal("a stack without a Function URL should fail")
	}
	if !strings.Contains(err.Error(), "Function URL") {
		t.Errorf("error should name the missing URL, got: %v", err)
	}
}

func TestGatewayStatus_NoVerboseDiagnosticsWhenTheFunctionReadFails(t *testing.T) {
	gatewayStatusEnv(t)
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
		err := cmdGateway([]string{"status", "--region", "us-east-1", "--verbose"})
		if err == nil {
			t.Error("a failed function read should fail the verbose status")
		}
	})
	if !strings.Contains(out, "https://abc123.lambda-url.us-east-1.on.aws/") {
		t.Errorf("the URL should be printed before the function read:\n%s", out)
	}
}

func TestGatewayStatus_ProbeFailureNamesTheGateway(t *testing.T) {
	gatewayStatusEnv(t)
	stubGatewayStatusSeams(t)
	origProbe := fetchGatewayTopology
	t.Cleanup(func() { fetchGatewayTopology = origProbe })
	fetchGatewayTopology = func(_ context.Context, url, _ string) ([]string, error) {
		return nil, fmt.Errorf("the gateway %s answered 502", url)
	}

	err := cmdGateway([]string{"status", "--region", "us-east-1"})
	if err == nil {
		t.Fatal("a failing probe should fail the status read")
	}
	if !strings.Contains(err.Error(), "502") {
		t.Errorf("error should name the probe's answer, got: %v", err)
	}
	if !strings.Contains(err.Error(), "lambda-url") {
		t.Errorf("error should name the gateway, got: %v", err)
	}
}

func TestGatewayStatus_NodesLineEmptyFleet(t *testing.T) {
	gatewayStatusEnv(t)
	stubGatewayStatusSeams(t)
	origProbe := fetchGatewayTopology
	t.Cleanup(func() { fetchGatewayTopology = origProbe })
	fetchGatewayTopology = func(_ context.Context, _, _ string) ([]string, error) {
		return []string{}, nil
	}

	out := captureStdout(t, func() {
		if err := cmdGateway([]string{"status", "--region", "us-east-1"}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "nodes:") {
		t.Errorf("status output missing the nodes line:\n%s", out)
	}
	if !strings.Contains(out, "(none)") {
		t.Errorf("a nodeless fleet should print (none):\n%s", out)
	}
}

func TestFetchGatewayTopology(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/fleet" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"wake":true,"nodes":[{"name":"alpha-node","kind":"daemon"},{"name":"beta-node","kind":"cloud"}]}`)
	}))
	defer srv.Close()

	names, err := fetchGatewayTopologyFn(context.Background(), srv.URL, "secret-token")
	if err != nil {
		t.Fatalf("the probe failed: %v", err)
	}
	if len(names) != 2 || names[0] != "alpha-node" || names[1] != "beta-node" {
		t.Errorf("names = %v, want the topology's node names in file order", names)
	}
}

func TestFetchGatewayTopology_Non200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	_, err := fetchGatewayTopologyFn(context.Background(), srv.URL, "secret-token")
	if err == nil {
		t.Fatal("a non-200 topology answer should fail")
	}
	if !strings.Contains(err.Error(), "502") {
		t.Errorf("error should name the answer, got: %v", err)
	}
}

func TestFetchGatewayTopology_UndecodableBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `not-json`)
	}))
	defer srv.Close()

	_, err := fetchGatewayTopologyFn(context.Background(), srv.URL, "secret-token")
	if err == nil {
		t.Fatal("an undecodable topology should fail")
	}
}

func TestGatewayStatus_ApiTokenFlagWins(t *testing.T) {
	gatewayStatusEnv(t)
	stubGatewayStatusSeams(t)
	t.Setenv("SPINLOOP_GATEWAY_API_TOKEN", "env-token")
	var seenToken string
	origProbe := fetchGatewayTopology
	t.Cleanup(func() { fetchGatewayTopology = origProbe })
	fetchGatewayTopology = func(_ context.Context, _, token string) ([]string, error) {
		seenToken = token
		return []string{"alpha-node"}, nil
	}

	out := captureStdout(t, func() {
		if err := cmdGateway([]string{"status", "--region", "us-east-1", "--api-token", "flag-token"}); err != nil {
			t.Fatal(err)
		}
	})
	if seenToken != "flag-token" {
		t.Errorf("the probe presented %q, want the flag's token", seenToken)
	}
	if !strings.Contains(out, "alpha-node") {
		t.Errorf("status output missing the node list:\n%s", out)
	}
}

// The deployed-stack path reads the fleet file's gateway tokenEnv from the
// .env beside the fleet file when neither the flag nor SPINLOOP_GATEWAY_API_TOKEN is
// exported. This is the cloudfleet layout: GATEWAY_API_KEY lives in .env and
// the fleet file names it as tokenEnv.
func TestGatewayStatus_TokenFromFleetDotEnv(t *testing.T) {
	gatewayStatusEnv(t)
	clearGatewayTokens(t)
	t.Setenv("GATEWAY_API_KEY", "")
	stubGatewayStatusSeams(t)
	dir := writeFleetFile(t, "nodes:\n  - name: box\n    host: 127.0.0.1\n    port: 1\ngateway:\n  url: http://gateway.internal:4000\n  tokenEnv: GATEWAY_API_KEY\n")
	mustWrite(t, filepath.Join(dir, ".env"), "GATEWAY_API_KEY=dotenv-gateway-token\n")

	var seenToken string
	origProbe := fetchGatewayTopology
	t.Cleanup(func() { fetchGatewayTopology = origProbe })
	fetchGatewayTopology = func(_ context.Context, _, token string) ([]string, error) {
		seenToken = token
		return []string{"alpha-node"}, nil
	}

	out := captureStdout(t, func() {
		if err := cmdGateway([]string{"status", "--region", "us-east-1"}); err != nil {
			t.Fatal(err)
		}
	})
	if seenToken != "dotenv-gateway-token" {
		t.Errorf("the probe presented %q, want the token from the fleet file's .env", seenToken)
	}
	if !strings.Contains(out, "alpha-node") {
		t.Errorf("status output missing the node list:\n%s", out)
	}
}

// SPINLOOP_GATEWAY_API_TOKEN itself is also allowed in the .env beside the fleet file,
// even when the gateway section names a different tokenEnv.
func TestGatewayStatus_SPINLOOPTokenFromFleetDotEnv(t *testing.T) {
	gatewayStatusEnv(t)
	clearGatewayTokens(t)
	t.Setenv("GATEWAY_API_KEY", "")
	stubGatewayStatusSeams(t)
	dir := writeFleetFile(t, "nodes:\n  - name: box\n    host: 127.0.0.1\n    port: 1\ngateway:\n  url: http://gateway.internal:4000\n  tokenEnv: GATEWAY_API_KEY\n")
	mustWrite(t, filepath.Join(dir, ".env"), "SPINLOOP_GATEWAY_API_TOKEN=dotenv-deploy-token\n")

	var seenToken string
	origProbe := fetchGatewayTopology
	t.Cleanup(func() { fetchGatewayTopology = origProbe })
	fetchGatewayTopology = func(_ context.Context, _, token string) ([]string, error) {
		seenToken = token
		return []string{"alpha-node"}, nil
	}

	captureStdout(t, func() {
		if err := cmdGateway([]string{"status", "--region", "us-east-1"}); err != nil {
			t.Fatal(err)
		}
	})
	if seenToken != "dotenv-deploy-token" {
		t.Errorf("the probe presented %q, want SPINLOOP_GATEWAY_API_TOKEN from the fleet file's .env", seenToken)
	}
}

// An exported fleet tokenEnv wins over every .env value, including a
// SPINLOOP_GATEWAY_API_TOKEN value that exists only in the .env.
func TestGatewayStatus_ExportedFleetTokenWinsOverDotEnv(t *testing.T) {
	gatewayStatusEnv(t)
	clearGatewayTokens(t)
	t.Setenv("GATEWAY_API_KEY", "exported-gateway-token")
	stubGatewayStatusSeams(t)
	dir := writeFleetFile(t, "nodes:\n  - name: box\n    host: 127.0.0.1\n    port: 1\ngateway:\n  url: http://gateway.internal:4000\n  tokenEnv: GATEWAY_API_KEY\n")
	mustWrite(t, filepath.Join(dir, ".env"), "SPINLOOP_GATEWAY_API_TOKEN=dotenv-deploy-token\nGATEWAY_API_KEY=dotenv-gateway-token\n")

	var seenToken string
	origProbe := fetchGatewayTopology
	t.Cleanup(func() { fetchGatewayTopology = origProbe })
	fetchGatewayTopology = func(_ context.Context, _, token string) ([]string, error) {
		seenToken = token
		return []string{"alpha-node"}, nil
	}

	captureStdout(t, func() {
		if err := cmdGateway([]string{"status", "--region", "us-east-1"}); err != nil {
			t.Fatal(err)
		}
	})
	if seenToken != "exported-gateway-token" {
		t.Errorf("the probe presented %q, want the exported fleet token", seenToken)
	}
}

func TestGatewayStatus_OpenAIKeyFallbackFromFleetDotEnv(t *testing.T) {
	gatewayStatusEnv(t)
	clearGatewayTokens(t)
	stubGatewayStatusSeams(t)
	dir := writeFleetFile(t, "nodes:\n  - name: box\n    host: 127.0.0.1\n    port: 1\ngateway:\n  url: http://gateway.internal:4000\n  tokenEnv: GATEWAY_API_KEY\n")
	mustWrite(t, filepath.Join(dir, ".env"), "OPENAI_API_KEY=dotenv-fallback\n")

	var seenToken string
	origProbe := fetchGatewayTopology
	t.Cleanup(func() { fetchGatewayTopology = origProbe })
	fetchGatewayTopology = func(_ context.Context, _, token string) ([]string, error) {
		seenToken = token
		return []string{"alpha-node"}, nil
	}

	captureStdout(t, func() {
		if err := cmdGateway([]string{"status", "--region", "us-east-1"}); err != nil {
			t.Fatal(err)
		}
	})
	if seenToken != "dotenv-fallback" {
		t.Errorf("the probe presented %q, want OPENAI_API_KEY from the fleet file's .env", seenToken)
	}
}

func TestFetchGatewayTopology_InvalidAddress(t *testing.T) {
	_, err := fetchGatewayTopologyFn(context.Background(), "://not-an-address", "secret-token")
	if err == nil {
		t.Fatal("an unparseable address should fail")
	}
	if !strings.Contains(err.Error(), "not an address") {
		t.Errorf("error should name the address, got: %v", err)
	}
}

func TestFetchGatewayTopology_EmptyTokenSendsNoAuthHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"wake":true,"nodes":[{"name":"alpha-node","kind":"daemon"}]}`)
	}))
	defer srv.Close()

	names, err := fetchGatewayTopologyFn(context.Background(), srv.URL, "")
	if err != nil {
		t.Fatalf("an empty token should not fail the probe: %v", err)
	}
	if len(names) != 1 || names[0] != "alpha-node" {
		t.Errorf("names = %v, want the topology's node names", names)
	}
}
