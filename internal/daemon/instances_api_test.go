package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/inference"
)

func multiEngineTestDaemon(t *testing.T) *Daemon {
	t.Helper()
	d := testDaemon(t, `trap 'exit 0' TERM
while true; do sleep 0.05; done`)
	// A manager has no supervisor of its own. The existing test helper's
	// supervisor is only for the older single-engine unit tests.
	d.Sup = nil
	return d
}

// registerTestInstance gives route tests a daemon-owned instance without
// starting an engine. It is test setup only, not a foreground API hook.
func registerTestInstance(d *Daemon, id string) {
	d.ensureInstances()
	d.instanceMu.Lock()
	d.instances[id] = &engineInstance{id: id, daemon: d}
	d.instanceMu.Unlock()
}

func apiRequest(t *testing.T, srv *httptest.Server, method, path, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var decoded map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, decoded
}

func newCrashedInstanceAPI(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	d := testDaemon(t, "echo crash-output; exit 3")
	d.Sup = nil
	srv := httptest.NewServer(d.Handler(""))
	t.Cleanup(func() {
		_, _ = d.StopAllForShutdown()
		srv.Close()
	})

	code, body := apiRequest(t, srv, http.MethodPost, "/v1/start", `{"runner":"llamacpp","modelId":"org/model","serveArgs":[]}`)
	if code != http.StatusOK {
		t.Fatalf("start = %d %v", code, body)
	}
	id, ok := body["instanceId"].(string)
	if !ok || id == "" {
		t.Fatalf("start response has no instance ID: %v", body)
	}
	inst, ok := d.instance(id)
	if !ok {
		t.Fatalf("started instance %q is missing", id)
	}
	waitForState(t, inst.daemon.Sup, StateCrashed)
	return srv, id
}

func TestMultiEngineAPIValidationAndInstances(t *testing.T) {
	d := multiEngineTestDaemon(t)
	srv := httptest.NewServer(d.Handler(""))
	defer srv.Close()

	if code, body := apiRequest(t, srv, http.MethodPost, "/v1/start", " \n"); code != http.StatusBadRequest || !strings.Contains(body["error"].(string), "deploy config") {
		t.Fatalf("empty start = %d %v", code, body)
	}
	if got := d.ListInstances().Instances; len(got) != 0 {
		t.Fatalf("invalid start allocated instances: %+v", got)
	}
	if code, _ := apiRequest(t, srv, http.MethodPost, "/v1/start", `{"runner":"vllm","modelId":"m"}`); code != http.StatusBadRequest {
		t.Fatalf("invalid config = %d", code)
	}
	if got := d.ListInstances().Instances; len(got) != 0 {
		t.Fatalf("invalid config allocated instances: %+v", got)
	}

	first := `{"runner":"llamacpp","modelId":"org/one","serveArgs":[]}`
	code, body := apiRequest(t, srv, http.MethodPost, "/v1/start", first)
	if code != http.StatusOK || body["instanceId"] == "" || body["state"] != "running" {
		t.Fatalf("first start = %d %v", code, body)
	}
	firstID := body["instanceId"].(string)
	second := `{"runner":"llamacpp","modelId":"org/two","serveArgs":[]}`
	code, body = apiRequest(t, srv, http.MethodPost, "/v1/start", second)
	if code != http.StatusOK || body["instanceId"] == "" || body["instanceId"] == firstID {
		t.Fatalf("second start = %d %v", code, body)
	}
	secondID := body["instanceId"].(string)

	code, body = apiRequest(t, srv, http.MethodGet, "/v1/engines", "")
	if code != http.StatusOK || len(body["instances"].([]any)) != 2 {
		t.Fatalf("list = %d %v", code, body)
	}
	code, body = apiRequest(t, srv, http.MethodGet, "/v1/engines/"+firstID, "")
	if code != http.StatusOK || body["model"] != "org/one" || body["instanceId"] != firstID {
		t.Fatalf("first status = %d %v", code, body)
	}
	code, body = apiRequest(t, srv, http.MethodGet, "/v1/engines/"+secondID+"/metrics", "")
	if code != http.StatusOK || body["modelId"] != "org/two" || body["instanceId"] != secondID {
		t.Fatalf("second metrics = %d %v", code, body)
	}

	for _, request := range []string{"", `{}`, `{"instanceId":"` + firstID + `","all":true}`} {
		if code, _ := apiRequest(t, srv, http.MethodPost, "/v1/stop", request); code != http.StatusBadRequest {
			t.Fatalf("ambiguous stop %q = %d", request, code)
		}
	}
	code, body = apiRequest(t, srv, http.MethodPost, "/v1/stop", `{"instanceId":"`+firstID+`"}`)
	if code != http.StatusOK || body["state"] != "stopped" {
		t.Fatalf("single stop = %d %v", code, body)
	}
	code, body = apiRequest(t, srv, http.MethodPost, "/v1/stop", `{"all":true}`)
	if code != http.StatusOK || body["all"] != true || len(body["instances"].([]any)) != 2 {
		t.Fatalf("stop all = %d %v", code, body)
	}
}

