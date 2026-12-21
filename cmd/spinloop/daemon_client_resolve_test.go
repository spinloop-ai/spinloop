package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/config"
	"github.com/spinloop-ai/spinloop/internal/daemon"
)

type daemonStartCapture struct {
	mu      sync.Mutex
	request daemon.StartRequest
	auth    string
}

func (c *daemonStartCapture) set(request daemon.StartRequest, auth string) {
	c.mu.Lock()
	c.request, c.auth = request, auth
	c.mu.Unlock()
}

func (c *daemonStartCapture) get() (daemon.StartRequest, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.request, c.auth
}

func daemonStartServer(t *testing.T, capture *daemonStartCapture) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request daemon.StartRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode start: %v", err)
		}
		capture.set(request, r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"state":"running","instanceId":"engine-1"}`))
	}))
	t.Cleanup(server.Close)
	return server
}

func TestDaemonClientCredentialEnvironmentPrecedence(t *testing.T) {
	tests := []struct {
		name       string
		processKey string
		processTok string
		envKey     string
		envTok     string
		wantKey    string
		wantToken  string
	}{
		{name: "process beats dotenv", processKey: "process-key", processTok: "process-token", wantKey: "process-key", wantToken: "process-token"},
		{name: "dotenv fills gaps", wantKey: "dotenv-key", wantToken: "dotenv-token"},
		{name: "ENV beats both", processKey: "process-key", processTok: "process-token", envKey: "env-key", envTok: "env-token", wantKey: "env-key", wantToken: "env-token"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			isolateConfig(t)
			configDir := t.TempDir()
			t.Setenv(config.DirEnvVar, configDir)
			t.Setenv("ENGINE_KEY", test.processKey)
			t.Setenv(daemon.TokenEnvVar, test.processTok)
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, ".env"), "ENGINE_KEY=dotenv-key\nSPINLOOP_API_TOKEN=dotenv-token\n")
			body := "PROVIDER llamacpp\nMODEL org/model\n"
			if test.envKey != "" {
				body += "ENV ENGINE_KEY=" + test.envKey + "\nENV SPINLOOP_API_TOKEN=" + test.envTok + "\n"
			}
			source := daemonClientWriteSpinloop(t, dir, body)
			daemonClientRegisterAlias(t, "matrix", source)
			capture := &daemonStartCapture{}
			server := daemonStartServer(t, capture)
			_, err := rootExec(t, "daemon-client", "start", "matrix", "--daemon-url", server.URL, "--engine-key-env", "ENGINE_KEY")
			if err != nil {
				t.Fatal(err)
			}
			request, auth := capture.get()
			if request.EngineAPIKey != test.wantKey || auth != "Bearer "+test.wantToken {
				t.Fatalf("key/auth = %q/%q, want %q/%q", request.EngineAPIKey, auth, test.wantKey, test.wantToken)
			}
			if got := os.Getenv("ENGINE_KEY"); got != test.processKey {
				t.Fatalf("process engine key was not restored: %q", got)
			}
			if got := os.Getenv(config.DirEnvVar); got != configDir {
				t.Fatalf("config directory = %q, want %q", got, configDir)
			}
		})
	}
}

func TestDaemonClientLiteralCredentialLayersAreCanonicalAndScrubbed(t *testing.T) {
	tests := []struct {
		name     string
		spinloop string
		preset   string
		wantKey  string
	}{
		{
			name:     "later PARAM replaces preset api-key",
			spinloop: "PROVIDER llamacpp\nMODEL org/model\nPRESET preset.ini\nPARAM api-key = param-secret\n",
			preset:   "[*]\napi-key = preset-secret\n[model]\nhf = org/model:Q4\nctx-size = 4096\n",
			wantKey:  "param-secret",
		},
		{
			name:     "llamacpp hft canonicalises to hf-token",
			spinloop: "PROVIDER llamacpp\nMODEL org/model\nPRESET preset.ini\nPARAM hf-token = param-hf\n",
			preset:   "[*]\nhft = preset-hf\n[model]\nhf = org/model:Q4\nctx-size = 4096\n",
			wantKey:  "param-hf",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			isolateConfig(t)
			configDir := t.TempDir()
			t.Setenv(config.DirEnvVar, configDir)
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, "preset.ini"), test.preset)
			source := daemonClientWriteSpinloop(t, dir, test.spinloop)
			daemonClientRegisterAlias(t, "literal", source)
			capture := &daemonStartCapture{}
			server := daemonStartServer(t, capture)
			out, err := rootExec(t, "daemon-client", "start", "literal", "--daemon-url", server.URL)
			if err != nil {
				t.Fatal(err)
			}
			request, _ := capture.get()
			if request.EngineAPIKey != test.wantKey {
				t.Fatalf("engine key = %q, want %q", request.EngineAPIKey, test.wantKey)
			}
			for _, arg := range request.ServeArgs {
				if strings.Contains(arg, "api-key") || strings.Contains(arg, "hf-token") || strings.Contains(arg, "preset-secret") || strings.Contains(arg, test.wantKey) {
					t.Errorf("credential reached serve args: %q", arg)
				}
			}
			if strings.Contains(out, test.wantKey) {
				t.Fatalf("stdout contains engine key: %s", out)
			}
		})
	}
}

func TestDaemonClientRunnerContextDialects(t *testing.T) {
	tests := []struct {
		runner   string
		modelKey string
		context  string
		flag     string
		want     int
	}{
		{runner: "vllm", modelKey: "hf-repo", context: "max-model-len = 32768", flag: "--max-model-len", want: 32768},
		{runner: "mtplx", modelKey: "model", context: "context-window = 16384", flag: "--context-window", want: 16384},
	}
	for _, test := range tests {
		t.Run(test.runner, func(t *testing.T) {
			isolateConfig(t)
			configDir := t.TempDir()
			t.Setenv(config.DirEnvVar, configDir)
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, "preset.ini"), "[model]\n"+test.modelKey+" = org/model\n"+test.context+"\n")
			source := daemonClientWriteSpinloop(t, dir, "PROVIDER "+test.runner+"\nPRESET preset.ini\n")
			daemonClientRegisterAlias(t, "dialect", source)
			capture := &daemonStartCapture{}
			server := daemonStartServer(t, capture)
			_, err := rootExec(t, "daemon-client", "start", "dialect", "--daemon-url", server.URL)
			if err != nil {
				t.Fatal(err)
			}
			request, _ := capture.get()
			if request.ContextSize != test.want {
				t.Fatalf("context = %d, want %d", request.ContextSize, test.want)
			}
			engine, err := engineFor(test.runner)
			if err != nil {
				t.Fatal(err)
			}
			argv, err := argvFromDeployConfig(engine, request.DeployConfig)
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			wantValue := strconv.Itoa(test.want)
			for i, arg := range argv {
				if arg == test.flag {
					count++
					if i+1 >= len(argv) || argv[i+1] != wantValue {
						t.Errorf("context flag has wrong value: %v", argv)
					}
				}
			}
			if count != 1 {
				t.Fatalf("argv has %d %s flags: %v", count, test.flag, argv)
			}
		})
	}
}

func TestDaemonClientReadsSourceAndPresetOnce(t *testing.T) {
	isolateConfig(t)
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	var sourceRequests, presetRequests atomic.Int32
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Spinloop":
			sourceRequests.Add(1)
			_, _ = w.Write([]byte("PROVIDER llamacpp\nMODEL org/first\nPRESET " + server.URL + "/preset.ini\n"))
		case "/preset.ini":
			presetRequests.Add(1)
			_, _ = w.Write([]byte("[model]\nhf = org/from-preset\nctx-size = 4096\napi-key = snapshot-secret\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	capture := &daemonStartCapture{}
	daemonServer := daemonStartServer(t, capture)
	_, err := rootExec(t, "daemon-client", "start", server.URL+"/Spinloop", "--daemon-url", daemonServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	if sourceRequests.Load() != 1 || presetRequests.Load() != 1 {
		t.Fatalf("source fetches = %d, preset fetches = %d", sourceRequests.Load(), presetRequests.Load())
	}
	request, _ := capture.get()
	if request.ModelID != "org/first" || request.EngineAPIKey != "snapshot-secret" {
		t.Fatalf("request = %+v", request)
	}
}

func TestDaemonClientExplicitConfigDirectorySurvivesEnvironmentLayers(t *testing.T) {
	isolateConfig(t)
	original := t.TempDir()
	other := t.TempDir()
	t.Setenv(config.DirEnvVar, original)
	originalSource := daemonClientWriteSpinloop(t, t.TempDir(), "PROVIDER llamacpp\nMODEL org/original\n")
	otherSource := daemonClientWriteSpinloop(t, t.TempDir(), "PROVIDER llamacpp\nMODEL org/other\n")
	daemonClientRegisterAlias(t, "chosen", originalSource)
	// Register the same name in the other registry directly, so a file layer
	// redirect would be observable if it were honoured.
	t.Setenv(config.DirEnvVar, other)
	daemonClientRegisterAlias(t, "chosen", otherSource)
	t.Setenv(config.DirEnvVar, original)
	dir := filepath.Dir(originalSource)
	mustWrite(t, filepath.Join(dir, ".env"), "SPINLOOP_CONFIG_DIR="+other+"\n")
	mustWrite(t, originalSource, "PROVIDER llamacpp\nMODEL org/original\nENV SPINLOOP_CONFIG_DIR="+other+"\n")
	capture := &daemonStartCapture{}
	server := daemonStartServer(t, capture)
	_, err := rootExec(t, "daemon-client", "start", "chosen", "--daemon-url", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	request, _ := capture.get()
	if request.ModelID != "org/original" {
		t.Fatalf("model = %q, want original registry's model", request.ModelID)
	}
	if got := os.Getenv(config.DirEnvVar); got != original {
		t.Fatalf("config directory = %q, want %q", got, original)
	}
}

func TestDaemonClientStartUsesSPINLOOP_ALIAS(t *testing.T) {
	isolateConfig(t)
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	source := daemonClientWriteSpinloop(t, t.TempDir(), "PROVIDER llamacpp\nMODEL org/from-environment-alias\n")
	daemonClientRegisterAlias(t, "environment-alias", source)
	t.Setenv("SPINLOOP_ALIAS", "environment-alias")
	capture := &daemonStartCapture{}
	server := daemonStartServer(t, capture)
	_, err := rootExec(t, "daemon-client", "start", "--daemon-url", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	request, _ := capture.get()
	if request.ModelID != "org/from-environment-alias" {
		t.Fatalf("model = %q", request.ModelID)
	}
}

func TestDaemonClientRejectsAmbiguousOrMissingTokenSources(t *testing.T) {
	isolateConfig(t)
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	tokenFile := filepath.Join(t.TempDir(), "token")
	mustWrite(t, tokenFile, "secret")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
	}))
	defer server.Close()
	_, err := rootExec(t, "daemon-client", "list", "--daemon-url", server.URL, "--api-token-file", tokenFile, "--token-env", "TOKEN")
	if err == nil || !strings.Contains(err.Error(), "ambiguous") || requests.Load() != 0 {
		t.Fatalf("ambiguous sources: err=%v requests=%d", err, requests.Load())
	}
	_, err = rootExec(t, "daemon-client", "list", "--daemon-url", server.URL, "--token-env", "NOT-A-VARIABLE")
	if err == nil || !strings.Contains(err.Error(), "invalid") || requests.Load() != 0 {
		t.Fatalf("invalid variable: err=%v requests=%d", err, requests.Load())
	}
	_, err = rootExec(t, "daemon-client", "list", "--daemon-url", server.URL, "--api-token-file", filepath.Join(t.TempDir(), "missing"))
	if err == nil || !strings.Contains(err.Error(), "could not read") || requests.Load() != 0 {
		t.Fatalf("missing token file: err=%v requests=%d", err, requests.Load())
	}
}

func TestDaemonClientTokenCannotEnterDeployFields(t *testing.T) {
	isolateConfig(t)
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	const secret = "daemon-token-in-model"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
	}))
	defer server.Close()
	source := daemonClientWriteSpinloop(t, t.TempDir(), "PROVIDER llamacpp\nMODEL $SPINLOOP_API_TOKEN\nENV SPINLOOP_API_TOKEN="+secret+"\n")
	daemonClientRegisterAlias(t, "token-in-model", source)
	_, err := rootExec(t, "daemon-client", "start", "token-in-model", "--daemon-url", server.URL)
	if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "deploy fields") {
		t.Fatalf("error = %v", err)
	}
	if requests.Load() != 0 {
		t.Fatalf("token-bearing deploy made %d requests", requests.Load())
	}
}

func TestDaemonClientParseFailureDoesNotEchoSourceSecret(t *testing.T) {
	isolateConfig(t)
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	const secret = "source-secret-must-not-appear"
	source := daemonClientWriteSpinloop(t, t.TempDir(), "PROVIDER llamacpp\nMODEL org/model\nUNKNOWN "+secret+"\n")
	daemonClientRegisterAlias(t, "broken", source)
	_, err := rootExec(t, "daemon-client", "start", "broken")
	if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "could not parse") {
		t.Fatalf("error = %v", err)
	}
}
