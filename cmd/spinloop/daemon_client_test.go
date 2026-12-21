package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/config"
	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/daemonclient"
)

func daemonClientRegisterAlias(t *testing.T, name, target string) {
	t.Helper()
	if err := config.Update(func(file *config.File) error {
		file.SetAlias(name, target)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func daemonClientWriteSpinloop(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, spinloopDefaultFileForTest())
	mustWrite(t, path, body)
	return path
}

func spinloopDefaultFileForTest() string { return "Spinloop" }

func TestDaemonClientListDecodesOnlyDaemonResponse(t *testing.T) {
	isolateConfig(t)
	const secret = "daemon-token-must-not-leak"
	t.Setenv("DAEMON_TOKEN", secret)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/engines" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+secret {
			t.Errorf("Authorization = %q", got)
		}
		_, _ = w.Write([]byte(`{"instances":[{"state":"running","instanceId":"engine-1","model":"org/model"}],"token":"` + secret + `"}`))
	}))
	defer server.Close()

	out, err := rootExec(t, "daemon-client", "list", "--daemon-url", server.URL, "--token-env", "DAEMON_TOKEN")
	if err != nil {
		t.Fatal(err)
	}
	var response daemonclient.EngineListResponse
	if err := json.Unmarshal([]byte(out), &response); err != nil {
		t.Fatalf("output is not daemon JSON: %v\n%s", err, out)
	}
	if len(response.Instances) != 1 || response.Instances[0].InstanceID != "engine-1" {
		t.Fatalf("response = %+v", response)
	}
	if strings.Contains(out, secret) || strings.Contains(out, "token") {
		t.Fatalf("response leaked unknown fields: %s", out)
	}
}

func TestDaemonClientMetricsAndStopRequireExplicitInstance(t *testing.T) {
	isolateConfig(t)
	t.Setenv("DAEMON_TOKEN", "read-token")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/v1/engines" {
			_, _ = w.Write([]byte(`{"instances":[{"state":"running","instanceId":"engine-9"}]}`))
			return
		}
		if r.URL.Path == "/v1/stop" {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode stop: %v", err)
			}
			if body["instanceId"] != "engine-9" || body["all"] == true {
				t.Errorf("stop body = %#v", body)
			}
			_, _ = w.Write([]byte(`{"state":"stopped","instanceId":"engine-9"}`))
			return
		}
		_, _ = w.Write([]byte(`{"state":"running","instanceId":"engine-9","tokens":{"running":1}}`))
	}))
	defer server.Close()

	for _, operation := range []string{"metrics", "stop"} {
		before := requests.Load()
		_, err := rootExec(t, "daemon-client", operation, "--daemon-url", server.URL)
		if err == nil || !strings.Contains(err.Error(), "instance ID") {
			t.Errorf("%s without instance ID: %v", operation, err)
		}
		if requests.Load() != before {
			t.Errorf("%s without instance ID made a request", operation)
		}
	}
	before := requests.Load()
	_, err := rootExec(t, "daemon-client", "stop", "--daemon-url", server.URL, "--all")
	if err == nil || requests.Load() != before {
		t.Errorf("stop --all was not rejected before I/O: err=%v requests=%d", err, requests.Load()-before)
	}

	out, err := rootExec(t, "daemon-client", "metrics", "--daemon-url", server.URL, "--instance-id", "engine-9", "--token-env", "DAEMON_TOKEN")
	if err != nil {
		t.Fatal(err)
	}
	var metrics daemonclient.MetricsResponse
	if err := json.Unmarshal([]byte(out), &metrics); err != nil || metrics.InstanceID != "engine-9" {
		t.Fatalf("metrics response = %+v, err = %v", metrics, err)
	}
	out, err = rootExec(t, "daemon-client", "stop", "--daemon-url", server.URL, "--instance-id", "engine-9", "--token-env", "DAEMON_TOKEN")
	if err != nil {
		t.Fatal(err)
	}
	var stopped daemonclient.StopResponse
	if err := json.Unmarshal([]byte(out), &stopped); err != nil || stopped.InstanceID != "engine-9" {
		t.Fatalf("stop response = %+v, err = %v", stopped, err)
	}
}

