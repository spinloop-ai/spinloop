package daemonclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/inference"
)

func TestStartRejectsEscapedEngineKeyDuplication(t *testing.T) {
	const engineKey = "engine-\"secret\"\n"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"state":"running","instanceId":"engine-1"}`))
	}))
	defer server.Close()
	client, err := New(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Start(context.Background(), daemon.StartRequest{
		DeployConfig: inference.DeployConfig{Runner: "llamacpp", ModelID: "prefix-" + engineKey},
		EngineAPIKey: engineKey,
	})
	if err == nil || !strings.Contains(err.Error(), "credentials") {
		t.Fatalf("error = %v", err)
	}
	if requests.Load() != 0 {
		t.Fatalf("escaped engine key made %d requests", requests.Load())
	}
}

func TestStartRejectsSchemeRelativeServeArgsBeforeRequest(t *testing.T) {
	for _, value := range []string{
		"//user:password@example.com/projector",
		"%2F%2Fuser%3Apassword%40example.com%2Fprojector",
		"http%3A%2F%2Fuser%3Apassword%40example.com%2Fprojector",
		"user:password@example.com/projector",
	} {
		t.Run(value, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
			}))
			defer server.Close()
			client, err := New(server.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Start(context.Background(), daemon.StartRequest{
				DeployConfig: inference.DeployConfig{
					Runner: "llamacpp", ModelID: "org/model",
					ServeArgs: []string{"--mmproj-url", value},
				},
			})
			if err == nil || strings.Contains(err.Error(), "password") || strings.Contains(err.Error(), value) {
				t.Fatalf("error = %v", err)
			}
			if requests.Load() != 0 {
				t.Fatalf("unsafe ServeArgs made %d requests", requests.Load())
			}
		})
	}
}

func TestStartRejectsEngineKeyInDeployFieldsAndDerivedArgs(t *testing.T) {
	const engineKey = "engine-secret"
	tests := []struct {
		name string
		dc   inference.DeployConfig
	}{
		{name: "model ID", dc: inference.DeployConfig{ModelID: engineKey}},
		{name: "served name", dc: inference.DeployConfig{ServedModelName: engineKey}},
		{name: "serve args", dc: inference.DeployConfig{ServeArgs: []string{"--temperature", engineKey}}},
		{name: "URL", dc: inference.DeployConfig{ServeArgs: []string{"--model-url", "https://example.com/" + engineKey}}},
		{name: "companions", dc: inference.DeployConfig{Companions: map[string]string{"draft": engineKey}}},
		{name: "version", dc: inference.DeployConfig{SpinloopVersion: engineKey}},
		{name: "instance type", dc: inference.DeployConfig{InstanceType: engineKey}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
			}))
			defer server.Close()
			client, err := New(server.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			test.dc.Runner = "llamacpp"
			_, err = client.Start(context.Background(), daemon.StartRequest{DeployConfig: test.dc, EngineAPIKey: engineKey})
			if err == nil || !strings.Contains(err.Error(), "credentials") {
				t.Fatalf("error = %v", err)
			}
			if requests.Load() != 0 {
				t.Fatalf("engine key in %s made %d requests", test.name, requests.Load())
			}
		})
	}
}

func TestResponseRejectsEscapedSecret(t *testing.T) {
	const token = "daemon-<secret>"
	body, err := json.Marshal(map[string]any{"state": "running", "model": token})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), token) {
		t.Fatal("test response does not exercise JSON escaping")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	defer server.Close()
	client, err := New(server.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Start(context.Background(), daemon.StartRequest{})
	if err == nil || !strings.Contains(err.Error(), "credentials") || strings.Contains(err.Error(), token) {
		t.Fatalf("error = %v", err)
	}
}

func TestRedirectsCannotForwardCredentials(t *testing.T) {
	for _, operation := range []string{"start", "list", "metrics", "stop"} {
		t.Run(operation, func(t *testing.T) {
			var targetRequests atomic.Int32
			var mu sync.Mutex
			var targetAuth, targetBody string
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				targetRequests.Add(1)
				body, _ := json.Marshal(r.Body)
				mu.Lock()
				targetAuth, targetBody = r.Header.Get("Authorization"), string(body)
				mu.Unlock()
				_, _ = w.Write([]byte(`{"instances":[]}`))
			}))
			defer target.Close()
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+"/redirected", http.StatusFound)
			}))
			defer origin.Close()
			client, err := New(origin.URL, "daemon-secret")
			if err != nil {
				t.Fatal(err)
			}
			// Even a caller-supplied default redirecting client is wrapped by
			// the boundary's no-redirect policy.
			client.HTTP = &http.Client{}
			switch operation {
			case "start":
				_, err = client.Start(context.Background(), daemon.StartRequest{EngineAPIKey: "engine-secret"})
			case "list":
				_, err = client.List(context.Background())
			case "metrics":
				_, err = client.Metrics(context.Background(), "engine-1")
			case "stop":
				_, err = client.Stop(context.Background(), "engine-1")
			}
			if err == nil {
				t.Fatal("redirect was accepted")
			}
			if targetRequests.Load() != 0 {
				t.Fatalf("redirect target received %d requests", targetRequests.Load())
			}
			mu.Lock()
			defer mu.Unlock()
			if targetAuth != "" || targetBody != "" {
				t.Fatalf("redirect target received credentials: auth=%q body=%q", targetAuth, targetBody)
			}
		})
	}
}

func TestStopDoesNotCallLegacySingularRoute(t *testing.T) {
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
	client, err := New(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Stop(context.Background(), "engine-1"); err == nil {
		t.Fatal("legacy singular stop was accepted")
	}
	if stopRequests.Load() != 0 {
		t.Fatalf("legacy stop received %d requests", stopRequests.Load())
	}
}

func TestStopRequiresRequestedTargetInEnvelope(t *testing.T) {
	var stopRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/engines" {
			_, _ = w.Write([]byte(`{"instances":[{"instanceId":"engine-other"}]}`))
			return
		}
		stopRequests.Add(1)
		_, _ = w.Write([]byte(`{"state":"stopped","instanceId":"engine-1"}`))
	}))
	defer server.Close()
	client, err := New(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Stop(context.Background(), "engine-1"); err == nil {
		t.Fatal("stop accepted a target absent from the instance envelope")
	}
	if stopRequests.Load() != 0 {
		t.Fatalf("stop made %d requests for an unrepresentable target", stopRequests.Load())
	}
}

func TestInvalidInstanceIDsAndSecretPathsFailBeforeRequest(t *testing.T) {
	const token = "daemon-secret"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"instances":[]}`))
	}))
	defer server.Close()
	client, err := New(server.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", " ", "..", "engine/..", "null", "engine%2e%2e", "engine?token=secret", "//user:password@example.com/projector", "%2F%2Fuser%3Apassword%40example.com%2Fprojector", token} {
		if _, err := client.Metrics(context.Background(), id); err == nil {
			t.Errorf("metrics accepted instance ID %q", id)
		}
		if _, err := client.Stop(context.Background(), id); err == nil {
			t.Errorf("stop accepted instance ID %q", id)
		}
	}
	for _, raw := range []string{server.URL + "/" + token, server.URL + "/" + url.PathEscape(token)} {
		unsafe, err := New(raw, "")
		if err != nil {
			continue
		}
		unsafe.Secrets = append(unsafe.Secrets, token)
		if _, err := unsafe.List(context.Background()); err == nil {
			t.Errorf("List accepted credential-bearing URL %q", raw)
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("invalid targets made %d requests", requests.Load())
	}
}

