package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/gateway"
)

// The gateway starts with the fleet file it serves and answers, and its
// banner names the address a fleet file's gateway section puts in.
func TestGatewayStartsAndAnswers(t *testing.T) {
	isolateConfig(t)
	t.Setenv("SPINLOOP_API_TOKEN", "")
	node := newRoutableNode(t, "qwen3-27b", true, 300)
	dir := t.TempDir()
	fleetFileIn(t, dir, "nodes:\n"+node.entry("gpu-box"))
	t.Chdir(dir)

	var srv *http.Server
	var ln net.Listener
	out := captureStdout(t, func() {
		var err error
		srv, ln, err = newGatewayServer("", "127.0.0.1:0", "", "", 0, "")
		if err != nil {
			t.Fatal(err)
		}
	})
	defer ln.Close()
	go srv.Serve(ln)

	port := ln.Addr().(*net.TCPAddr).Port
	if !strings.Contains(out, "http://127.0.0.1:"+fmt.Sprint(port)) {
		t.Errorf("the banner should name the address to put in the fleet file's gateway section, got:\n%s", out)
	}

	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
	if err != nil {
		t.Fatalf("health: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("health answered %d", resp.StatusCode)
	}

	// The printed address is the one the fleet file's gateway section names:
	// asking it for the fleet's models gets the running node's.
	resp, err = client.Get(fmt.Sprintf("http://127.0.0.1:%d/v1/models", port))
	if err != nil {
		t.Fatalf("models: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("models answered %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "qwen3-27b") {
		t.Errorf("the running node's model should be listed, got: %s", body)
	}
}

// A missing fleet file fails naming the expected path, and nothing listens.
func TestGatewayFailsWithoutAFleetFile(t *testing.T) {
	t.Chdir(t.TempDir())
	_, ln, err := newGatewayServer("", "127.0.0.1:0", "", "", 0, "")
	if err == nil {
		t.Fatal("a gateway with no fleet file should fail")
	}
	if ln != nil {
		t.Error("a failing gateway opened a listener")
	}
	if !strings.Contains(err.Error(), "fleet.yaml") {
		t.Errorf("the failure should name the expected path, got: %v", err)
	}
}

// A fleet file naming a token variable set nowhere fails at startup, naming
// the node and the variable, rather than listening and failing per request.
func TestGatewayFailsOnAnUnsetTokenVariable(t *testing.T) {
	dir := t.TempDir()
	fleetFileIn(t, dir, "nodes:\n  - name: gated\n    host: 127.0.0.1\n    port: 14242\n    tokenEnv: GW_NODE_TOKEN_UNSET\n")
	t.Chdir(dir)

	_, ln, err := newGatewayServer("", "127.0.0.1:0", "", "", 0, "")
	if err == nil {
		t.Fatal("an unset token variable should fail the gateway at startup")
	}
	if ln != nil {
		t.Error("a failing gateway opened a listener")
	}
	for _, want := range []string{"gated", "GW_NODE_TOKEN_UNSET"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure should name %q, got: %v", want, err)
		}
	}
}

// A cloud node's key is read from the control plane, so a fleet file whose
// cloud nodes name no key variable — and that declares no apiKeyEnv — starts.
func TestGatewayStartsWithCloudNodesNamingNoKey(t *testing.T) {
	isolateConfig(t)
	t.Setenv("SPINLOOP_API_TOKEN", "")
	dir := t.TempDir()
	fleetFileIn(t, dir, "nodes:\n  - name: dev-1\n    kind: cloud\n  - name: dev-4\n    kind: cloud\n")
	t.Chdir(dir)

	var ln net.Listener
	captureStdout(t, func() {
		var err error
		if _, ln, err = newGatewayServer("", "127.0.0.1:0", "", "", 0, ""); err != nil {
			t.Fatalf("a cloud fleet naming no key should start, got: %v", err)
		}
	})
	ln.Close()
}

// A key variable that is named but set nowhere still fails startup, naming
// the variable, even though the key would normally come from the plane.
func TestGatewayFailsOnAnUnsetCloudKeyVariable(t *testing.T) {
	isolateConfig(t)
	t.Setenv("SPINLOOP_API_TOKEN", "")
	dir := t.TempDir()
	fleetFileIn(t, dir, "apiKeyEnv: GW_CLOUD_KEY_UNSET\nnodes:\n  - name: dev-1\n    kind: cloud\n")
	t.Chdir(dir)

	_, ln, err := newGatewayServer("", "127.0.0.1:0", "", "", 0, "")
	if err == nil {
		ln.Close()
		t.Fatal("an unset apiKeyEnv should fail the gateway at startup")
	}
	if !strings.Contains(err.Error(), "GW_CLOUD_KEY_UNSET") {
		t.Errorf("the failure should name the variable, got: %v", err)
	}
}

// Two token sources at once is a conflict, resolved the way the daemon's is.
func TestGatewayTokenSourcesConflict(t *testing.T) {
	dir := t.TempDir()
	fleetFileIn(t, dir, "nodes:\n  - name: n\n    host: 127.0.0.1\n    port: 14242\n")
	t.Chdir(dir)

	tokenFile := filepath.Join(t.TempDir(), "token")
	mustWrite(t, tokenFile, "from-file\n")
	_, _, err := newGatewayServer("", "127.0.0.1:0", "literal", tokenFile, 0, "")
	if err == nil {
		t.Fatal("two token sources should be a conflict")
	}
	if !strings.Contains(err.Error(), "both given") {
		t.Errorf("the conflict should name both sources, got: %v", err)
	}
}

// A tokenless non-loopback listen is refused at startup, naming every way a
// token can be supplied.
func TestGatewayRefusesTokenlessNonLoopback(t *testing.T) {
	dir := t.TempDir()
	fleetFileIn(t, dir, "nodes:\n  - name: n\n    host: 127.0.0.1\n    port: 14242\n")
	t.Chdir(dir)
	t.Setenv("SPINLOOP_API_TOKEN", "")

	_, ln, err := newGatewayServer("", "0.0.0.0:0", "", "", 0, "")
	if err == nil {
		t.Fatal("a tokenless non-loopback gateway should refuse to start")
	}
	if ln != nil {
		t.Error("a refusing gateway opened a listener")
	}
	for _, want := range []string{"--api-token-file", "SPINLOOP_API_TOKEN", "--api-token"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal should name %q, got: %v", want, err)
		}
	}
}

