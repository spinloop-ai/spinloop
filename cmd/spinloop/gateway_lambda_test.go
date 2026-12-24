package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambdaurl"
	"github.com/spinloop-ai/spinloop/internal/daemon"
)

// lambdaRequest builds a Function URL event for a request the way the
// Lambda runtime does, with the method and path the request carries.
func lambdaRequest(method, path string, headers map[string]string, body string) *events.LambdaFunctionURLRequest {
	if headers == nil {
		headers = map[string]string{}
	}
	headers["host"] = "abc123.lambda-url.us-east-1.on.aws"
	return &events.LambdaFunctionURLRequest{
		Version:        "2.0",
		RawPath:        path,
		RawQueryString: "",
		Headers:        headers,
		RequestContext: events.LambdaFunctionURLRequestContext{
			AccountID:    "1",
			RequestID:    "test-request",
			APIID:        "test-ap-id",
			DomainName:   "abc123.lambda-url.us-east-1.on.aws",
			DomainPrefix: "abc123",
			Time:         "2026-11-28T10:00:00Z",
			HTTP: events.LambdaFunctionURLRequestContextHTTPDescription{
				Method:   method,
				Path:     path,
				Protocol: "HTTP/1.1",
				SourceIP: "1.2.3.4",
			},
		},
		Body:            body,
		IsBase64Encoded: false,
	}
}

// invokeLambda wraps the handler the same way the Lambda runtime does and
// answers with the status and the body it produced.
func invokeLambda(t *testing.T, h http.Handler, req *events.LambdaFunctionURLRequest) (int, string) {
	t.Helper()
	fn := lambdaurl.Wrap(h)
	resp, err := fn(context.Background(), req)
	if err != nil {
		t.Fatalf("the handler failed: %v", err)
	}
	defer resp.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading the response: %v", err)
	}
	return resp.StatusCode, string(body)
}

// The Lambda-hosted gateway answers /health, and the response is a streaming
// response — the shape the Function URL serves when it is configured for
// RESPONSE_STREAM.
func TestLambdaHealthServesThroughTheAdapter(t *testing.T) {
	isolateConfig(t)
	t.Setenv("SPINLOOP_API_TOKEN", "")
	dir := t.TempDir()
	fleetFileIn(t, dir, "nodes:\n  - name: n\n    host: 127.0.0.1\n    port: 14242\n")
	t.Chdir(dir)

	h, _, _, err := buildGatewayHandler("", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	status, body := invokeLambda(t, h, lambdaRequest("GET", "/health", nil, ""))
	if status != http.StatusOK {
		t.Errorf("health answered %d", status)
	}
	if !strings.Contains(body, `"ok":true`) {
		t.Errorf("health should answer that the gateway is up, got: %s", body)
	}
}

// An unknown path is named as such, through the adapter too.
func TestLambdaUnknownPathIsNamed(t *testing.T) {
	isolateConfig(t)
	t.Setenv("SPINLOOP_API_TOKEN", "")
	dir := t.TempDir()
	fleetFileIn(t, dir, "nodes:\n  - name: n\n    host: 127.0.0.1\n    port: 14242\n")
	t.Chdir(dir)

	h, _, _, err := buildGatewayHandler("", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	status, body := invokeLambda(t, h, lambdaRequest("GET", "/v1/nope", nil, ""))
	if status != http.StatusNotFound {
		t.Errorf("an unknown path should be 404, got %d", status)
	}
	if !strings.Contains(body, "/v1/models") {
		t.Errorf("the 404 should name the paths the gateway serves, got: %s", body)
	}
}

// A caller without the token is refused, through the adapter.
func TestLambdaRefusesATokenlessCaller(t *testing.T) {
	isolateConfig(t)
	t.Setenv("SPINLOOP_API_TOKEN", "sekrit")
	dir := t.TempDir()
	fleetFileIn(t, dir, "nodes:\n  - name: n\n    host: 127.0.0.1\n    port: 14242\n")
	t.Chdir(dir)

	h, _, _, err := buildGatewayHandler("", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	status, _ := invokeLambda(t, h, lambdaRequest("GET", "/health", nil, ""))
	if status != http.StatusUnauthorized {
		t.Errorf("a tokenless caller should be refused 401, got %d", status)
	}
}

// A streamed engine reply passes through the adapter as the engine sent it:
// the gateway proxies the stream, and the Function URL serves the stream.
func TestLambdaStreamedCompletionPassesThrough(t *testing.T) {
	isolateConfig(t)
	t.Setenv("SPINLOOP_API_TOKEN", "")

	// A fake engine that streams a reply.
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("the engine should be able to flush")
			return
		}
		for _, chunk := range []string{"data: one\n\n", "data: two\n\n"} {
			fmt.Fprint(w, chunk)
			flusher.Flush()
		}
	}))
	defer engine.Close()
	_, enginePortStr, _ := net.SplitHostPort(strings.TrimPrefix(engine.URL, "http://"))
	enginePort := 0
	fmt.Sscan(enginePortStr, &enginePort)

	// A fake daemon reporting one running engine instance.
	const instanceID = "engine-1"
	engineStatus := daemon.StatusResponse{
		InstanceID: instanceID,
		State:      string(daemon.StateRunning),
		Model:      "qwen3-27b",
		Engine:     &daemon.EngineEndpoint{Port: enginePort},
	}
	daemonMux := http.NewServeMux()
	daemonMux.HandleFunc("GET /v1/engines", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"instances": []any{engineStatus}})
	})
	daemonMux.HandleFunc("GET /v1/engines/{instanceId}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("instanceId") != instanceID {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(engineStatus)
	})
	daemonSrv := httptest.NewServer(daemonMux)
	defer daemonSrv.Close()

	nodeHost, nodePort, _ := net.SplitHostPort(strings.TrimPrefix(daemonSrv.URL, "http://"))
	dir := t.TempDir()
	fleetFileIn(t, dir, fmt.Sprintf("nodes:\n  - name: gpu-box\n    host: %s\n    port: %s\n", nodeHost, nodePort))
	t.Chdir(dir)

	h, _, _, err := buildGatewayHandler("", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	status, body := invokeLambda(t, h, lambdaRequest("POST", "/v1/chat/completions",
		map[string]string{"content-type": "application/json"},
		`{"model": "qwen3-27b", "stream": true}`))
	if status != http.StatusOK {
		t.Errorf("a streamed completion should be answered 200, got %d (body: %s)", status, body)
	}
	if !strings.Contains(body, "data: one") || !strings.Contains(body, "data: two") {
		t.Errorf("the stream should pass through the adapter, got: %s", body)
	}
}

