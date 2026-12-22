package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/config"
	"github.com/spinloop-ai/spinloop/internal/daemon"
)

func TestDaemonClientReadDoesNotUseAmbientToken(t *testing.T) {
	isolateConfig(t)
	t.Setenv(daemon.TokenEnvVar, "ambient-secret")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"instances":[]}`))
	}))
	defer server.Close()
	_, err := rootExec(t, "daemon-client", "list", "--daemon-url", server.URL)
	if err == nil || !strings.Contains(err.Error(), "explicit") {
		t.Fatalf("error = %v", err)
	}
	if requests.Load() != 0 {
		t.Fatalf("ambient token caused %d requests", requests.Load())
	}
}

func TestDaemonClientRejectsRepeatedAndUnsafeInstanceFlags(t *testing.T) {
	isolateConfig(t)
	t.Setenv("READ_TOKEN", "read-secret")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"instances":[]}`))
	}))
	defer server.Close()
	for _, operation := range []string{"metrics", "stop"} {
		t.Run(operation+" repeated", func(t *testing.T) {
			_, err := rootExec(t, "daemon-client", operation, "--daemon-url", server.URL,
				"--token-env", "READ_TOKEN", "--instance-id", "engine-1", "--instance-id", "read-secret")
			if err == nil || !strings.Contains(err.Error(), "invalid flag") || strings.Contains(err.Error(), "read-secret") {
				t.Fatalf("error = %v", err)
			}
		})
		for _, id := range []string{"", "..", "null", "read-secret", "engine/other", "//user:password@example.com/projector", "%2F%2Fuser%3Apassword%40example.com%2Fprojector"} {
			t.Run(operation+" "+id, func(t *testing.T) {
				_, err := rootExec(t, "daemon-client", operation, "--daemon-url", server.URL,
					"--token-env", "READ_TOKEN", "--instance-id", id)
				if err == nil {
					t.Fatalf("accepted instance ID %q", id)
				}
			})
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("invalid flags made %d requests", requests.Load())
	}
}

