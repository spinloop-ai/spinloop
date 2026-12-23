package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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

func TestRetiredRoutesAndForegroundStart(t *testing.T) {
	d := multiEngineTestDaemon(t)
	srv := httptest.NewServer(d.Handler(""))
	defer srv.Close()
	for _, path := range []string{"/v1/status", "/v1/metrics", "/v1/logs", "/v1/deploy-config"} {
		if code, _ := apiRequest(t, srv, http.MethodGet, path, ""); code != http.StatusNotFound {
			t.Errorf("retired %s = %d", path, code)
		}
	}

	d.RegisterForeground()
	if code, body := apiRequest(t, srv, http.MethodPost, "/v1/start", `{"runner":"llamacpp","modelId":"org/model"}`); code != http.StatusConflict || !strings.Contains(body["error"].(string), "foreground") {
		t.Fatalf("foreground start = %d %v", code, body)
	}
	if code, body := apiRequest(t, srv, http.MethodGet, "/v1/engines/"+ForegroundInstanceID, ""); code != http.StatusOK || body["instanceId"] != ForegroundInstanceID {
		t.Fatalf("foreground status = %d %v", code, body)
	}
}