// A missing fleet file fails the Lambda path the same way the foreground
// path does, before anything is served.
func TestLambdaFailsWithoutAFleetFile(t *testing.T) {
	t.Chdir(t.TempDir())
	_, _, _, err := buildGatewayHandler("", "", "", 0)
	if err == nil {
		t.Fatal("a gateway with no fleet file should fail")
	}
	if !strings.Contains(err.Error(), "fleet.yaml") {
		t.Errorf("the failure should name the expected path, got: %v", err)
	}
}

// A fleet file naming a token variable set nowhere fails at cold start —
// the same refusal the foreground path makes — rather than listening and
// failing per request.
func TestLambdaFailsOnAnUnsetTokenVariable(t *testing.T) {
	isolateConfig(t)
	t.Setenv("SPINLOOP_API_TOKEN", "")
	dir := t.TempDir()
	fleetFileIn(t, dir, "nodes:\n  - name: gated\n    host: 127.0.0.1\n    port: 14242\n    tokenEnv: GW_NODE_TOKEN_UNSET\n")
	t.Chdir(dir)

	_, _, _, err := buildGatewayHandler("", "", "", 0)
	if err == nil {
		t.Fatal("an unset token variable should fail the gateway at startup")
	}
	for _, want := range []string{"gated", "GW_NODE_TOKEN_UNSET"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure should name %q, got: %v", want, err)
		}
	}
}

// The Lambda runtime invokes the binary with no arguments and no command
// name: run() must dispatch to the Lambda gateway before the command tree is
// built — otherwise the binary prints the help text and exits non-zero. A
// startup failure therefore surfaces as the handler's error, never the help.
func TestRunDispatchesToTheLambdaGatewayBeforeTheTree(t *testing.T) {
	isolateConfig(t)
	t.Setenv("SPINLOOP_LAMBDA", "1")
	t.Setenv("SPINLOOP_API_TOKEN", "")
	// The runtime passes no fleet path: point it at a missing one so the
	// handler fails fast, naming the expected path.
	t.Setenv("SPINLOOP_FLEET_PATH", filepath.Join(t.TempDir(), "fleet.yaml"))

	err := run([]string{})
	if err == nil {
		t.Fatal("the Lambda entrypoint should fail the same way the foreground gateway does")
	}
	if strings.Contains(err.Error(), "Usage:") {
		t.Errorf("the Lambda entrypoint should not print the command tree's help, got: %v", err)
	}
	if !strings.Contains(err.Error(), "fleet.yaml") {
		t.Errorf("the failure should name the fleet file it expected, got: %v", err)
	}
}