func TestStopCrashedInstanceAcknowledgesAndRetainsLog(t *testing.T) {
	srv, id := newCrashedInstanceAPI(t)

	code, body := apiRequest(t, srv, http.MethodPost, "/v1/stop", `{"instanceId":"`+id+`"}`)
	if code != http.StatusOK || body["state"] != string(StateStopped) {
		t.Fatalf("single stop = %d %v, want stopped", code, body)
	}
	code, status := apiRequest(t, srv, http.MethodGet, "/v1/engines/"+id, "")
	if code != http.StatusOK || status["state"] != string(StateStopped) {
		t.Fatalf("status after stop = %d %v", code, status)
	}
	code, logs := apiRequest(t, srv, http.MethodGet, "/v1/engines/"+id+"/logs", "")
	if code != http.StatusOK {
		t.Fatalf("logs after stop = %d %v", code, logs)
	}
	content, _ := logs["content"].(string)
	if !strings.Contains(content, "crash-output") {
		t.Fatalf("captured crash output was not retained: %v", logs)
	}

	code, started := apiRequest(t, srv, http.MethodPost, "/v1/start", `{"runner":"llamacpp","modelId":"org/model","serveArgs":[]}`)
	if code != http.StatusOK {
		t.Fatalf("explicit start after stop = %d %v", code, started)
	}
	newID, _ := started["instanceId"].(string)
	if newID == "" || newID == id {
		t.Fatalf("explicit start did not allocate a new instance: %v", started)
	}
	code, oldStatus := apiRequest(t, srv, http.MethodGet, "/v1/engines/"+id, "")
	if code != http.StatusOK || oldStatus["state"] != string(StateStopped) {
		t.Fatalf("old instance changed after explicit start = %d %v", code, oldStatus)
	}
}

func TestStopAllAcknowledgesCrashedInstance(t *testing.T) {
	srv, id := newCrashedInstanceAPI(t)

	code, body := apiRequest(t, srv, http.MethodPost, "/v1/stop", `{"all":true}`)
	if code != http.StatusOK {
		t.Fatalf("stop all = %d %v", code, body)
	}
	instances, ok := body["instances"].([]any)
	if !ok {
		t.Fatalf("stop-all response has no instances array: %v", body)
	}
	found := false
	for _, raw := range instances {
		instance, ok := raw.(map[string]any)
		if ok && instance["instanceId"] == id && instance["state"] == string(StateStopped) {
			found = true
		}
	}
	if !found {
		t.Fatalf("stop-all did not acknowledge %s as stopped: %v", id, body)
	}

	code, list := apiRequest(t, srv, http.MethodGet, "/v1/engines", "")
	if code != http.StatusOK {
		t.Fatalf("list after stop-all = %d %v", code, list)
	}
	listed, ok := list["instances"].([]any)
	if !ok {
		t.Fatalf("list response has no instances array: %v", list)
	}
	for _, raw := range listed {
		instance, ok := raw.(map[string]any)
		if ok && instance["instanceId"] == id && instance["state"] == string(StateStopped) {
			return
		}
	}
	t.Fatalf("instance list did not report %s as stopped: %v", id, list)
}

func TestConfigKeyWithArgvDistinguishesResolvedCommands(t *testing.T) {
	dc := inference.DeployConfig{Runner: "llamacpp", ModelID: "model.gguf"}
	first := configKeyWithArgv(dc, []string{"llama-server", "--hf-repo", "org/one", "--hf-file", "model.gguf"})
	second := configKeyWithArgv(dc, []string{"llama-server", "--hf-repo", "org/two", "--hf-file", "model.gguf"})
	if first == second {
		t.Fatal("different resolved argv produced the same instance key")
	}
}

func TestRetiredRoutes(t *testing.T) {
	d := multiEngineTestDaemon(t)
	srv := httptest.NewServer(d.Handler(""))
	defer srv.Close()
	for _, path := range []string{"/v1/status", "/v1/metrics", "/v1/logs", "/v1/deploy-config"} {
		if code, _ := apiRequest(t, srv, http.MethodGet, path, ""); code != http.StatusNotFound {
			t.Errorf("retired %s = %d", path, code)
		}
	}
}