func TestGatewayListenAddr(t *testing.T) {
	tests := []struct {
		name     string
		listen   string
		explicit bool
		loopback bool
		want     string
		wantErr  bool
	}{
		{name: "neither", listen: gateway.DefaultListen, want: gateway.DefaultListen},
		{name: "typed address alone", listen: "10.0.0.5:9999", explicit: true, want: "10.0.0.5:9999"},
		{name: "loopback replaces the default", listen: gateway.DefaultListen, loopback: true, want: gateway.LoopbackListen},
		{name: "loopback and a typed address conflict", listen: "10.0.0.5:9999", explicit: true, loopback: true, wantErr: true},
		{name: "loopback and the repeated default conflict", listen: gateway.DefaultListen, explicit: true, loopback: true, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := gatewayListenAddr(tt.listen, tt.explicit, tt.loopback)
			if (err != nil) != tt.wantErr {
				t.Fatalf("gatewayListenAddr(%q, %v, %v) error = %v, wantErr %v", tt.listen, tt.explicit, tt.loopback, err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.want {
				t.Fatalf("gatewayListenAddr = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestCmdGateway_LoopbackConflictsWithExplicitListen covers the rule through
// the real flag parsing, so the -l spelling and a --listen typed to the
// default's own value are both counted as explicit. The conflict is detected
// by fs.Changed, which is order-independent — the last case types the address
// first, pinning that a sequential rewrite can't make the rule depend on flag
// position.
func TestCmdGateway_LoopbackConflictsWithExplicitListen(t *testing.T) {
	for _, args := range [][]string{
		{"--loopback", "--listen", "127.0.0.1:0"},
		{"--loopback", "--listen", gateway.DefaultListen},
		{"-l", "--listen", gateway.DefaultListen},
		{"--listen", "127.0.0.1:0", "--loopback"},
	} {
		isolateConfig(t)
		t.Setenv("SPINLOOP_API_TOKEN", "")
		t.Chdir(t.TempDir())
		err := cmdGateway(args)
		if err == nil || !strings.Contains(err.Error(), "--loopback") || !strings.Contains(err.Error(), "--listen") {
			t.Fatalf("cmdGateway(%v) = %v, want a conflict naming both flags", args, err)
		}
	}
}

// TestCmdGateway_LoopbackBindsLoopback checks the shorthand end to end: the
// gateway binds gateway.LoopbackListen and answers unauthenticated, because a
// loopback listen needs no token. The port is fixed, so the test declines
// rather than fights one — a developer in this repo often has a real gateway
// on it, and the rest of the suite never binds a fixed port for the same
// reason.
func TestCmdGateway_LoopbackBindsLoopback(t *testing.T) {
	probe, err := net.DialTimeout("tcp", gateway.LoopbackListen, 500*time.Millisecond)
	if err == nil {
		probe.Close()
		t.Skipf("%s is taken", gateway.LoopbackListen)
	}
	isolateConfig(t)
	t.Setenv("SPINLOOP_API_TOKEN", "")
	node := newRoutableNode(t, "qwen3-27b", true, 300)
	dir := t.TempDir()
	fleetFileIn(t, dir, "nodes:\n"+node.entry("gpu-box"))
	t.Chdir(dir)

	// The banner goes to stdout; wait for it the way the daemon test waits
	// for its stderr record.
	out := filepath.Join(t.TempDir(), "stdout")
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = f
	t.Cleanup(func() {
		os.Stdout = old
		f.Close()
	})

	done := make(chan error, 1)
	go func() { done <- cmdGateway([]string{"--loopback"}) }()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(out)
		if strings.Contains(string(data), "listening on "+gateway.LoopbackListen) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	data, _ := os.ReadFile(out)
	if !strings.Contains(string(data), "listening on "+gateway.LoopbackListen) {
		t.Fatalf("gateway --loopback did not bind %s; stdout so far:\n%s", gateway.LoopbackListen, data)
	}

	// No token was configured anywhere: an unauthenticated health answers.
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + gateway.LoopbackListen + "/health")
	if err != nil {
		t.Fatalf("health: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unauthenticated health answered %d, want 200", resp.StatusCode)
	}

	interruptSelf(t)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("gateway exited with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("gateway did not exit on SIGINT")
	}
}

func TestFleetURL(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:4000":   "http://127.0.0.1:4000",
		"gw.internal:4000": "http://gw.internal:4000",
		":4000":            "http://<this-machine>:4000",
		"0.0.0.0:4000":     "http://<this-machine>:4000",
		"[::]:4000":        "http://<this-machine>:4000",
	}
	for got, want := range cases {
		if url := fleetURL(got); url != want {
			t.Errorf("fleetURL(%q) = %q, want %q", got, url, want)
		}
	}
}

func TestGatewayRefusesANonPositiveRequestLimit(t *testing.T) {
	err := cmdGateway([]string{"--max-request-bytes", "0"})
	if err == nil || !strings.Contains(err.Error(), "--max-request-bytes") {
		t.Fatalf("got %v, want an error naming --max-request-bytes", err)
	}
}

// --- the default model ------------------------------------------------------

// answeringNode stands up a daemon and a live engine for one model: the daemon
// reports the node running `model` on the engine's port, and the engine answers
// every completion with the body it read, captured for the caller to check.
func answeringNode(t *testing.T, model string) (host string, port int, gotBody func() string) {
	t.Helper()
	var mu sync.Mutex
	var lastBody string
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		lastBody = string(body)
		mu.Unlock()
		fmt.Fprint(w, `{"ok":true}`)
	}))
	t.Cleanup(engine.Close)
	_, enginePortStr, _ := net.SplitHostPort(strings.TrimPrefix(engine.URL, "http://"))
	enginePort, _ := strconv.Atoi(enginePortStr)

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/status", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(daemon.StatusResponse{
			State:  string(daemon.StateRunning),
			Model:  model,
			Engine: &daemon.EngineEndpoint{Port: enginePort},
		})
	})
	daemonSrv := httptest.NewServer(mux)
	t.Cleanup(daemonSrv.Close)
	host, portStr, err := net.SplitHostPort(strings.TrimPrefix(daemonSrv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err = strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	return host, port, func() string {
		mu.Lock()
		defer mu.Unlock()
		return lastBody
	}
}

// completionThrough builds the gateway over the working directory's fleet file
// and sends one model-less completion, returning the reply.
func completionThrough(t *testing.T, h *gateway.Handler) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://gw/v1/chat/completions",
		strings.NewReader(`{"messages":[]}`)))
	return rec
}