func TestDaemonClientLegacyStopDoesNotMutate(t *testing.T) {
	isolateConfig(t)
	t.Setenv("READ_TOKEN", "read-secret")
	var stopRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/engines":
			http.NotFound(w, r)
		case "/v1/stop":
			stopRequests.Add(1)
			_, _ = w.Write([]byte(`{"state":"stopped"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	_, err := rootExec(t, "daemon-client", "stop", "--daemon-url", server.URL,
		"--token-env", "READ_TOKEN", "--instance-id", "engine-1")
	if err == nil {
		t.Fatal("legacy stop succeeded")
	}
	if stopRequests.Load() != 0 {
		t.Fatalf("legacy stop received %d requests", stopRequests.Load())
	}
}

func TestDaemonClientEngineKeyCannotEnterModel(t *testing.T) {
	const engineSecret = "engine-secret-do-not-send"
	for _, model := range []string{"$ENGINE_KEY", engineSecret} {
		t.Run(model, func(t *testing.T) {
			isolateConfig(t)
			configDir := t.TempDir()
			t.Setenv(config.DirEnvVar, configDir)
			t.Setenv("ENGINE_KEY", engineSecret)
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				_, _ = w.Write([]byte(`{"state":"running","instanceId":"engine-1"}`))
			}))
			defer server.Close()
			source := daemonClientWriteSpinloop(t, t.TempDir(), "PROVIDER llamacpp\nMODEL "+model+"\nENV ENGINE_KEY="+engineSecret+"\n")
			daemonClientRegisterAlias(t, "engine-model", source)
			_, err := rootExec(t, "daemon-client", "start", "engine-model", "--daemon-url", server.URL, "--engine-key-env", "ENGINE_KEY")
			if err == nil || strings.Contains(err.Error(), engineSecret) {
				t.Fatalf("error = %v", err)
			}
			if requests.Load() != 0 {
				t.Fatalf("engine key in MODEL made %d requests", requests.Load())
			}
		})
	}
}

func TestDaemonClientRejectsCredentialFileFormsBeforePreset(t *testing.T) {
	for _, provider := range []string{"llamacpp", "vllm", "mtplx"} {
		t.Run(provider, func(t *testing.T) {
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
			source := daemonClientWriteSpinloop(t, t.TempDir(), "PROVIDER "+provider+"\nMODEL org/model\nPRESET "+presetServer.URL+"/preset.ini\nPARAM api-key-file = /tmp/engine-key\n")
			daemonClientRegisterAlias(t, "file-credential", source)
			_, err := rootExec(t, "daemon-client", "start", "file-credential", "--daemon-url", daemonServer.URL)
			if err == nil || !strings.Contains(err.Error(), "file references") {
				t.Fatalf("error = %v", err)
			}
			if presetRequests.Load() != 0 || daemonRequests.Load() != 0 {
				t.Fatalf("file credential made preset=%d daemon=%d requests", presetRequests.Load(), daemonRequests.Load())
			}
		})
	}
}

func TestDaemonClientRemotePresetCredentialURLsFailBeforePreset(t *testing.T) {
	const engineSecret = "engine-secret-url"
	const daemonSecret = "daemon-secret-url"
	tests := []struct {
		name   string
		preset func(string) string
		env    string
	}{
		{name: "engine reference", preset: func(base string) string { return base + "/$ENGINE_KEY" }},
		{name: "custom environment reference", preset: func(base string) string { return base + "/$MY_TOKEN" }, env: "MY_TOKEN=custom-secret"},
		{name: "engine value", preset: func(base string) string { return base + "/" + engineSecret }},
		{name: "daemon value", preset: func(base string) string { return base + "/" + daemonSecret }},
		{name: "query value", preset: func(base string) string { return base + "?token=" + daemonSecret }},
		{name: "userinfo", preset: func(string) string { return "http://user:password@127.0.0.1/preset.ini" }},
		{name: "scheme relative", preset: func(string) string { return "//user:password@example.com/preset.ini" }},
		{name: "bare host query", preset: func(string) string { return "example.com/preset.ini?token=secret" }},
		{name: "malformed", preset: func(string) string { return "http://[::1" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			isolateConfig(t)
			configDir := t.TempDir()
			t.Setenv(config.DirEnvVar, configDir)
			t.Setenv("ENGINE_KEY", engineSecret)
			t.Setenv(daemon.TokenEnvVar, daemonSecret)
			var presetRequests, daemonRequests atomic.Int32
			presetServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				presetRequests.Add(1)
			}))
			defer presetServer.Close()
			daemonServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				daemonRequests.Add(1)
			}))
			defer daemonServer.Close()
			sourceServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body := "PROVIDER llamacpp\nMODEL org/model\nPRESET " + test.preset(presetServer.URL) + "\n"
				if test.env != "" {
					body += "ENV " + test.env + "\n"
				}
				_, _ = w.Write([]byte(body))
			}))
			defer sourceServer.Close()
			_, err := rootExec(t, "daemon-client", "start", sourceServer.URL+"/Spinloop", "--daemon-url", daemonServer.URL)
			if err == nil {
				t.Fatal("unsafe preset URL was accepted")
			}
			for _, secret := range []string{engineSecret, daemonSecret, "custom-secret", "password"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked %q: %v", secret, err)
				}
			}
			if presetRequests.Load() != 0 || daemonRequests.Load() != 0 {
				t.Fatalf("unsafe preset made preset=%d daemon=%d requests", presetRequests.Load(), daemonRequests.Load())
			}
		})
	}
}

func TestDaemonClientMalformedBaseURLFailsBeforePreset(t *testing.T) {
	const daemonSecret = "baseurl-secret"
	for _, baseURL := range []string{"http://[::1", "127.0.0.1:bad", "http://127.0.0.1:4242/" + daemonSecret, "http://user:password@127.0.0.1:4242"} {
		t.Run(baseURL, func(t *testing.T) {
			isolateConfig(t)
			configDir := t.TempDir()
			t.Setenv(config.DirEnvVar, configDir)
			t.Setenv(daemon.TokenEnvVar, daemonSecret)
			var presetRequests, daemonRequests atomic.Int32
			presetServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				presetRequests.Add(1)
			}))
			defer presetServer.Close()
			daemonServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				daemonRequests.Add(1)
			}))
			defer daemonServer.Close()
			source := daemonClientWriteSpinloop(t, t.TempDir(), "PROVIDER llamacpp\nMODEL org/model\nBASEURL "+baseURL+"\nPRESET "+presetServer.URL+"/preset.ini\n")
			daemonClientRegisterAlias(t, "bad-base", source)
			_, err := rootExec(t, "daemon-client", "start", "bad-base", "--daemon-url", daemonServer.URL)
			if err == nil {
				t.Fatal("unsafe BASEURL was accepted")
			}
			if presetRequests.Load() != 0 || daemonRequests.Load() != 0 {
				t.Fatalf("unsafe BASEURL made preset=%d daemon=%d requests", presetRequests.Load(), daemonRequests.Load())
			}
		})
	}
}

func TestDaemonClientRejectsCredentialURLScalarsBeforePreset(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
	}{
		{name: "model", body: "PROVIDER llamacpp\nMODEL //user:password@example.com/projector\n"},
		{name: "base URL", body: "PROVIDER llamacpp\nMODEL org/model\nBASEURL //user:password@example.com/projector\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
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
			source := daemonClientWriteSpinloop(t, t.TempDir(), test.body+"PRESET "+presetServer.URL+"/preset.ini\n")
			daemonClientRegisterAlias(t, "credential-url-scalar", source)
			_, err := rootExec(t, "daemon-client", "start", "credential-url-scalar", "--daemon-url", daemonServer.URL)
			if err == nil || strings.Contains(err.Error(), "password") {
				t.Fatalf("error = %v", err)
			}
			if presetRequests.Load() != 0 || daemonRequests.Load() != 0 {
				t.Fatalf("unsafe scalar made preset=%d daemon=%d requests", presetRequests.Load(), daemonRequests.Load())
			}
		})
	}
}

func TestDaemonClientDaemonURLSecretFailsBeforeSource(t *testing.T) {
	isolateConfig(t)
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	const token = "daemon-url-secret"
	t.Setenv(daemon.TokenEnvVar, token)
	var sourceRequests, daemonRequests atomic.Int32
	sourceServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sourceRequests.Add(1)
	}))
	defer sourceServer.Close()
	daemonServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		daemonRequests.Add(1)
	}))
	defer daemonServer.Close()
	_, err := rootExec(t, "daemon-client", "start", sourceServer.URL+"/Spinloop", "--daemon-url", daemonServer.URL+"/"+token)
	if err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("error = %v", err)
	}
	if sourceRequests.Load() != 0 || daemonRequests.Load() != 0 {
		t.Fatalf("credential daemon URL made source=%d daemon=%d requests", sourceRequests.Load(), daemonRequests.Load())
	}
}

func TestDaemonClientPresetRedirectIsNotFollowed(t *testing.T) {
	isolateConfig(t)
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	var targetRequests, daemonRequests atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetRequests.Add(1)
	}))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/preset.ini", http.StatusFound)
	}))
	defer origin.Close()
	daemonServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		daemonRequests.Add(1)
	}))
	defer daemonServer.Close()
	source := daemonClientWriteSpinloop(t, t.TempDir(), "PROVIDER llamacpp\nMODEL org/model\nPRESET "+origin.URL+"/preset.ini\n")
	daemonClientRegisterAlias(t, "redirected-preset", source)
	_, err := rootExec(t, "daemon-client", "start", "redirected-preset", "--daemon-url", daemonServer.URL)
	if err == nil {
		t.Fatal("preset redirect was accepted")
	}
	if targetRequests.Load() != 0 || daemonRequests.Load() != 0 {
		t.Fatalf("redirect made target=%d daemon=%d requests", targetRequests.Load(), daemonRequests.Load())
	}
}

func TestDaemonClientMTPLXShortAliasIsNotModel(t *testing.T) {
	isolateConfig(t)
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	dir := t.TempDir()
	mustWrite(t, dir+"/preset.ini", "[model]\nm = org/not-a-model\ncontext-window = 16384\n")
	source := daemonClientWriteSpinloop(t, dir, "PROVIDER mtplx\nPRESET preset.ini\n")
	selection, _, err := readSpinloop("test", source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deployConfigForNode(selection, source); err == nil || !strings.Contains(err.Error(), "nothing to deploy") {
		t.Fatalf("MTPLX m alias was treated as a model: %v", err)
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"state":"running","instanceId":"engine-1"}`))
	}))
	defer server.Close()
	daemonClientRegisterAlias(t, "mtplx-alias", source)
	_, err = rootExec(t, "daemon-client", "start", "mtplx-alias", "--daemon-url", server.URL)
	if err == nil {
		t.Fatal("MTPLX start succeeded without a canonical model")
	}
	if requests.Load() != 0 {
		t.Fatalf("MTPLX alias fallback made %d requests", requests.Load())
	}
}

