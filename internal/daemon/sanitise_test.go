//go:build !windows

package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/inference"
	"github.com/spinloop-ai/spinloop/internal/resolver"
)

func TestSanitiseDeploymentValue(t *testing.T) {
	const canary = "canary-response-value"
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{name: "empty", value: "", want: ""},
		{name: "repository", value: "org/model:Q4_K_M", want: "org/model:Q4_K_M"},
		{name: "alias", value: "friendly", want: "friendly"},
		{name: "local path", value: "./models/model.gguf", want: "./models/model.gguf"},
		{name: "credential free URL", value: "https://example.com/model", want: "https://example.com/model"},
		{name: "benign URL data", value: "https://example.com/model?version=1#section", want: "https://example.com/model?version=1#section"},
		{name: "URL userinfo", value: "https://user:" + canary + "@example.com/model", want: redactedDeploymentValue},
		{name: "username only userinfo", value: "https://" + canary + "@example.com/model", want: redactedDeploymentValue},
		{name: "scheme relative userinfo", value: "//user:" + canary + "@example.com/model", want: redactedDeploymentValue},
		{name: "scheme less userinfo", value: "user:" + canary + "@example.com/model", want: redactedDeploymentValue},
		{name: "scheme less key value", value: "key=" + canary + "@example.com", want: redactedDeploymentValue},
		{name: "encoded userinfo", value: "https%3A%2F%2Fuser%3A" + canary + "%40example.com%2Fmodel", want: redactedDeploymentValue},
		{name: "URL query", value: "https://example.com/model?token=" + canary, want: redactedDeploymentValue},
		{name: "URL fragment", value: "https://example.com/model#token=" + canary, want: redactedDeploymentValue},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := sanitiseDeploymentValue(test.value); got != test.want {
				t.Errorf("sanitiseDeploymentValue() = %q, want %q", got, test.want)
			}
		})
	}
}

func assertSanitisedDeploymentResponse(t *testing.T, code int, body map[string]any, raw, modelField string, secrets ...string) {
	t.Helper()
	if code != http.StatusOK {
		t.Fatalf("response status = %d, want 200", code)
	}
	for _, secret := range secrets {
		if strings.Contains(raw, secret) {
			t.Errorf("response disclosed %q", secret)
		}
	}
	if got := body[modelField]; got != redactedDeploymentValue {
		t.Errorf("%s = %q, want %q", modelField, got, redactedDeploymentValue)
	}
	if got := body["servedName"]; got != redactedDeploymentValue {
		t.Errorf("servedName = %q, want %q", got, redactedDeploymentValue)
	}
}

func TestAliasDeploymentValuesAreSanitisedAcrossResponses(t *testing.T) {
	const (
		modelCanary  = "canary-alias-model"
		servedCanary = "canary-alias-served"
	)
	model := "https://user:" + modelCanary + "@example.com/model"
	served := "https://user:" + servedCanary + "@example.com"
	d := multiEngineTestDaemon(t)
	d.ResolveAlias = func(name string) (resolver.Snapshot, error) {
		snapshot := aliasSnapshot(name)
		snapshot.DeployConfig.ModelID = model
		snapshot.DeployConfig.ServedModelName = served
		snapshot.DeployConfig.ServeArgs = []string{}
		return snapshot, nil
	}
	srv := httptest.NewServer(d.Handler("sekrit"))
	defer srv.Close()
	defer func() { _, _ = d.StopAll() }()

	code, body, raw := aliasRouteRequest(t, srv, http.MethodGet, "/v1/aliases/friendly", "sekrit", "")
	assertSanitisedDeploymentResponse(t, code, body, raw, "model", modelCanary, servedCanary)

	code, body, raw = aliasRouteRequest(t, srv, http.MethodPost, "/v1/aliases/friendly/start", "sekrit", "{}")
	assertSanitisedDeploymentResponse(t, code, body, raw, "model", modelCanary, servedCanary)
	instanceID, ok := body["instanceId"].(string)
	if !ok || instanceID == "" {
		t.Fatalf("alias start instanceId = %v", body["instanceId"])
	}

	for _, path := range []string{
		"/v1/engines/" + instanceID,
		"/v1/engines/" + instanceID + "/metrics",
	} {
		modelField := "model"
		if strings.HasSuffix(path, "/metrics") {
			modelField = "modelId"
		}
		code, body, raw = aliasRouteRequest(t, srv, http.MethodGet, path, "sekrit", "")
		assertSanitisedDeploymentResponse(t, code, body, raw, modelField, modelCanary, servedCanary)
	}
}

func TestExplicitStartDeploymentValuesAreSanitisedAcrossResponses(t *testing.T) {
	const (
		modelCanary  = "canary-explicit-model"
		servedCanary = "canary-explicit-served"
	)
	request, err := json.Marshal(inference.DeployConfig{
		Runner:          "llamacpp",
		ModelID:         "https://user:" + modelCanary + "@example.com/model",
		ServedModelName: "https://user:" + servedCanary + "@example.com",
		ServeArgs:       []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	d := multiEngineTestDaemon(t)
	srv := httptest.NewServer(d.Handler("sekrit"))
	defer srv.Close()
	defer func() { _, _ = d.StopAll() }()

	code, body, raw := aliasRouteRequest(t, srv, http.MethodPost, "/v1/start", "sekrit", string(request))
	assertSanitisedDeploymentResponse(t, code, body, raw, "model", modelCanary, servedCanary)
	instanceID, ok := body["instanceId"].(string)
	if !ok || instanceID == "" {
		t.Fatalf("explicit start instanceId = %v", body["instanceId"])
	}

	for _, path := range []string{
		"/v1/engines/" + instanceID,
		"/v1/engines/" + instanceID + "/metrics",
	} {
		modelField := "model"
		if strings.HasSuffix(path, "/metrics") {
			modelField = "modelId"
		}
		code, body, raw = aliasRouteRequest(t, srv, http.MethodGet, path, "sekrit", "")
		assertSanitisedDeploymentResponse(t, code, body, raw, modelField, modelCanary, servedCanary)
	}
}