func TestEmptyNullAndWrongInstanceResponsesAreRejected(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
	}{
		{name: "empty", body: ""},
		{name: "null", body: "null"},
		{name: "empty object", body: `{}`},
		{name: "null ID", body: `{"instanceId":null}`},
		{name: "empty ID", body: `{"instanceId":""}`},
		{name: "dot ID", body: `{"instanceId":".."}`},
		{name: "different ID", body: `{"instanceId":"engine-other"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/engines" {
					_, _ = w.Write([]byte(`{"instances":[{"instanceId":"engine-1"}]}`))
					return
				}
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()
			client, err := New(server.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.Metrics(context.Background(), "engine-1"); err == nil {
				t.Error("metrics accepted an invalid response")
			}
			if _, err := client.Stop(context.Background(), "engine-1"); err == nil {
				t.Error("stop accepted an invalid response")
			}
		})
	}
}

func TestListRejectsNullOrMalformedEnvelopes(t *testing.T) {
	for _, body := range []string{"null", `{}`, `{"instances":null}`, `{"instances":[{}]}`, `{"instances":[{"instanceId":null}]}`} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(body))
		}))
		client, err := New(server.URL, "")
		if err != nil {
			server.Close()
			t.Fatal(err)
		}
		if _, err := client.List(context.Background()); err == nil {
			t.Errorf("List accepted %s", body)
		}
		server.Close()
	}
}

func TestStartRejectsEmptyObjectResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	client, err := New(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Start(context.Background(), daemon.StartRequest{}); err == nil {
		t.Fatal("start accepted an empty object response")
	}
}

func TestURLValidationRejectsDoubleEncodedSecret(t *testing.T) {
	const token = "daemon/secret"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("credential-bearing URL reached the server")
	}))
	defer server.Close()
	raw := server.URL + "/" + url.PathEscape(url.PathEscape(token))
	if _, err := New(raw, token); err == nil {
		t.Fatal("New accepted a double-encoded credential path")
	}
	client, err := New(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	client.Secrets = append(client.Secrets, token)
	if _, err := client.List(context.Background()); err == nil {
		t.Fatal("List accepted a double-encoded credential path")
	}
}