func TestDaemonClientRejectsCustomParameterReferences(t *testing.T) {
	for _, test := range []struct {
		name     string
		spinloop string
		preset   string
	}{
		{
			name:     "Spinloop PARAM",
			spinloop: "PROVIDER llamacpp\nMODEL org/model\nPARAM hf-repo = $MY_TOKEN\nENV MY_TOKEN=custom-secret\n",
		},
		{
			name:     "preset value",
			spinloop: "PROVIDER llamacpp\nMODEL org/model\nPRESET preset.ini\nENV MY_TOKEN=custom-secret\n",
			preset:   "[model]\nhf-repo = $MY_TOKEN\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			isolateConfig(t)
			configDir := t.TempDir()
			t.Setenv(config.DirEnvVar, configDir)
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				_, _ = w.Write([]byte(`{"state":"running","instanceId":"engine-1"}`))
			}))
			defer server.Close()
			dir := t.TempDir()
			if test.preset != "" {
				mustWrite(t, dir+"/preset.ini", test.preset)
			}
			source := daemonClientWriteSpinloop(t, dir, test.spinloop)
			daemonClientRegisterAlias(t, "custom-param-reference", source)
			_, err := rootExec(t, "daemon-client", "start", "custom-param-reference", "--daemon-url", server.URL)
			if err == nil || strings.Contains(err.Error(), "custom-secret") {
				t.Fatalf("error = %v", err)
			}
			if requests.Load() != 0 {
				t.Fatalf("custom parameter reference made %d requests", requests.Load())
			}
		})
	}
}

