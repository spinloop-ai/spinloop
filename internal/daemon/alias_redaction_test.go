//go:build !windows

package daemon

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spinloop-ai/spinloop/internal/config"
	"github.com/spinloop-ai/spinloop/internal/inference"
)

const aliasRedactionEngineScript = `trap 'exit 0' TERM
printf 'engine-args'
for arg in "$@"; do printf ' %s' "$arg"; done
printf '\n'
while true; do sleep 0.05; done`

func writeAliasRedactionFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func registerAliasRedaction(t *testing.T, name, target string) {
	t.Helper()
	configDir := t.TempDir()
	t.Setenv(config.DirEnvVar, configDir)
	file, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	file.SetAlias(name, target)
	if err := file.Save(); err != nil {
		t.Fatal(err)
	}
}

func newAliasRedactionDaemon(t *testing.T) (*Daemon, *syncBuffer) {
	t.Helper()
	d := testDaemon(t, aliasRedactionEngineScript)
	d.Sup = nil
	logs := &syncBuffer{}
	d.Logger = captureLogger(logs, slog.LevelDebug)
	d.EngineKeyArgs = func(_ *inference.DeployConfig, path string) ([]string, error) {
		return []string{"--api-key-file", path}, nil
	}
	d.EndpointFor = func(_ *inference.DeployConfig, _ []string) *EngineEndpoint {
		return &EngineEndpoint{Port: 8080}
	}
	return d, logs
}

// assertAliasRedactionSecretsAbsent checks both the wire representation and
// decoded JSON values. The latter matters because encoding/json escapes some
// credential characters (for example '&' and '<') in a raw response body.
func assertAliasRedactionSecretsAbsent(t *testing.T, raw string, body any, secrets []string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(raw, secret) {
			t.Errorf("response or log disclosed %q: %s", secret, raw)
		}
	}
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case string:
			for _, secret := range secrets {
				if strings.Contains(value, secret) {
					t.Errorf("decoded response disclosed %q: %q", secret, value)
				}
			}
		case map[string]any:
			for _, child := range value {
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(body)
}

func waitForAliasRedactionEngineLog(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(data), "engine-args") && strings.Contains(string(data), "\n") {
			return string(data)
		}
		time.Sleep(10 * time.Millisecond)
	}
	data, err := os.ReadFile(path)
	t.Fatalf("engine did not write its argument log: %v; log = %q", err, data)
	return ""
}

func TestAliasCredentialRedactionAcrossResponsesAndLogs(t *testing.T) {
	const (
		localEnvCanary     = "canary-local-env&<secret>"
		localDotenvCanary  = "canary-local-dotenv&<secret>"
		localPresetCanary  = "canary-local-preset&<secret>"
		remoteURLCanary    = "canary-remote-url"
		remoteParamCanary  = "canary-remote-param&<secret>"
		remotePresetCanary = "canary-remote-preset&<secret>"
	)

	tests := []struct {
		name  string
		setup func(t *testing.T) (string, string, []string)
	}{
		{
			name: "daemon-local dotenv ENV and preset credentials",
			setup: func(t *testing.T) (string, string, []string) {
				sourceDir := filepath.Join(t.TempDir(), "canary-local-source")
				writeAliasRedactionFile(t, filepath.Join(sourceDir, ".env"),
					"ALIAS_REDACTION_KEY="+localDotenvCanary+"\n")
				writeAliasRedactionFile(t, filepath.Join(sourceDir, "preset.ini"),
					"[local]\napi-key = "+localPresetCanary+"\n")
				source := filepath.Join(sourceDir, "Spinloop")
				writeAliasRedactionFile(t, source, "PROVIDER llamacpp\n"+
					"MODEL org/local-redaction\n"+
					"ALIAS local\n"+
					"ENV ALIAS_REDACTION_KEY="+localEnvCanary+"\n"+
					"PRESET preset.ini\n"+
					"PARAM api-key = $ALIAS_REDACTION_KEY\n")
				registerAliasRedaction(t, "credential", source)
				return source, localEnvCanary, []string{
					"canary-local-source", localEnvCanary, localDotenvCanary, localPresetCanary,
				}
			},
		},
		{
			name: "remote source URL parameter and preset credentials",
			setup: func(t *testing.T) (string, string, []string) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/" + remoteURLCanary + "/Spinloop":
						_, _ = w.Write([]byte("PROVIDER llamacpp\n" +
							"MODEL org/remote-redaction\n" +
							"ALIAS remote\n" +
							"PRESET ./preset.ini\n" +
							"PARAM hf-token = " + remoteParamCanary + "\n"))
					case "/" + remoteURLCanary + "/preset.ini":
						_, _ = w.Write([]byte("[remote]\napi-key = " + remotePresetCanary + "\n"))
					default:
						http.NotFound(w, r)
					}
				}))
				t.Cleanup(server.Close)
				target := server.URL + "/" + remoteURLCanary + "/Spinloop"
				registerAliasRedaction(t, "credential", target)
				return target, remotePresetCanary, []string{remoteURLCanary, remoteParamCanary, remotePresetCanary}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, wantKey, secrets := test.setup(t)
			d, logs := newAliasRedactionDaemon(t)
			srv := httptest.NewServer(d.Handler("alias-redaction-token"))
			defer srv.Close()
			defer func() { _, _ = d.StopAll() }()

			code, body, raw := aliasRouteRequest(t, srv, http.MethodGet,
				"/v1/aliases/credential", "alias-redaction-token", "")
			if code != http.StatusOK {
				t.Fatalf("metadata = %d %s", code, raw)
			}
			assertAliasRedactionSecretsAbsent(t, raw, body, secrets)

			code, body, raw = aliasRouteRequest(t, srv, http.MethodPost,
				"/v1/aliases/credential/start", "alias-redaction-token", "{}")
			if code != http.StatusOK || body["instanceId"] == "" {
				t.Fatalf("alias start = %d %s", code, raw)
			}
			assertAliasRedactionSecretsAbsent(t, raw, body, secrets)
			instanceID := body["instanceId"].(string)

			for _, path := range []string{
				"/v1/engines",
				"/v1/engines/" + instanceID,
				"/v1/engines/" + instanceID + "/metrics",
				"/v1/engines/" + instanceID + "/logs",
			} {
				code, body, raw = aliasRouteRequest(t, srv, http.MethodGet,
					path, "alias-redaction-token", "")
				if code != http.StatusOK {
					t.Fatalf("%s = %d %s", path, code, raw)
				}
				assertAliasRedactionSecretsAbsent(t, raw, body, secrets)
			}

			instance, ok := d.instance(instanceID)
			if !ok {
				t.Fatalf("started instance %q is not registered", instanceID)
			}
			keyPath := instance.daemon.engineKeyFile()
			keyData, err := os.ReadFile(keyPath)
			if err != nil {
				t.Fatalf("reading the resolved instance key: %v", err)
			}
			if string(keyData) != wantKey {
				t.Fatalf("instance key = %q, want the resolved credential", keyData)
			}
			engineLog := waitForAliasRedactionEngineLog(t, instance.daemon.Sup.LogPath)
			assertAliasRedactionSecretsAbsent(t, engineLog, nil, secrets)

			if _, err := d.StopAll(); err != nil {
				t.Fatal(err)
			}
			assertAliasRedactionSecretsAbsent(t, logs.String(), nil, secrets)
		})
	}
}

