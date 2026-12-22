package daemonclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/inference"
)

func TestStartUsesAuthorizationAndDropsUnknownResponseFields(t *testing.T) {
	const daemonToken = "daemon-secret"
	const engineKey = "engine-secret"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/start" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+daemonToken {
			t.Errorf("Authorization = %q", got)
		}
		var request daemon.StartRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode start request: %v", err)
		}
		if request.EngineAPIKey != engineKey || request.ModelID != "org/model" {
			t.Errorf("start request = %+v", request)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":"running","instanceId":"engine-7","token":"` + daemonToken + `","engineApiKey":"` + engineKey + `","deployConfig":{"modelId":"should-not-leak"}}`))
	}))
	defer server.Close()

	client, err := New(server.URL, daemonToken)
	if err != nil {
		t.Fatal(err)
	}
	status, err := client.Start(context.Background(), daemon.StartRequest{
		DeployConfig: inference.DeployConfig{Runner: "llamacpp", ModelID: "org/model"},
		EngineAPIKey: engineKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if status.InstanceID != "engine-7" || status.State != "running" {
		t.Fatalf("status = %+v", status)
	}
	encoded, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{daemonToken, engineKey, "should-not-leak", "deployConfig"} {
		if strings.Contains(string(encoded), secret) {
			t.Errorf("response contains %q: %s", secret, encoded)
		}
	}
}

func TestInstanceRoutesAndStopBody(t *testing.T) {
	var stopBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/engines":
			_, _ = w.Write([]byte(`{"instances":[{"state":"running","instanceId":"engine-7"}],"token":"hidden"}`))
		case "/v1/engines/engine-7/metrics":
			_, _ = w.Write([]byte(`{"state":"running","instanceId":"engine-7","tokens":{"running":1}}`))
		case "/v1/stop":
			if err := json.NewDecoder(r.Body).Decode(&stopBody); err != nil {
				t.Errorf("decode stop body: %v", err)
			}
			_, _ = w.Write([]byte(`{"state":"stopped","instanceId":"engine-7"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := New(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	list, err := client.List(context.Background())
	if err != nil || len(list.Instances) != 1 || list.Instances[0].InstanceID != "engine-7" {
		t.Fatalf("list = %+v, err = %v", list, err)
	}
	metrics, err := client.Metrics(context.Background(), "engine-7")
	if err != nil || metrics.InstanceID != "engine-7" || metrics.Tokens == nil {
		t.Fatalf("metrics = %+v, err = %v", metrics, err)
	}
	stopped, err := client.Stop(context.Background(), "engine-7")
	if err != nil || stopped.InstanceID != "engine-7" {
		t.Fatalf("stop = %+v, err = %v", stopped, err)
	}
	if stopBody["instanceId"] != "engine-7" {
		t.Fatalf("stop body = %#v", stopBody)
	}
	if _, exists := stopBody["all"]; exists {
		t.Fatalf("stop body must not contain all: %#v", stopBody)
	}
}

func TestInstanceResponseIdentityIsChecked(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/engines":
			_, _ = w.Write([]byte(`{"instances":[{"instanceId":"engine-1"}]}`))
		case "/v1/stop":
			_, _ = w.Write([]byte(`{"all":true,"instances":[{"instanceId":"engine-1"}]}`))
		default:
			_, _ = w.Write([]byte(`{"state":"running","instanceId":"engine-other"}`))
		}
	}))
	defer server.Close()
	client, err := New(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Metrics(context.Background(), "engine-1"); err == nil || !strings.Contains(err.Error(), "different instance") {
		t.Fatalf("metrics error = %v", err)
	}
	if _, err := client.Stop(context.Background(), "engine-1"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("stop error = %v", err)
	}
}

func TestErrorsDoNotContainResponseSecrets(t *testing.T) {
	const secret = "do-not-print-this"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"` + secret + `"}`))
	}))
	defer server.Close()
	client, err := New(server.URL, secret)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.List(context.Background())
	if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("error = %v", err)
	}
}

func TestAuthenticationAndUnsupportedErrorsAreActionable(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		want   string
	}{
		{name: "unauthorised", status: http.StatusUnauthorized, want: "authentication failed"},
		{name: "missing instance route", status: http.StatusNotFound, want: "not supported"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(test.status)
			}))
			defer server.Close()
			client, err := New(server.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.List(context.Background())
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestInvalidTargetsAndURLsFailBeforeRequest(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
	}))
	defer server.Close()
	client, err := New(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Metrics(context.Background(), " "); err == nil {
		t.Fatal("blank instance ID was accepted")
	}
	if _, err := client.Stop(context.Background(), "engine/other"); err == nil {
		t.Fatal("ambiguous instance ID was accepted")
	}
	if requests != 0 {
		t.Fatalf("invalid targets made %d requests", requests)
	}
	for _, raw := range []string{"http://user:password@example.com:4242", "ftp://example.com", "http://example.com/?token=secret", "//user:password@example.com/projector", "%2F%2Fuser%3Apassword%40example.com%2Fprojector"} {
		if _, err := New(raw, ""); err == nil {
			t.Errorf("New(%q) accepted an unsafe URL", raw)
		}
	}
}

func TestKnownResponseFieldContainingCredentialIsRejected(t *testing.T) {
	const secret = "known-field-secret"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"state":"running","model":"` + secret + `"}`))
	}))
	defer server.Close()
	client, err := New(server.URL, secret)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Start(context.Background(), daemon.StartRequest{})
	if err == nil || !strings.Contains(err.Error(), "containing credentials") || strings.Contains(err.Error(), secret) {
		t.Fatalf("error = %v", err)
	}
}

func TestInvalidJSONAndOversizedResponsesAreSanitised(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
	}{
		{name: "invalid JSON", body: "not-json"},
		{name: "oversized", body: strings.Repeat("x", maxResponseBytes+1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()
			client, err := New(server.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.List(context.Background())
			if err == nil || strings.Contains(err.Error(), test.body[:min(len(test.body), 20)]) {
				t.Fatalf("error leaked response: %v", err)
			}
		})
	}
}