func TestDaemonClientRejectsPresetFileReferenceDespiteLaterLiteral(t *testing.T) {
	isolateConfig(t)
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
	}))
	defer server.Close()
	dir := t.TempDir()
	mustWrite(t, dir+"/preset.ini", "[model]\napi-key-file = /tmp/engine-key\napi-key = literal-secret\n")
	source := daemonClientWriteSpinloop(t, dir, "PROVIDER llamacpp\nMODEL org/model\nPRESET preset.ini\n")
	daemonClientRegisterAlias(t, "preset-file-credential", source)
	_, err := rootExec(t, "daemon-client", "start", "preset-file-credential", "--daemon-url", server.URL)
	if err == nil || !strings.Contains(err.Error(), "file references") {
		t.Fatalf("error = %v", err)
	}
	if requests.Load() != 0 {
		t.Fatalf("preset file reference made %d requests", requests.Load())
	}
}

func TestDaemonClientExplicitEmptyAuthAliasFailsBeforeStart(t *testing.T) {
	isolateConfig(t)
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	authSource := daemonClientWriteSpinloop(t, t.TempDir(), "PROVIDER llamacpp\nMODEL org/model\n")
	daemonClientRegisterAlias(t, "empty-auth", authSource)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
	}))
	defer server.Close()
	source := daemonClientWriteSpinloop(t, t.TempDir(), "PROVIDER llamacpp\nMODEL org/model\n")
	daemonClientRegisterAlias(t, "start-source", source)
	_, err := rootExec(t, "daemon-client", "start", "start-source", "--daemon-url", server.URL, "--auth-alias", "empty-auth")
	if err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("error = %v", err)
	}
	if requests.Load() != 0 {
		t.Fatalf("empty explicit credential made %d requests", requests.Load())
	}
}

