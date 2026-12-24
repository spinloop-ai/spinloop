package daemon

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func paddedAPIRequestBody(t *testing.T, value string, size int) string {
	t.Helper()
	if len(value) > size {
		t.Fatalf("test value is %d bytes, larger than %d", len(value), size)
	}
	return value + strings.Repeat(" ", size-len(value))
}

func TestStartBodyLimitBoundaryAndTrailingValues(t *testing.T) {
	d := multiEngineTestDaemon(t)
	srv := httptest.NewServer(d.Handler(""))
	defer srv.Close()
	defer func() { _, _ = d.StopAll() }()

	valid := `{"runner":"llamacpp","modelId":"org/model","serveArgs":[]}`
	code, body := apiRequest(t, srv, http.MethodPost, "/v1/start", paddedAPIRequestBody(t, valid, maxAPIRequestBytes))
	if code != http.StatusOK || body["instanceId"] == "" {
		t.Fatalf("start at the exact body limit = %d %v, want 200", code, body)
	}

	oversized := `{"runner":"llamacpp","modelId":"org/other","serveArgs":[]}`
	code, body = apiRequest(t, srv, http.MethodPost, "/v1/start", paddedAPIRequestBody(t, oversized, maxAPIRequestBytes+1))
	if code != http.StatusBadRequest || !strings.Contains(body["error"].(string), "limit") {
		t.Fatalf("oversized start = %d %v, want a body-limit 400", code, body)
	}

	trailing := valid + ` {"runner":"llamacpp","modelId":"org/trailing"}`
	code, _ = apiRequest(t, srv, http.MethodPost, "/v1/start", trailing)
	if code != http.StatusBadRequest {
		t.Fatalf("start with a trailing JSON value = %d, want 400", code)
	}
	if got := d.ListInstances().Instances; len(got) != 1 {
		t.Fatalf("rejected start bodies allocated instances: %+v", got)
	}
}

func TestEmptyStopAllResponse(t *testing.T) {
	d := multiEngineTestDaemon(t)
	srv := httptest.NewServer(d.Handler(""))
	defer srv.Close()

	code, body := apiRequest(t, srv, http.MethodPost, "/v1/stop", `{"all":true}`)
	if code != http.StatusOK || body["all"] != true {
		t.Fatalf("empty stop all = %d %v", code, body)
	}
	instances, ok := body["instances"].([]any)
	if !ok || len(instances) != 0 {
		t.Fatalf("empty stop all instances = %#v, want an explicit empty array", body["instances"])
	}
	state, _ := body["state"].(string)
	switch state {
	case string(StateIdle), string(StateRunning), string(StateStopped), string(StateCrashed):
	default:
		t.Fatalf("empty stop all state = %q, want a published state", state)
	}
}

func TestStopBodyLimitBoundaryAndTrailingValues(t *testing.T) {
	d := multiEngineTestDaemon(t)
	srv := httptest.NewServer(d.Handler(""))
	defer srv.Close()
	defer func() { _, _ = d.StopAll() }()

	code, body := apiRequest(t, srv, http.MethodPost, "/v1/start", `{"runner":"llamacpp","modelId":"org/model","serveArgs":[]}`)
	if code != http.StatusOK {
		t.Fatalf("start = %d %v", code, body)
	}
	id := body["instanceId"].(string)
	oneTarget := fmt.Sprintf(`{"instanceId":%q}`, id)

	// The first value ends exactly at the old LimitReader boundary. The second
	// target is beyond it and must not be hidden by truncation.
	oversized := paddedAPIRequestBody(t, oneTarget, maxAPIRequestBytes) + `{"all":true}`
	code, body = apiRequest(t, srv, http.MethodPost, "/v1/stop", oversized)
	if code != http.StatusBadRequest || !strings.Contains(body["error"].(string), "limit") {
		t.Fatalf("oversized stop = %d %v, want a body-limit 400", code, body)
	}
	if status, err := d.StatusFor(id); err != nil || status.State != string(StateRunning) {
		t.Fatalf("oversized stop changed the instance: status=%+v err=%v", status, err)
	}

	code, _ = apiRequest(t, srv, http.MethodPost, "/v1/stop", oneTarget+` {"all":true}`)
	if code != http.StatusBadRequest {
		t.Fatalf("stop with a trailing JSON value = %d, want 400", code)
	}
	if status, err := d.StatusFor(id); err != nil || status.State != string(StateRunning) {
		t.Fatalf("trailing-value stop changed the instance: status=%+v err=%v", status, err)
	}

	exactAll := paddedAPIRequestBody(t, `{"all":true}`, maxAPIRequestBytes)
	code, body = apiRequest(t, srv, http.MethodPost, "/v1/stop", exactAll)
	if code != http.StatusOK || body["all"] != true || len(body["instances"].([]any)) != 1 {
		t.Fatalf("stop all at the exact body limit = %d %v", code, body)
	}
}