func TestAliasLocalCredentialErrorIsSanitised(t *testing.T) {
	const canary = "canary-local-error&<secret>"
	sourceDir := filepath.Join(t.TempDir(), "canary-local-error-source")
	source := filepath.Join(sourceDir, "Spinloop")
	writeAliasRedactionFile(t, source, "PROVIDER llamacpp\n"+
		"MODEL org/local\n"+
		"ALIAS local\n"+
		"ENV ALIAS_REDACTION_ERROR_KEY="+canary+"\n"+
		"PARAM api-key = $ALIAS_REDACTION_ERROR_KEY\n"+
		"PARALLEL "+canary+"\n")
	registerAliasRedaction(t, "broken", source)

	d, logs := newAliasRedactionDaemon(t)
	srv := httptest.NewServer(d.Handler("alias-redaction-token"))
	defer srv.Close()
	secrets := []string{canary, "canary-local-error-source"}
	for _, path := range []string{
		"/v1/aliases/broken",
		"/v1/aliases/broken/start",
	} {
		method := http.MethodGet
		if strings.HasSuffix(path, "/start") {
			method = http.MethodPost
		}
		code, body, raw := aliasRouteRequest(t, srv, method, path,
			"alias-redaction-token", "")
		if code != http.StatusBadRequest {
			t.Fatalf("%s = %d %s, want sanitised 400", path, code, raw)
		}
		assertAliasRedactionSecretsAbsent(t, raw, body, secrets)
	}
	if got := d.ListInstances().Instances; len(got) != 0 {
		t.Fatalf("failed local resolution allocated instances: %+v", got)
	}
	assertAliasRedactionSecretsAbsent(t, logs.String(), nil, secrets)
}

func TestAliasPreflightFailuresAreSanitisedAndMakeNoNetworkRequests(t *testing.T) {
	const canary = "canary-preflight-secret"

	for _, test := range []struct {
		name         string
		presetSource bool
	}{
		{name: "credential-bearing source URL"},
		{name: "credential-bearing preset URL", presetSource: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				_, _ = w.Write([]byte("PROVIDER llamacpp\nMODEL org/should-not-fetch\n"))
			}))
			defer server.Close()

			var target string
			if test.presetSource {
				source := filepath.Join(t.TempDir(), "Spinloop")
				writeAliasRedactionFile(t, source, "PROVIDER llamacpp\n"+
					"MODEL org/local\n"+
					"PRESET "+server.URL+"/preset.ini?token="+canary+"\n")
				target = source
			} else {
				host := strings.TrimPrefix(server.URL, "http://")
				target = "http://user:" + canary + "@" + host + "/Spinloop"
			}
			registerAliasRedaction(t, "unsafe", target)

			d, logs := newAliasRedactionDaemon(t)
			srv := httptest.NewServer(d.Handler("alias-redaction-token"))
			defer srv.Close()

			for _, path := range []string{
				"/v1/aliases/unsafe",
				"/v1/aliases/unsafe/start",
			} {
				method := http.MethodGet
				if strings.HasSuffix(path, "/start") {
					method = http.MethodPost
				}
				code, body, raw := aliasRouteRequest(t, srv, method, path,
					"alias-redaction-token", "")
				if code != http.StatusBadRequest {
					t.Fatalf("%s = %d %s, want sanitised 400", path, code, raw)
				}
				assertAliasRedactionSecretsAbsent(t, raw, body, []string{canary})
			}
			if got := requests.Load(); got != 0 {
				t.Fatalf("network requests = %d, want zero", got)
			}
			if got := d.ListInstances().Instances; len(got) != 0 {
				t.Fatalf("preflight failure allocated instances: %+v", got)
			}
			assertAliasRedactionSecretsAbsent(t, logs.String(), nil, []string{canary})
		})
	}
}
