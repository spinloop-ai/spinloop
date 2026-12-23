package gateway

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/fleet"
)

func TestGatewayConsidersEveryInstanceAndSelectsDeterministically(t *testing.T) {
	engine := func(id string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"id": id})
		}))
	}
	engineA := engine("engine-a")
	defer engineA.Close()
	engineB := engine("engine-b")
	defer engineB.Close()
	engineC := engine("engine-c")
	defer engineC.Close()

	status := func(id, model string, server *httptest.Server) daemon.StatusResponse {
		_, portText, _ := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
		port, _ := strconv.Atoi(portText)
		return daemon.StatusResponse{
			InstanceID: id, State: string(daemon.StateRunning), Model: model,
			Ready: daemon.ReadyYes, LastActiveAt: "2026-01-01T00:00:00Z", IdleSeconds: 10,
			Engine: &daemon.EngineEndpoint{Host: "127.0.0.1", Port: port, Path: "/v1"},
		}
	}
	instances := []daemon.StatusResponse{
		status("engine-b", "org/shared", engineB),
		status("engine-a", "org/shared", engineA),
		status("engine-c", "org/other", engineC),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/engines", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(daemon.EngineListResponse{Instances: instances})
	})
	daemonServer := httptest.NewServer(mux)
	defer daemonServer.Close()
	host, portText, _ := net.SplitHostPort(strings.TrimPrefix(daemonServer.URL, "http://"))
	port, _ := strconv.Atoi(portText)
	cfg := &fleet.Config{Path: "fleet.yaml", Dir: t.TempDir(), Nodes: []fleet.NodeConfig{{
		Name: "box", Host: host, Port: port, Kind: fleet.KindDaemon,
	}}}
	h := New(cfg, "", Options{})

	ids := modelsList(t, h)
	if !strings.Contains(strings.Join(ids, ","), "org/shared") || !strings.Contains(strings.Join(ids, ","), "org/other") {
		t.Fatalf("models do not include every instance's model: %v", ids)
	}
	resp, body := post(t, h, "", `{"model":"org/shared","messages":[]}`)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "engine-a") {
		t.Fatalf("completion = %d %s, want deterministic engine-a", resp.StatusCode, body)
	}
}
