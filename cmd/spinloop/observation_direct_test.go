package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/metrics"
)

type directObservationFixture struct {
	server *httptest.Server
	mu     sync.Mutex
	calls  []string
}

func (f *directObservationFixture) record(r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.URL.Path+"?"+r.URL.RawQuery)
}

func (f *directObservationFixture) recordedCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func newDirectObservationFixture(t *testing.T, token string, instances []daemon.StatusResponse, logs map[string]string) *directObservationFixture {
	t.Helper()
	fixture := &directObservationFixture{}
	mux := http.NewServeMux()
	authorised := func(w http.ResponseWriter, r *http.Request) bool {
		if token == "" || r.Header.Get("Authorization") == "Bearer "+token {
			return true
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "missing or invalid bearer token"})
		return false
	}
	instance := func(id string) (daemon.StatusResponse, bool) {
		for _, inst := range instances {
			if inst.InstanceID == id {
				return inst, true
			}
		}
		return daemon.StatusResponse{}, false
	}
	mux.HandleFunc("GET /v1/engines", func(w http.ResponseWriter, r *http.Request) {
		fixture.record(r)
		if !authorised(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(daemon.EngineListResponse{Instances: instances})
	})
	mux.HandleFunc("GET /v1/engines/{instanceId}", func(w http.ResponseWriter, r *http.Request) {
		fixture.record(r)
		if !authorised(w, r) {
			return
		}
		inst, ok := instance(r.PathValue("instanceId"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(inst)
	})
	mux.HandleFunc("GET /v1/engines/{instanceId}/metrics", func(w http.ResponseWriter, r *http.Request) {
		fixture.record(r)
		if !authorised(w, r) {
			return
		}
		inst, ok := instance(r.PathValue("instanceId"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(metrics.Stats{
			InstanceID: inst.InstanceID,
			State:      inst.State,
			Runner:     inst.Runner,
			ModelID:    inst.Model,
			CPU:        &metrics.CpuStat{Utilization: 30},
			Memory:     &metrics.MemoryStat{Total: 1000, Used: 400},
		})
	})
	mux.HandleFunc("GET /v1/engines/{instanceId}/logs", func(w http.ResponseWriter, r *http.Request) {
		fixture.record(r)
		if !authorised(w, r) {
			return
		}
		id := r.PathValue("instanceId")
		if _, ok := instance(id); !ok {
			http.NotFound(w, r)
			return
		}
		content := logs[id]
		_ = json.NewEncoder(w).Encode(daemon.LogsResponse{
			Content:    content,
			NextOffset: int64(len(content)),
			Size:       int64(len(content)),
		})
	})
	fixture.server = httptest.NewServer(mux)
	t.Cleanup(fixture.server.Close)
	return fixture
}

func captureObservationCommand(t *testing.T, run func() error) (string, error) {
	t.Helper()
	var err error
	out := captureStdout(t, func() { err = run() })
	return out, err
}

func directObservationInstances(ids ...string) []daemon.StatusResponse {
	instances := make([]daemon.StatusResponse, 0, len(ids))
	for _, id := range ids {
		instances = append(instances, daemon.StatusResponse{
			InstanceID: id,
			State:      "running",
			Runner:     "llamacpp",
			Model:      "org/model",
		})
	}
	return instances
}

func TestDirectDaemonLogsReadTextWithoutFleet(t *testing.T) {
	fixture := newDirectObservationFixture(t, "", directObservationInstances("engine-1"), map[string]string{"engine-1": "direct output\n"})
	t.Chdir(t.TempDir())
	out, err := captureObservationCommand(t, func() error {
		return cmdLogs([]string{"--daemon", fixture.server.URL, "--source", "boot", "--since", "30m", "--instance", "i-0abc"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if out != "direct output\n" {
		t.Fatalf("output = %q, want the unlabelled daemon log", out)
	}
	for _, call := range fixture.recordedCalls() {
		if strings.Contains(call, "source=") || strings.Contains(call, "since=") || strings.Contains(call, "instance=") {
			t.Errorf("cloud-only query reached the daemon: %s", call)
		}
	}
}

func TestDirectDaemonLogsSelectInstanceAndEmitJSON(t *testing.T) {
	fixture := newDirectObservationFixture(t, "", directObservationInstances("engine-1", "engine-2"), map[string]string{
		"engine-1": "first output\n",
		"engine-2": "second output\n",
	})
	t.Chdir(t.TempDir())
	out, err := captureObservationCommand(t, func() error {
		return cmdLogs([]string{"--daemon", fixture.server.URL, "--instance-id", "engine-2", "--format", "json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"node": "daemon"`) || !strings.Contains(out, "second output") || strings.Contains(out, "first output") {
		t.Fatalf("JSON output = %s, want only engine-2 under the daemon label", out)
	}
	calls := fixture.recordedCalls()
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "/v1/engines/engine-2/logs?") {
		t.Fatalf("calls = %v, want only the engine-2 log route", calls)
	}
}

func TestDirectDaemonLogsReportAmbiguity(t *testing.T) {
	fixture := newDirectObservationFixture(t, "", directObservationInstances("engine-1", "engine-2"), map[string]string{
		"engine-1": "first output\n",
		"engine-2": "second output\n",
	})
	t.Chdir(t.TempDir())
	out, err := captureObservationCommand(t, func() error { return cmdLogs([]string{"--daemon", fixture.server.URL}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "engine-1") || !strings.Contains(out, "engine-2") || !strings.Contains(out, "multiple engine instances") {
		t.Fatalf("output = %q, want both IDs and an ambiguity explanation", out)
	}
	if strings.Contains(out, "first output") || strings.Contains(out, "second output") {
		t.Fatalf("output chose an arbitrary engine: %q", out)
	}
}

func TestDirectDaemonStatusAndMetricsReportAmbiguity(t *testing.T) {
	fixture := newDirectObservationFixture(t, "", directObservationInstances("engine-1", "engine-2"), nil)
	t.Chdir(t.TempDir())
	statusOut, err := captureObservationCommand(t, func() error { return cmdStatus([]string{"--daemon", fixture.server.URL}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(statusOut, "ambiguous") || !strings.Contains(statusOut, "engine-1") || !strings.Contains(statusOut, "engine-2") {
		t.Fatalf("status output = %q, want both IDs and an ambiguity", statusOut)
	}
	metricsOut, err := captureObservationCommand(t, func() error {
		return cmdMetrics([]string{"--daemon", fixture.server.URL, "--format", "json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(metricsOut, "multiple engine instances") || !strings.Contains(metricsOut, "engine-1") || !strings.Contains(metricsOut, "engine-2") {
		t.Fatalf("metrics output = %s, want both IDs and an ambiguity", metricsOut)
	}
}

func TestDirectDaemonStatusAndMetricsRetainOutputContracts(t *testing.T) {
	fixture := newDirectObservationFixture(t, "", directObservationInstances("engine-1"), nil)
	t.Chdir(t.TempDir())
	statusOut, err := captureObservationCommand(t, func() error {
		return cmdStatus([]string{"--daemon", fixture.server.URL, "--instance-id", "engine-1"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(statusOut, "NODE") || !strings.Contains(statusOut, "daemon") || !strings.Contains(statusOut, "engine-1") || !strings.Contains(statusOut, "running") {
		t.Fatalf("status output = %q, want the existing table with the selected instance", statusOut)
	}
	if strings.Contains(statusOut, `"instanceId"`) {
		t.Fatalf("status output became raw JSON: %q", statusOut)
	}
	metricsOut, err := captureObservationCommand(t, func() error {
		return cmdMetrics([]string{"--daemon", fixture.server.URL, "--instance-id", "engine-1", "--format", "json", "--cost"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(metricsOut, `"instanceId": "engine-1"`) {
		t.Fatalf("metrics output = %s, want engine-1 metrics JSON", metricsOut)
	}
	if strings.Contains(metricsOut, "cost") {
		t.Fatalf("daemon metrics unexpectedly included cloud cost: %s", metricsOut)
	}
}

func TestDirectDaemonCommandsUseTokenFile(t *testing.T) {
	fixture := newDirectObservationFixture(t, "secret", directObservationInstances("engine-1"), map[string]string{"engine-1": "authenticated output\n"})
	tokenFile := filepath.Join(t.TempDir(), "daemon-token")
	if err := os.WriteFile(tokenFile, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	for _, tt := range []struct {
		name string
		run  func() error
		want string
	}{
		{name: "logs", run: func() error { return cmdLogs([]string{"--daemon", fixture.server.URL, "--api-token-file", tokenFile}) }, want: "authenticated output"},
		{name: "status", run: func() error {
			return cmdStatus([]string{"--daemon", fixture.server.URL, "--api-token-file", tokenFile})
		}, want: "engine-1"},
		{name: "metrics", run: func() error {
			return cmdMetrics([]string{"--daemon", fixture.server.URL, "--api-token-file", tokenFile, "--format", "json"})
		}, want: "engine-1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, err := captureObservationCommand(t, tt.run)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, tt.want) {
				t.Fatalf("output = %q, want %q", out, tt.want)
			}
		})
	}
}

func TestDirectDaemonMetricsWatchRefreshesWithoutCost(t *testing.T) {
	fixture := newDirectObservationFixture(t, "", directObservationInstances("engine-1"), nil)
	t.Chdir(t.TempDir())
	previousInterval := metricsWatchInterval
	metricsWatchInterval = 10 * time.Millisecond
	t.Cleanup(func() { metricsWatchInterval = previousInterval })

	done := make(chan error, 1)
	out := captureStdout(t, func() {
		go func() {
			done <- cmdMetrics([]string{"--daemon", fixture.server.URL, "--watch", "--format", "json", "--cost"})
		}()
		deadline := time.Now().Add(2 * time.Second)
		for len(fixture.recordedCalls()) < 3 {
			if time.Now().After(deadline) {
				t.Fatal("direct metrics watch did not poll three times")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("direct metrics watch exited with an error: %v", err)
		}
	})
	if strings.Count(out, `"instanceId": "engine-1"`) < 2 {
		t.Fatalf("watch output = %q, want at least two metrics refreshes", out)
	}
	if strings.Contains(out, "cost") {
		t.Fatalf("daemon watch unexpectedly included cloud cost: %q", out)
	}
}

func TestDirectDaemonFollowResumesWithoutDuplicates(t *testing.T) {
	previousInterval := fleetLogsInterval
	fleetLogsInterval = time.Millisecond
	t.Cleanup(func() { fleetLogsInterval = previousInterval })

	var mu sync.Mutex
	polls := 0
	var offsets []string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/engines/engine-1/logs", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		polls++
		offsets = append(offsets, r.URL.Query().Get("offset"))
		seen := polls
		mu.Unlock()
		body := daemon.LogsResponse{Content: "first\n", NextOffset: 6, Size: 6}
		if seen == 2 {
			body = daemon.LogsResponse{Content: "second\n", NextOffset: 13, Size: 13}
		} else if seen > 2 {
			body = daemon.LogsResponse{NextOffset: 13, Size: 13}
		}
		_ = json.NewEncoder(w).Encode(body)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	target := directObservationTarget{node: fleet.NewDaemonNode(directDaemonNodeName, srv.URL, "", "")}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(60 * time.Millisecond)
		cancel()
	}()
	var buf bytes.Buffer
	if err := followFleetLogsLoop(ctx, target, 200, "text", &buf, "engine-1"); err != nil {
		t.Fatalf("cancelled direct follow returned an error: %v", err)
	}
	waitFleetLogPollsSettled(t, &mu, &polls)
	mu.Lock()
	gotOffsets := append([]string(nil), offsets...)
	mu.Unlock()
	if len(gotOffsets) < 3 {
		t.Fatalf("polled %d times, want at least 3: %v", len(gotOffsets), gotOffsets)
	}
	if gotOffsets[0] != "" || gotOffsets[1] != "6" || gotOffsets[2] != "13" {
		t.Fatalf("offsets = %v, want tail, 6, then 13", gotOffsets)
	}
	if strings.Count(buf.String(), "first\n") != 1 || strings.Count(buf.String(), "second\n") != 1 {
		t.Fatalf("follow output = %q, want each appended line exactly once", buf.String())
	}
}

func TestDirectDaemonRejectsBlankInstanceID(t *testing.T) {
	for _, tt := range []struct {
		name string
		run  func() error
	}{
		{name: "logs", run: func() error { return cmdLogs([]string{"--daemon", "http://127.0.0.1:4242", "--instance-id", " "}) }},
		{name: "status", run: func() error { return cmdStatus([]string{"--daemon", "http://127.0.0.1:4242", "--instance-id", " "}) }},
		{name: "metrics", run: func() error { return cmdMetrics([]string{"--daemon", "http://127.0.0.1:4242", "--instance-id", " "}) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.run()
			if err == nil || !strings.Contains(err.Error(), "instance ID must not be blank") {
				t.Fatalf("error = %v, want blank instance ID refusal", err)
			}
		})
	}
}