func TestDaemonClientNonLoopbackRequiresAuthentication(t *testing.T) {
	isolateConfig(t)
	t.Setenv(daemon.TokenEnvVar, "")
	_, err := rootExec(t, "daemon-client", "list", "--daemon-url", "http://192.0.2.1:4242")
	if err == nil || !strings.Contains(err.Error(), "authentication") {
		t.Fatalf("error = %v", err)
	}
}

func TestDaemonClientDaemonErrorIsSanitised(t *testing.T) {
	isolateConfig(t)
	const secret = "secret-that-must-not-appear"
	t.Setenv("DAEMON_TOKEN", secret)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"` + secret + `"}`))
	}))
	defer server.Close()
	out, err := rootExec(t, "daemon-client", "list", "--daemon-url", server.URL, "--token-env", "DAEMON_TOKEN")
	if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("error = %v", err)
	}
	if out != "" {
		t.Fatalf("failure wrote stdout: %q", out)
	}
}

func TestDaemonClientRejectsCredentialURLBeforeSourceOrNetwork(t *testing.T) {
	isolateConfig(t)
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
	}))
	defer server.Close()
	daemonClientRegisterAlias(t, "remote", server.URL+"/Spinloop")
	// Replace the registered target with a credential-bearing URL without
	// contacting the server. The alias target itself must be rejected before
	// the source fetch.
	if err := config.Update(func(file *config.File) error {
		file.SetAlias("remote", "http://user:password@127.0.0.1:4242/Spinloop")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err := rootExec(t, "daemon-client", "start", "remote")
	if err == nil || strings.Contains(err.Error(), "password") || !strings.Contains(err.Error(), "credential-bearing") {
		t.Fatalf("error = %v", err)
	}
	if requests.Load() != 0 {
		t.Fatalf("credential URL made %d network requests", requests.Load())
	}
}

func TestDaemonClientUnsupportedEngineCredentialFailsBeforePresetOrDaemon(t *testing.T) {
	isolateConfig(t)
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	t.Setenv("ENGINE_KEY", "engine-secret")
	var presetRequests, daemonRequests atomic.Int32
	presetServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		presetRequests.Add(1)
	}))
	defer presetServer.Close()
	daemonServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		daemonRequests.Add(1)
	}))
	defer daemonServer.Close()
	dir := t.TempDir()
	source := daemonClientWriteSpinloop(t, dir, "PROVIDER vllm\nMODEL org/model\nPRESET "+presetServer.URL+"/preset.ini\n")
	daemonClientRegisterAlias(t, "vllm", source)
	_, err := rootExec(t, "daemon-client", "start", "vllm", "--daemon-url", daemonServer.URL, "--engine-key-env", "ENGINE_KEY")
	if err == nil || strings.Contains(err.Error(), "engine-secret") || !strings.Contains(err.Error(), "key-file") {
		t.Fatalf("error = %v", err)
	}
	if presetRequests.Load() != 0 || daemonRequests.Load() != 0 {
		t.Fatalf("unsupported credential made preset=%d daemon=%d requests", presetRequests.Load(), daemonRequests.Load())
	}
}

func TestDaemonClientInlineCredentialFailsBeforePresetFetch(t *testing.T) {
	isolateConfig(t)
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	var presetRequests, daemonRequests atomic.Int32
	presetServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		presetRequests.Add(1)
	}))
	defer presetServer.Close()
	daemonServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		daemonRequests.Add(1)
	}))
	defer daemonServer.Close()
	dir := t.TempDir()
	source := daemonClientWriteSpinloop(t, dir, "PROVIDER vllm\nMODEL org/model\nPRESET "+presetServer.URL+"/preset.ini\nPARAM api-key = inline-secret\n")
	daemonClientRegisterAlias(t, "inline-vllm", source)
	_, err := rootExec(t, "daemon-client", "start", "inline-vllm", "--daemon-url", daemonServer.URL)
	if err == nil || strings.Contains(err.Error(), "inline-secret") || !strings.Contains(err.Error(), "key-file") {
		t.Fatalf("error = %v", err)
	}
	if presetRequests.Load() != 0 || daemonRequests.Load() != 0 {
		t.Fatalf("inline credential made preset=%d daemon=%d requests", presetRequests.Load(), daemonRequests.Load())
	}
}

func TestDaemonClientAuthAliasAndTokenFile(t *testing.T) {
	isolateConfig(t)
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	const aliasToken = "alias-token-secret"
	const fileToken = "file-token-secret"
	authDir := t.TempDir()
	mustWrite(t, filepath.Join(authDir, ".env"), "SPINLOOP_API_TOKEN="+aliasToken+"\n")
	authSource := daemonClientWriteSpinloop(t, authDir, "PROVIDER llamacpp\nMODEL org/model\n")
	daemonClientRegisterAlias(t, "auth", authSource)
	tokenFile := filepath.Join(t.TempDir(), "token")
	mustWrite(t, tokenFile, fileToken+"\n")
	for _, test := range []struct {
		name  string
		args  []string
		token string
	}{
		{name: "authentication alias", args: []string{"--auth-alias", "auth"}, token: aliasToken},
		{name: "token file", args: []string{"--api-token-file", tokenFile}, token: fileToken},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("Authorization"); got != "Bearer "+test.token {
					t.Errorf("Authorization = %q", got)
				}
				_, _ = w.Write([]byte(`{"instances":[]}`))
			}))
			defer server.Close()
			args := append([]string{"daemon-client", "list", "--daemon-url", server.URL}, test.args...)
			out, err := rootExec(t, args...)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out, test.token) {
				t.Fatalf("output contains token: %s", out)
			}
		})
	}
}

func TestDaemonClientMalformedDaemonURLDoesNotReadSource(t *testing.T) {
	isolateConfig(t)
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	var sourceRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sourceRequests.Add(1)
	}))
	defer server.Close()
	daemonClientRegisterAlias(t, "source", server.URL+"/Spinloop")
	_, err := rootExec(t, "daemon-client", "start", "source", "--daemon-url", "http://user:password@127.0.0.1:4242")
	if err == nil || strings.Contains(err.Error(), "password") {
		t.Fatalf("error = %v", err)
	}
	if sourceRequests.Load() != 0 {
		t.Fatalf("malformed daemon URL caused %d source requests", sourceRequests.Load())
	}
}

func TestDaemonClientDoesNotWriteResolvedSecrets(t *testing.T) {
	isolateConfig(t)
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	const daemonSecret = "daemon-secret-do-not-write"
	const engineSecret = "engine-secret-do-not-write"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request daemon.StartRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode start: %v", err)
		}
		if request.EngineAPIKey != engineSecret {
			t.Errorf("engine key = %q", request.EngineAPIKey)
		}
		for _, arg := range request.ServeArgs {
			if strings.Contains(arg, engineSecret) || strings.Contains(arg, "api-key") || strings.Contains(arg, "hf-token") {
				t.Errorf("credential reached serve args: %q", arg)
			}
		}
		_, _ = w.Write([]byte(`{"state":"running","instanceId":"engine-1"}`))
	}))
	defer server.Close()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, ".env"), "SPINLOOP_API_TOKEN="+daemonSecret+"\nENGINE_KEY="+engineSecret+"\n")
	source := daemonClientWriteSpinloop(t, dir, "PROVIDER llamacpp\nMODEL org/model\nENV SPINLOOP_API_TOKEN="+daemonSecret+"\nENV ENGINE_KEY="+engineSecret+"\n")
	daemonClientRegisterAlias(t, "secure", source)
	out, err := rootExec(t, "daemon-client", "start", "secure", "--daemon-url", server.URL, "--engine-key-env", "ENGINE_KEY")
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{daemonSecret, engineSecret} {
		if strings.Contains(out, secret) {
			t.Errorf("stdout contains %q: %s", secret, out)
		}
	}
	entries, err := os.ReadDir(configDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(configDir, entry.Name()))
		if err != nil {
			continue
		}
		for _, secret := range []string{daemonSecret, engineSecret} {
			if strings.Contains(string(data), secret) {
				t.Errorf("config file %s contains %q", entry.Name(), secret)
			}
		}
	}
	if got := os.Getenv(config.DirEnvVar); got != configDir {
		t.Fatalf("config directory = %q, want %q", got, configDir)
	}
}