// The default model reaches the gateway's serving: a model-less request is
// answered with the file's section's default, its body filled.
func TestGatewayServesTheDefaultFromTheFile(t *testing.T) {
	isolateConfig(t)
	t.Setenv("SPINLOOP_API_TOKEN", "")
	host, port, gotBody := answeringNode(t, "qwen3-27b")
	dir := t.TempDir()
	fleetFileIn(t, dir, fmt.Sprintf(
		"nodes:\n  - name: gpu-box\n    host: %s\n    port: %d\ngateway:\n  url: http://gw.internal:4000\n  defaultModel: qwen3-27b\n", host, port))
	t.Chdir(dir)

	h, _, _, err := buildGatewayHandler("", "", "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	rec := completionThrough(t, h)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d, body %s", rec.Code, rec.Body.String())
	}
	if body := gotBody(); !strings.Contains(body, `"model":"qwen3-27b"`) {
		t.Errorf("the engine's body was not filled with the default: %s", body)
	}
}

// The flag wins over the file: the node serving the flag's model answers the
// model-less request, though the file names a different default.
func TestGatewayFlagWinsOverTheFile(t *testing.T) {
	isolateConfig(t)
	t.Setenv("SPINLOOP_API_TOKEN", "")
	host, port, gotBody := answeringNode(t, "qwen3-27b")
	dir := t.TempDir()
	fleetFileIn(t, dir, fmt.Sprintf(
		"nodes:\n  - name: gpu-box\n    host: %s\n    port: %d\ngateway:\n  url: http://gw.internal:4000\n  defaultModel: other-model\n", host, port))
	t.Chdir(dir)

	h, _, _, err := buildGatewayHandler("", "", "", 0, "qwen3-27b")
	if err != nil {
		t.Fatal(err)
	}
	rec := completionThrough(t, h)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d, body %s", rec.Code, rec.Body.String())
	}
	if body := gotBody(); !strings.Contains(body, `"model":"qwen3-27b"`) {
		t.Errorf("the engine's body was not filled with the flag's model: %s", body)
	}
}