func TestDaemonClientAllowsSafePresetEnvironmentExpansion(t *testing.T) {
	isolateConfig(t)
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	dir := t.TempDir()
	mustWrite(t, dir+"/preset.ini", "[model]\nhf = org/from-safe-reference\nctx-size = 4096\n")
	t.Setenv("PRESET_PATH", "preset.ini")
	source := daemonClientWriteSpinloop(t, dir, "PROVIDER llamacpp\nPRESET $PRESET_PATH\n")
	daemonClientRegisterAlias(t, "safe-preset-reference", source)
	capture := &daemonStartCapture{}
	server := daemonStartServer(t, capture)
	_, err := rootExec(t, "daemon-client", "start", "safe-preset-reference", "--daemon-url", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	request, _ := capture.get()
	if request.ModelID != "org/from-safe-reference" {
		t.Fatalf("model = %q", request.ModelID)
	}
}

func TestDaemonClientRejectsSchemeRelativeCredentialParameter(t *testing.T) {
	for _, test := range []struct {
		name  string
		value string
	}{
		{name: "exact mmproj-url example", value: "//user:password@example.com/projector"},
		{name: "encoded userinfo", value: "//user%3Apassword%40example.com/projector"},
		{name: "encoded scheme relative", value: "%2F%2Fuser%3Apassword%40example.com%2Fprojector"},
		{name: "encoded absolute", value: "http%3A%2F%2Fuser%3Apassword%40example.com%2Fprojector"},
		{name: "encoded delimiter", value: "http:%2f%2fuser:password@example.com/projector"},
		{name: "bare userinfo", value: "user:password@example.com/projector"},
		{name: "username only userinfo", value: "user@example.com/projector"},
		{name: "bare host query", value: "example.com/projector?token=secret"},
		{name: "absolute encoded userinfo", value: "http://user%3Apassword@example.com/projector"},
		{name: "backslash scheme", value: "http:\\user:password@example.com\\projector"},
	} {
		t.Run(test.name, func(t *testing.T) {
			isolateConfig(t)
			configDir := t.TempDir()
			t.Setenv(config.DirEnvVar, configDir)
			persistence := filepath.Join(t.TempDir(), "daemon-persisted")
			var requests, presetRequests atomic.Int32
			presetServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				presetRequests.Add(1)
			}))
			defer presetServer.Close()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if err := os.WriteFile(persistence, []byte("secret-bearing config"), 0o600); err != nil {
					t.Errorf("write persistence canary: %v", err)
				}
			}))
			defer server.Close()
			source := daemonClientWriteSpinloop(t, t.TempDir(), "PROVIDER llamacpp\nMODEL org/model\nPRESET "+presetServer.URL+"/preset.ini\nPARAM mmproj-url = "+test.value+"\n")
			daemonClientRegisterAlias(t, "scheme-relative-credential", source)
			_, err := rootExec(t, "daemon-client", "start", "scheme-relative-credential", "--daemon-url", server.URL)
			if err == nil || strings.Contains(err.Error(), test.value) || strings.Contains(err.Error(), "password") {
				t.Fatalf("error = %v", err)
			}
			if requests.Load() != 0 || presetRequests.Load() != 0 {
				t.Fatalf("credential parameter made daemon=%d preset=%d requests", requests.Load(), presetRequests.Load())
			}
			if _, statErr := os.Stat(persistence); !os.IsNotExist(statErr) {
				t.Fatalf("daemon persistence canary exists or stat failed: %v", statErr)
			}
		})
	}
}

