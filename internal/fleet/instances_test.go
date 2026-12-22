package fleet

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

func TestClientRequiresExplicitInstanceWhenAmbiguous(t *testing.T) {
	instances := []daemon.StatusResponse{
		{InstanceID: "engine-b", State: "running", Model: "org/b"},
		{InstanceID: "engine-a", State: "running", Model: "org/a"},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/engines", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(daemon.EngineListResponse{Instances: instances})
	})
	mux.HandleFunc("GET /v1/engines/engine-a", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(instances[1])
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client := &Client{BaseURL: srv.URL}

	_, err := client.Status(context.Background())
	ambiguity, ok := err.(*AmbiguityError)
	if !ok || strings.Join(ambiguity.InstanceIDs, ",") != "engine-a,engine-b" {
		t.Fatalf("status error = %T %v, want explicit ambiguity", err, err)
	}
	status, err := client.StatusInstance(context.Background(), "engine-a")
	if err != nil || status.InstanceID != "engine-a" {
		t.Fatalf("explicit status = %+v, %v", status, err)
	}
}

func TestClientRejectsMalformedInstanceListAndEmptySelection(t *testing.T) {
	calls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/engines", func(w http.ResponseWriter, _ *http.Request) {
		calls++
		json.NewEncoder(w).Encode(map[string]any{"state": "running"})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client := &Client{BaseURL: srv.URL}
	if _, err := client.ListInstances(context.Background()); err == nil || !strings.Contains(err.Error(), "instances array") {
		t.Fatalf("malformed list error = %v", err)
	}
	if _, err := client.StatusInstance(context.Background(), "  "); err == nil || calls != 1 {
		t.Fatalf("empty selection error = %v, calls = %d; want validation before another request", err, calls)
	}
}

func TestDaemonNodeStartDoesNotDisplaceRunningInstance(t *testing.T) {
	started := false
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/engines", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(daemon.EngineListResponse{Instances: []daemon.StatusResponse{{
			InstanceID: "engine-1", State: "running", Model: "org/other",
		}}})
	})
	mux.HandleFunc("POST /v1/start", func(w http.ResponseWriter, _ *http.Request) {
		started = true
		w.WriteHeader(http.StatusInternalServerError)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	node := &daemonNode{name: "box", client: &Client{BaseURL: srv.URL}}

	_, err := node.StartWith(context.Background(), &inference.DeployConfig{Runner: "llamacpp", ModelID: "org/new"}, "")
	if err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("start error = %v, want no-displacement conflict", err)
	}
	if started {
		t.Fatal("node-level start contacted the daemon despite a running instance")
	}
}
