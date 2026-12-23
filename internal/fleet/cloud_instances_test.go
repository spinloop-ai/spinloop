package fleet

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/daemon"
)

func TestCloudNodeKeepsDaemonInstancesSeparateFromEC2(t *testing.T) {
	stubAWSCreds(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"state": "running", "base_url": "http://198.51.100.7:8000/v1", "private_ip": "10.0.0.7",
			"engineInstances": []daemon.StatusResponse{
				{InstanceID: "engine-b", State: "running", Model: "org/b", Engine: &daemon.EngineEndpoint{Port: 8001}},
				{InstanceID: "engine-a", State: "running", Model: "org/a", Engine: &daemon.EngineEndpoint{Port: 8000}},
			},
		})
	})
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("daemonLog") != "" {
			json.NewEncoder(w).Encode(map[string]any{
				"engineInstanceId": r.URL.Query().Get("daemonLog"),
				"logs":             daemon.LogsResponse{Content: "engine-a output\n", NextOffset: 17, Size: 17},
			})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"state": "running", "instanceId": "i-ec2", "instanceType": "g6e.xlarge",
			"engineInstances": []map[string]any{
				{"instanceId": "engine-a", "state": "running", "model": "org/a", "metrics": map[string]any{"state": "running", "modelId": "org/a", "tokens": map[string]any{"running": 1}}},
				{"instanceId": "engine-b", "state": "running", "model": "org/b", "metrics": map[string]any{"state": "running", "modelId": "org/b", "tokens": map[string]any{"running": 2}}},
			},
		})
	})
	mux.HandleFunc("POST /stop", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("daemonStop") == "instance" {
			json.NewEncoder(w).Encode(map[string]any{"engineInstanceId": r.URL.Query().Get("daemonInstance"), "stopped": true})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"state": "stopped"})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	node, err := NewCloudNode("env", cloud.Config{
		StartURL: srv.URL + "/status", StatsURL: srv.URL + "/stats", StopURL: srv.URL + "/stop", Region: "us-east-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	status := StatusCall(ctx, node)
	if !status.OK() || !status.InstancesKnown || len(status.Instances) != 2 || status.Status.State != "ambiguous" {
		t.Fatalf("status = %+v, want two explicit instances", status)
	}
	for _, inst := range status.Instances {
		if inst.InstanceID == "i-ec2" || inst.InstanceID == "" {
			t.Fatalf("daemon/EC2 identifiers were mixed: %+v", inst)
		}
	}

	metrics := MetricsCall(ctx, node)
	if _, ok := metrics.Err.(*AmbiguityError); !ok {
		t.Fatalf("metrics error = %T %v, want ambiguity", metrics.Err, metrics.Err)
	}
	selected, err := node.(InstanceNode).MetricsInstance(ctx, "engine-a")
	if err != nil || selected.InstanceID != "engine-a" || selected.Tokens == nil || selected.Tokens.Running != 1 {
		t.Fatalf("selected metrics = %+v, %v", selected, err)
	}
	if got := node.(InstanceReporter).Instance().ID; got != "i-ec2" {
		t.Fatalf("EC2 identity = %q, want i-ec2", got)
	}

	statusB, err := node.(InstanceNode).StatusInstance(ctx, "engine-b")
	if err != nil || statusB.Engine == nil || statusB.Engine.Host != "198.51.100.7" || statusB.Engine.Port != 8001 {
		t.Fatalf("selected status = %+v, %v", statusB, err)
	}
	logs, err := node.(InstanceNode).LogsInstance(ctx, "engine-a", daemon.TailLog, 100)
	if err != nil || !strings.Contains(logs.Content, "engine-a output") {
		t.Fatalf("selected logs = %+v, %v", logs, err)
	}
	stopped, err := node.(InstanceNode).StopInstance(ctx, "engine-a")
	if err != nil || stopped.InstanceID != "engine-a" {
		t.Fatalf("selected stop = %+v, %v", stopped, err)
	}
}