func TestDaemonClientRejectsPresetSchemeRelativeCredentialBeforeDaemon(t *testing.T) {
	isolateConfig(t)
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	var presetRequests, daemonRequests atomic.Int32
	presetServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		presetRequests.Add(1)
		_, _ = w.Write([]byte("[model]\nmmproj-url = //user:password@example.com/projector\n"))
	}))
	defer presetServer.Close()
	daemonServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		daemonRequests.Add(1)
	}))
	defer daemonServer.Close()
	source := daemonClientWriteSpinloop(t, t.TempDir(), "PROVIDER llamacpp\nMODEL org/model\nPRESET "+presetServer.URL+"/preset.ini\n")
	daemonClientRegisterAlias(t, "preset-scheme-relative-credential", source)
	_, err := rootExec(t, "daemon-client", "start", "preset-scheme-relative-credential", "--daemon-url", daemonServer.URL)
	if err == nil || strings.Contains(err.Error(), "password") {
		t.Fatalf("error = %v", err)
	}
	if presetRequests.Load() != 1 || daemonRequests.Load() != 0 {
		t.Fatalf("preset=%d daemon=%d requests", presetRequests.Load(), daemonRequests.Load())
	}
}

func TestDaemonClientAllowsOrdinaryAndSafeSchemeRelativeParameters(t *testing.T) {
	for _, test := range []struct {
		name  string
		param string
		want  string
	}{
		{name: "ordinary values", param: "PARAM temp = 0.7\nPARAM mmproj = ./models/projector.gguf\nPARAM note = user@example.com\n", want: "--temp"},
		{name: "safe scheme relative", param: "PARAM mmproj-url = //cdn.example.com/projector\n", want: "--mmproj-url"},
	} {
		t.Run(test.name, func(t *testing.T) {
			isolateConfig(t)
			configDir := t.TempDir()
			t.Setenv(config.DirEnvVar, configDir)
			source := daemonClientWriteSpinloop(t, t.TempDir(), "PROVIDER llamacpp\nMODEL org/model\n"+test.param)
			daemonClientRegisterAlias(t, "ordinary-parameters", source)
			capture := &daemonStartCapture{}
			server := daemonStartServer(t, capture)
			if _, err := rootExec(t, "daemon-client", "start", "ordinary-parameters", "--daemon-url", server.URL); err != nil {
				t.Fatal(err)
			}
			request, _ := capture.get()
			if !strings.Contains(strings.Join(request.ServeArgs, " "), test.want) {
				t.Fatalf("serveArgs = %v, want %q", request.ServeArgs, test.want)
			}
		})
	}
}

func TestDaemonClientRejectsSchemeRelativeDaemonURLBeforeSource(t *testing.T) {
	for _, daemonURL := range []string{"//user:password@example.com/projector", "%2F%2Fuser%3Apassword%40example.com%2Fprojector"} {
		t.Run(daemonURL, func(t *testing.T) {
			isolateConfig(t)
			configDir := t.TempDir()
			t.Setenv(config.DirEnvVar, configDir)
			var sourceRequests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sourceRequests.Add(1)
			}))
			defer server.Close()
			_, err := rootExec(t, "daemon-client", "start", server.URL+"/Spinloop", "--daemon-url", daemonURL)
			if err == nil || strings.Contains(err.Error(), "password") {
				t.Fatalf("error = %v", err)
			}
			if sourceRequests.Load() != 0 {
				t.Fatalf("unsafe daemon URL caused %d source requests", sourceRequests.Load())
			}
		})
	}
}

func TestDaemonClientRejectsDashedCredentialFileForm(t *testing.T) {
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
	source := daemonClientWriteSpinloop(t, t.TempDir(), "PROVIDER vllm\nMODEL org/model\nPRESET "+presetServer.URL+"/preset.ini\nPARAM --api-key-file = /tmp/engine-key\n")
	daemonClientRegisterAlias(t, "dashed-file-credential", source)
	_, err := rootExec(t, "daemon-client", "start", "dashed-file-credential", "--daemon-url", daemonServer.URL)
	if err == nil || !strings.Contains(err.Error(), "file references") {
		t.Fatalf("error = %v", err)
	}
	if presetRequests.Load() != 0 || daemonRequests.Load() != 0 {
		t.Fatalf("dashed file credential made preset=%d daemon=%d requests", presetRequests.Load(), daemonRequests.Load())
	}
}