// Neither the flag nor the file names a default: the model-less request is
// still refused, as it has always been.
func TestGatewayWithNoDefaultStillRefuses(t *testing.T) {
	isolateConfig(t)
	t.Setenv("SPINLOOP_API_TOKEN", "")
	host, port, _ := answeringNode(t, "qwen3-27b")
	dir := t.TempDir()
	fleetFileIn(t, dir, fmt.Sprintf(
		"nodes:\n  - name: gpu-box\n    host: %s\n    port: %d\ngateway:\n  url: http://gw.internal:4000\n", host, port))
	t.Chdir(dir)

	h, _, _, err := buildGatewayHandler("", "", "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	rec := completionThrough(t, h)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("HTTP %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "no model") {
		t.Errorf("the refusal should say the request names no model: %s", rec.Body.String())
	}
}

// The resolution itself: the flag when given, the file's section when it names
// one, and none when neither does.
func TestGatewayDefaultModelResolution(t *testing.T) {
	withSection := &fleet.Config{Gateway: &fleet.GatewayConfig{URL: "http://gw", DefaultModel: "file-model"}}
	if got := gatewayDefaultModel("flag-model", withSection); got != "flag-model" {
		t.Errorf("the flag should win over the file, got %q", got)
	}
	if got := gatewayDefaultModel("", withSection); got != "file-model" {
		t.Errorf("the file's section should serve with no flag, got %q", got)
	}
	if got := gatewayDefaultModel("", &fleet.Config{}); got != "" {
		t.Errorf("a file with no gateway section should resolve none, got %q", got)
	}
	if got := gatewayDefaultModel("", nil); got != "" {
		t.Errorf("no file should resolve none, got %q", got)
	}
}

// The banner names the default model in force, so an operator sees what a
// model-less request will be answered with — the flag's over the file's, and
// no line at all when nothing is declared.
func TestGatewayBannerNamesTheDefaultModel(t *testing.T) {
	cases := []struct {
		name    string
		section string
		flag    string
		want    string
	}{
		{"the file's default", "  defaultModel: qwen3-27b\n", "", "Default model qwen3-27b"},
		{"the flag's default", "  defaultModel: qwen3-27b\n", "flag-model", "Default model flag-model"},
		{"no default", "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateConfig(t)
			t.Setenv("SPINLOOP_API_TOKEN", "")
			dir := t.TempDir()
			fleetFileIn(t, dir, "nodes:\n  - name: n\n    host: 127.0.0.1\n    port: 14242\ngateway:\n  url: http://gw.internal:4000\n"+tc.section)
			t.Chdir(dir)

			var ln net.Listener
			out := captureStdout(t, func() {
				var err error
				_, ln, err = newGatewayServer("", "127.0.0.1:0", "", "", 0, tc.flag)
				if err != nil {
					t.Fatal(err)
				}
			})
			ln.Close()
			if tc.want == "" {
				if strings.Contains(out, "Default model") {
					t.Errorf("the banner should name no default model, got:\n%s", out)
				}
				return
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("the banner should name %q, got:\n%s", tc.want, out)
			}
		})
	}
}
