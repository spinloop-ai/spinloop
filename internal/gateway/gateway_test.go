package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/inference"
)

// registerCloudPlane states the control plane the gateway resolves: the
// lifecycle endpoints on the control server given, its stats endpoint beside
// them, and a region — the complete statement resolves without AWS, and the
// server's env-less stats read is what says which cloud nodes it holds. The
// registry file this used to write no longer exists: the plane is the record.
// It stubs the AWS credential chain so a signed control call still reaches
// the server. Reproduced from internal/fleet's own helper of the same name
// because it lives in a different package.
func registerCloudPlane(t *testing.T, url string) {
	t.Helper()
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIATESTTESTTESTTEST")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "no-such-file"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "no-such-file"))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

	t.Setenv("SPINLOOP_CLOUD_START_URL", url)
	t.Setenv("SPINLOOP_CLOUD_STOP_URL", url)
	t.Setenv("SPINLOOP_CLOUD_ENV_URL", url)
	t.Setenv("SPINLOOP_CLOUD_STATS_URL", url+"/stats")
	t.Setenv("SPINLOOP_CLOUD_REGION", "us-east-1")
	// The resolution is remembered per process, and each test's plane is a
	// different server: every test must resolve its own.
	cloud.ForgetPlanes()
	t.Cleanup(cloud.ForgetPlanes)
}

// fakeNode is one machine: its daemon's control API and, once running, its
// engine's real HTTP endpoint on the port the daemon reports — so the
// gateway's proxy path is exercised end to end against a listener, not a
// stub. The engine's port is reserved at construction and occupied only when
// the engine is meant to be up, which is what readiness means here.
type fakeNode struct {
	mu sync.Mutex
	// state and what the daemon reports serving.
	state       string
	model       string
	servedName  string
	contextSize int
	// ready is what the daemon reports for `ready`: daemon.ReadyYes,
	// daemon.ReadyNo, or empty for a daemon whose reading has not landed —
	// an older build, or a runner with no known health-check convention.
	ready string
	// engineAuth, when set, is what the engine requires as its key.
	engineAuth string
	// startErr and startStatus are a refused start's reply.
	startErr    string
	startStatus int
	// engineDelay is how long after a start the engine listens.
	engineDelay time.Duration
	// noEngine keeps the engine down even after an accepted start:
	// readiness can only come from the daemon's own reading.
	noEngine bool
	// loopbackOnly is what the daemon reports for its engine's bind.
	loopbackOnly bool
	// started counts accepted starts; pushed is the last config and key.
	started   int
	pushed    *inference.DeployConfig
	pushedKey string
	// engineGotAuth is the last authorisation the engine itself saw.
	engineGotAuth string
	// engineGotBody is the last request body the engine itself read.
	engineGotBody string
	// statusHits counts status calls, so a burst's fan-out is countable.
	statusHits int

	daemonSrv  *httptest.Server
	engine     *http.Server
	engineLn   net.Listener
	enginePort int
}

func newFakeNode(t *testing.T, state, model string) *fakeNode {
	t.Helper()
	f := &fakeNode{state: state, model: model}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.enginePort = ln.Addr().(*net.TCPAddr).Port
	ln.Close() // free it until the engine is meant to be up
	f.engine = &http.Server{Handler: f.engineHandler()}
	// A node already running has its engine up: its port answers.
	if state == string(daemon.StateRunning) {
		f.upAsEngine()
	}
	f.daemonSrv = httptest.NewServer(f.daemonMux())
	t.Cleanup(func() {
		f.daemonSrv.Close()
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.engineLn != nil {
			f.engineLn.Close()
		}
	})
	return f
}

// engineHandler is the engine itself: it checks its key, streams when asked,
// and fails when told to.
func (f *fakeNode) engineHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.engineGotAuth = r.Header.Get("Authorization")
		auth := f.engineAuth
		f.mu.Unlock()
		if auth != "" && f.engineGotAuth != "Bearer "+auth {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":"bad key"}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.engineGotBody = string(body)
		f.mu.Unlock()
		switch {
		case strings.Contains(string(body), `"stream":true`):
			w.Header().Set("Content-Type", "text/event-stream")
			fl := w.(http.Flusher)
			for _, chunk := range []string{"data: one\n\n", "data: two\n\n", "data: [DONE]\n\n"} {
				io.WriteString(w, chunk)
				fl.Flush()
			}
		case strings.Contains(string(body), `"fail":true`):
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":"the engine is on fire"}`)
		default:
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"cmpl-1","object":"chat.completion","choices":[{"message":{"role":"assistant","content":"hello"}}]}`)
		}
	})
}

func (f *fakeNode) daemonMux() *http.ServeMux {
	const instanceID = "engine-1"
	status := func() daemon.StatusResponse {
		resp := daemon.StatusResponse{
			InstanceID: instanceID, State: f.state, Model: f.model,
			ServedName: f.servedName, ContextSize: f.contextSize,
		}
		if f.state == string(daemon.StateRunning) {
			resp.Engine = &daemon.EngineEndpoint{
				Port:         f.enginePort,
				LoopbackOnly: f.loopbackOnly,
				RequiresKey:  f.engineAuth != "",
			}
			resp.Ready = f.ready
		}
		return resp
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/engines", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.statusHits++
		json.NewEncoder(w).Encode(daemon.EngineListResponse{Instances: []daemon.StatusResponse{status()}})
	})
	mux.HandleFunc("GET /v1/engines/"+instanceID, func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		json.NewEncoder(w).Encode(status())
	})
	mux.HandleFunc("/v1/start", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		if f.started > 0 && f.state == string(daemon.StateRunning) && f.startErr == "" {
			// The daemon's own conflict: another start while one runs.
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(daemon.Error{Error: "an engine is already running"})
			f.mu.Unlock()
			return
		}
		if f.startErr != "" {
			status := f.startStatus
			if status == 0 {
				status = http.StatusBadRequest
			}
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(daemon.Error{Error: f.startErr})
			f.mu.Unlock()
			return
		}
		var req daemon.StartRequest
		json.NewDecoder(r.Body).Decode(&req)
		dc := req.DeployConfig
		f.pushed = &dc
		f.pushedKey = req.EngineAPIKey
		f.started++
		f.state = string(daemon.StateRunning)
		if dc.ModelID != "" {
			f.model = dc.ModelID
		}
		f.servedName = dc.ServedModelName
		f.contextSize = dc.ContextSize
		delay := f.engineDelay
		noEngine := f.noEngine
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(daemon.StatusResponse{InstanceID: instanceID, State: f.state, Model: f.model})
		f.mu.Unlock()
		if !noEngine {
			go func() {
				time.Sleep(delay)
				f.upAsEngine()
			}()
		}
	})
	return mux
}

// upAsEngine occupies the reserved port, which readiness probes and the proxy
// both dial.
func (f *fakeNode) upAsEngine() {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(f.enginePort)))
	if err != nil {
		return
	}
	f.mu.Lock()
	f.engineLn = ln
	f.mu.Unlock()
	go f.engine.Serve(ln)
}

// nodeConfig is the fleet-file entry pointing at this fake.
func (f *fakeNode) nodeConfig(name string) fleet.NodeConfig {
	host, port, _ := net.SplitHostPort(strings.TrimPrefix(f.daemonSrv.URL, "http://"))
	p, _ := strconv.Atoi(port)
	return fleet.NodeConfig{Name: name, Host: host, Port: p, Kind: fleet.KindDaemon}
}

// fleetOf builds a Config over the fakes, in the order given.
func fleetOf(t *testing.T, names []string, nodes ...*fakeNode) *fleet.Config {
	t.Helper()
	cfg := &fleet.Config{Path: "fleet.yaml", Dir: t.TempDir()}
	for i, n := range nodes {
		cfg.Nodes = append(cfg.Nodes, n.nodeConfig(names[i]))
	}
	return cfg
}

// cfgForOf is a per-node source resolver from a table: what each node's own
// Spinloop source would resolve to, or its refusal.
func cfgForOf(t *testing.T, table map[string]inference.DeployConfig, refused map[string]string) fleet.ConfigFor {
	return func(entry fleet.NodeConfig) (inference.DeployConfig, error) {
		if msg, ok := refused[entry.Name]; ok {
			return inference.DeployConfig{}, fmt.Errorf("%s", msg)
		}
		dc, ok := table[entry.Name]
		if !ok {
			return inference.DeployConfig{}, fmt.Errorf("node %q names no Spinloop source: no `file` field, no alias, no subdirectory", entry.Name)
		}
		return dc, nil
	}
}

// post sends one completion request to a handler and returns the reply.
func post(t *testing.T, h http.Handler, token string, body string) (*http.Response, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://gw/v1/chat/completions", strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	data, _ := io.ReadAll(rec.Result().Body)
	return rec.Result(), string(data)
}

// --- the surface ----------------------------------------------------------

func TestListenRefusesTokenlessNonLoopback(t *testing.T) {
	_, err := Listen("0.0.0.0:0", "")
	if err == nil {
		t.Fatal("a tokenless non-loopback listen should be refused")
	}
	for _, want := range []string{"--api-token-file", "SPINLOOP_GATEWAY_API_TOKEN", "OPENAI_API_KEY", "--api-token"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should name %q, got: %v", want, err)
		}
	}
	ln, err := Listen("127.0.0.1:0", "")
	if err != nil {
		t.Fatalf("a tokenless loopback listen is allowed: %v", err)
	}
	ln.Close()
}

func TestCallerAuthentication(t *testing.T) {
	cfg := fleetOf(t, []string{"box"}, newFakeNode(t, string(daemon.StateIdle), ""))
	h := New(cfg, "secret", Options{})

	// Missing and wrong tokens are 401, and no node is contacted.
	for _, tok := range []string{"", "wrong"} {
		req := httptest.NewRequest(http.MethodGet, "http://gw/health", nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("token %q: HTTP %d, want 401", tok, rec.Code)
		}
	}

	// The right one is through.
	req := httptest.NewRequest(http.MethodGet, "http://gw/health", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("right token: HTTP %d, want 200", rec.Code)
	}
}

func TestTokenlessLoopbackServesWithoutAuth(t *testing.T) {
	cfg := fleetOf(t, []string{"box"}, newFakeNode(t, string(daemon.StateIdle), ""))
	h := New(cfg, "", Options{})
	req := httptest.NewRequest(http.MethodGet, "http://gw/health", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d, want 200 with no token", rec.Code)
	}
}

func TestHealthReportsVersion(t *testing.T) {
	cfg := fleetOf(t, []string{"box"}, newFakeNode(t, string(daemon.StateIdle), ""))
	h := New(cfg, "", Options{Version: "1.56.0"})
	req := httptest.NewRequest(http.MethodGet, "http://gw/health", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d, want 200", rec.Code)
	}
	var body struct {
		OK      bool   `json:"ok"`
		Version string `json:"version"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("health body is not JSON: %v", err)
	}
	if !body.OK {
		t.Errorf("health body missing ok: %s", rec.Body.String())
	}
	if body.Version != "1.56.0" {
		t.Errorf("version = %q, want %q", body.Version, "1.56.0")
	}
}

func TestHealthDefaultsVersionToDev(t *testing.T) {
	cfg := fleetOf(t, []string{"box"}, newFakeNode(t, string(daemon.StateIdle), ""))
	h := New(cfg, "", Options{})
	req := httptest.NewRequest(http.MethodGet, "http://gw/health", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d, want 200", rec.Code)
	}
	var body struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("health body is not JSON: %v", err)
	}
	if body.Version != "dev" {
		t.Errorf("version = %q, want %q", body.Version, "dev")
	}
}

func TestHealthTouchesNoNode(t *testing.T) {
	// A node on a dead port: unreachable, but health must not care.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	cfg := &fleet.Config{Path: "fleet.yaml", Dir: t.TempDir(), Nodes: []fleet.NodeConfig{
		{Name: "down", Host: "127.0.0.1", Port: port, Kind: fleet.KindDaemon},
	}}
	h := New(cfg, "", Options{})
	req := httptest.NewRequest(http.MethodGet, "http://gw/health", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("health with every node down: HTTP %d, want 200", rec.Code)
	}
}

func TestUnknownPathNamesTheSurface(t *testing.T) {
	cfg := fleetOf(t, []string{"box"}, newFakeNode(t, string(daemon.StateIdle), ""))
	h := New(cfg, "", Options{})
	req := httptest.NewRequest(http.MethodGet, "http://gw/v1/embeddings", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("HTTP %d, want 404", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"/v1/models", "/v1/chat/completions", "/v1/completions", "/v1/fleet", "/health"} {
		if !strings.Contains(body, want) {
			t.Errorf("404 should name %s, got: %s", want, body)
		}
	}
}

// --- models ----------------------------------------------------------------

// modelsItems makes one models request and returns the list items it lists.
func modelsItems(t *testing.T, h http.Handler) []map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://gw/v1/models", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d, want 200", rec.Code)
	}
	var list struct {
		Data []map[string]any `json:"data"`
	}
	json.NewDecoder(rec.Body).Decode(&list)
	return list.Data
}

// modelsList makes one models request and returns the ids it lists.
func modelsList(t *testing.T, h http.Handler) []string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://gw/v1/models", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d, want 200", rec.Code)
	}
	var list struct {
		Data []map[string]any `json:"data"`
	}
	json.NewDecoder(rec.Body).Decode(&list)
	var ids []string
	for _, m := range list.Data {
		ids = append(ids, m["id"].(string))
	}
	return ids
}

func TestModelsListsWhatIsRunning(t *testing.T) {
	aliased := newFakeNode(t, string(daemon.StateRunning), "org/model")
	aliased.servedName = "the-alias"
	plain := newFakeNode(t, string(daemon.StateRunning), "org/other")
	stopped := newFakeNode(t, string(daemon.StateStopped), "org/stale")
	cfg := fleetOf(t, []string{"aliased", "plain", "stopped"}, aliased, plain, stopped)
	h := New(cfg, "", Options{})

	ids := modelsList(t, h)
	if !slices.Contains(ids, "the-alias") || !slices.Contains(ids, "org/other") {
		t.Errorf("models should list the running names, got %v", ids)
	}
	if slices.Contains(ids, "org/stale") {
		t.Error("a stopped node with no resolved source contributes nothing")
	}
}

// A running node's reported context size rides the list beside its model, so a
// client can configure the harness's model with the window the engine serves.
func TestModelsListsARunningNodesContextSize(t *testing.T) {
	node := newFakeNode(t, string(daemon.StateRunning), "org/model")
	node.contextSize = 196608
	cfg := fleetOf(t, []string{"box"}, node)
	h := New(cfg, "", Options{})

	items := modelsItems(t, h)
	if len(items) != 1 {
		t.Fatalf("models = %v, want one item", items)
	}
	if items[0]["id"] != "org/model" || items[0]["contextSize"] != 196608.0 {
		t.Errorf("item = %v, want the model with its reported context size", items[0])
	}
}

// A stopped wakeable node lists the context size the config it would start
// with declares, under the same served-name-first naming.
func TestModelsListsAWakeableNodesContextSize(t *testing.T) {
	live := newFakeNode(t, string(daemon.StateRunning), "org/live")
	cold := newFakeNode(t, string(daemon.StateStopped), "")
	cfg := fleetOf(t, []string{"live", "cold"}, live, cold)
	h := New(cfg, "", Options{ConfigFor: cfgForOf(t,
		map[string]inference.DeployConfig{
			"live": {Runner: "llamacpp", ModelID: "org/live"},
			"cold": {Runner: "llamacpp", ModelID: "org/cold", ServedModelName: "cold", ContextSize: 131072},
		},
		nil)})

	items := modelsItems(t, h)
	var coldItem map[string]any
	for _, item := range items {
		if item["id"] == "cold" {
			coldItem = item
		}
	}
	if coldItem == nil {
		t.Fatalf("models = %v, want the wakeable model listed", items)
	}
	if coldItem["contextSize"] != 131072.0 {
		t.Errorf("cold item = %v, want the context size its config declares", coldItem)
	}
}

// A node that reports no context size is listed without one — the same terms
// it is listed without a served name today.
func TestModelsListsAModelWithoutAReportedContextSize(t *testing.T) {
	node := newFakeNode(t, string(daemon.StateRunning), "org/model")
	cfg := fleetOf(t, []string{"box"}, node)
	h := New(cfg, "", Options{})

	items := modelsItems(t, h)
	if len(items) != 1 {
		t.Fatalf("models = %v, want one item", items)
	}
	if _, ok := items[0]["contextSize"]; ok {
		t.Errorf("an unreported context size should be absent, got %v", items[0])
	}
}

func TestModelsEmptyWhenNothingIsReachable(t *testing.T) {
	cfg := fleetOf(t, []string{"box"}, newFakeNode(t, string(daemon.StateIdle), ""))
	h := New(cfg, "", Options{})
	if ids := modelsList(t, h); len(ids) != 0 {
		t.Errorf("nothing reachable is an empty list, not %v", ids)
	}
}

// With waking allowed, a node that is not running contributes the model its
// own source describes — the served name when the source gives one — so a
// client sees the models it can ask for, not only the ones answering now.
func TestModelsListsWhatAWakeCanStart(t *testing.T) {
	live := newFakeNode(t, string(daemon.StateRunning), "org/live")
	cold := newFakeNode(t, string(daemon.StateStopped), "")
	cfg := fleetOf(t, []string{"live", "cold"}, live, cold)
	h := New(cfg, "", Options{ConfigFor: cfgForOf(t,
		map[string]inference.DeployConfig{
			"live": {Runner: "llamacpp", ModelID: "org/live"},
			"cold": {Runner: "llamacpp", ModelID: "org/cold", ServedModelName: "cold"},
		},
		nil)})

	ids := modelsList(t, h)
	if !slices.Contains(ids, "org/live") || !slices.Contains(ids, "cold") {
		t.Errorf("models should list what runs and what a wake can start, got %v", ids)
	}
	if slices.Contains(ids, "org/cold") {
		t.Error("the source's served name, not its model id, is what a request names")
	}
}

// A running engine is never displaced to make room, so a running node lists
// what it reports and nothing its source describes.
func TestRunningNodeListsOnlyWhatItReports(t *testing.T) {
	node := newFakeNode(t, string(daemon.StateRunning), "org/live")
	cfg := fleetOf(t, []string{"box"}, node)
	h := New(cfg, "", Options{ConfigFor: cfgForOf(t,
		map[string]inference.DeployConfig{"box": {Runner: "llamacpp", ModelID: "org/other"}},
		nil)})
	if ids := modelsList(t, h); len(ids) != 1 || ids[0] != "org/live" {
		t.Errorf("a running node lists what it reports, got %v", ids)
	}
}

// With the fleet's wake off, nothing is started, so nothing is listed beyond
// what answers now.
func TestModelsListsOnlyWhatRunsWhenWakeIsOff(t *testing.T) {
	cold := newFakeNode(t, string(daemon.StateStopped), "")
	cfg := fleetOf(t, []string{"cold"}, cold)
	cfg.WakePolicy = fleet.WakeOff
	h := New(cfg, "", Options{ConfigFor: cfgForOf(t,
		map[string]inference.DeployConfig{"cold": {Runner: "llamacpp", ModelID: "org/cold"}},
		nil)})
	if ids := modelsList(t, h); len(ids) != 0 {
		t.Errorf("with wake off a stopped node's model is not listed, got %v", ids)
	}
}

// A deployed-but-stopped cloud node's model comes from its own
// stats reply — the node's stored deploy config, read directly by
// the stats Lambda — not from its status reply, which carries no deploy
// facts while the node is stopped, and not from a Spinloop source.
// So it is wakeable and listed the same as a daemon node's, under the same
// served-name-first naming: the stats reply carries the served name beside
// the model id, so a stopped node lists the same name it would report
// while running rather than the bare model id.
func TestModelsListsADeployedCloudNode(t *testing.T) {
	url, _ := cloudControlServer(t, "env")
	registerCloudPlane(t, url)
	cfg := &fleet.Config{Path: "fleet.yaml", Dir: t.TempDir(), Nodes: []fleet.NodeConfig{
		{Name: "env", Kind: fleet.KindCloud},
	}}
	h := New(cfg, "", Options{})
	m := h.wakeableModels(context.Background())
	if got := m["env"].Name; got != "deployed" {
		t.Errorf("wakeableModels()[env] = %q, want the served name from its stats reply", got)
	}
	if got := m["env"].ContextSize; got != 196608 {
		t.Errorf("wakeableModels()[env].ContextSize = %d, want the context size from its stats reply", got)
	}
}

// A cloud node the plane does not hold is not a cloud node at all:
// the inventory settles that before any stats read, so it has nothing to be
// woken with and is not listed.
func TestModelsLeavesOutAnUndeployedCloudNode(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"state":"undeployed"}`))
	})
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("env") == "" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"nodes":[]}`) // the plane holds nothing
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"cannot read deploy config: run spinloop cloud deploy first"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	registerCloudPlane(t, srv.URL)

	cfg := &fleet.Config{Path: "fleet.yaml", Dir: t.TempDir(), Nodes: []fleet.NodeConfig{
		{Name: "env", Kind: fleet.KindCloud},
	}}
	h := New(cfg, "", Options{})
	if m := h.wakeableModels(context.Background()); len(m) != 0 {
		t.Errorf("an undeployed cloud node has nothing to start it with, got %v", m)
	}
}

// A cloud node with its own wake disabled is not listed, even though it is
// deployed, and even under a fleet that wakes.
func TestModelsLeavesOutACloudNodeWithWakeDisabled(t *testing.T) {
	url, _ := cloudControlServer(t, "env")
	registerCloudPlane(t, url)
	cfg := &fleet.Config{Path: "fleet.yaml", Dir: t.TempDir(), Nodes: []fleet.NodeConfig{
		{Name: "env", Kind: fleet.KindCloud, WakePolicy: fleet.WakeOff},
	}}
	h := New(cfg, "", Options{})
	if m := h.wakeableModels(context.Background()); len(m) != 0 {
		t.Errorf("a node with its own wake disabled should not be listed, got %v", m)
	}
}

// A cloud node the plane does not hold fails before any
// control call, naming the node the way a daemon node with no resolvable
// Spinloop source would.
func TestCloudConfigForACloudNodeThePlaneDoesNotHold(t *testing.T) {
	url, _ := cloudControlServer(t, "env")
	registerCloudPlane(t, url)
	cfg := &fleet.Config{Path: "fleet.yaml", Dir: t.TempDir(), Nodes: []fleet.NodeConfig{
		{Name: "elsewhere", Kind: fleet.KindCloud},
	}}
	h := New(cfg, "", Options{})
	cfgFor := h.cloudConfigFor(context.Background())
	if _, err := cfgFor(fleet.NodeConfig{Name: "elsewhere", Kind: fleet.KindCloud}); err == nil ||
		!strings.Contains(err.Error(), "elsewhere") {
		t.Errorf("a name the plane does not hold should fail naming it, got %v", err)
	}
}

// Two sources describing one model list it once.
func TestModelsListsASharedSourceModelOnce(t *testing.T) {
	a := newFakeNode(t, string(daemon.StateStopped), "")
	b := newFakeNode(t, string(daemon.StateStopped), "")
	cfg := fleetOf(t, []string{"a", "b"}, a, b)
	h := New(cfg, "", Options{ConfigFor: cfgForOf(t,
		map[string]inference.DeployConfig{
			"a": {Runner: "llamacpp", ModelID: "org/same"},
			"b": {Runner: "llamacpp", ModelID: "org/same"},
		},
		nil)})
	ids := modelsList(t, h)
	if len(ids) != 1 || ids[0] != "org/same" {
		t.Errorf("a model two sources describe is listed once, got %v", ids)
	}
}

// A burst of models requests resolves each node's source once; a request
// after the reading ages resolves it again.
func TestModelsResolvesEachSourceOnce(t *testing.T) {
	cold := newFakeNode(t, string(daemon.StateStopped), "")
	cfg := fleetOf(t, []string{"cold"}, cold)
	now := time.Now()
	calls := 0
	h := New(cfg, "", Options{
		Now: func() time.Time { return now },
		ConfigFor: func(entry fleet.NodeConfig) (inference.DeployConfig, error) {
			calls++
			return inference.DeployConfig{Runner: "llamacpp", ModelID: "org/cold"}, nil
		},
	})
	for range 3 {
		modelsList(t, h)
	}
	if calls != 1 {
		t.Fatalf("a burst of three resolved the source %d times, want once", calls)
	}
	now = now.Add(sourcesTTL + time.Second)
	modelsList(t, h)
	if calls != 2 {
		t.Fatalf("the aged reading should have resolved the source once more, got %d total", calls)
	}
}

// --- topology -----------------------------------------------------------------

// topologyFetch makes one topology request and returns the decoded reply,
// failing the test when the reply is not a 200 topology.
func topologyFetch(t *testing.T, h http.Handler, token string) *Topology {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://gw/v1/fleet", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d, want 200: %s", rec.Code, rec.Body.String())
	}
	topo := new(Topology)
	if err := json.NewDecoder(rec.Body).Decode(topo); err != nil {
		t.Fatalf("the reply is not a topology: %v", err)
	}
	return topo
}

// The reply joins the reading with the file's claims: tags and settings as
// declared, serving facts as reported, in the file's order.
func TestTopologyReportsTheFleet(t *testing.T) {
	live := newFakeNode(t, string(daemon.StateRunning), "org/live")
	live.servedName = "the-alias"
	live.ready = daemon.ReadyYes
	cold := newFakeNode(t, string(daemon.StateStopped), "")
	cfg := fleetOf(t, []string{"gpu-a", "cpu-a"}, live, cold)
	cfg.Nodes[0].Tags = map[string]string{"gpu": "a100", "region": "eu"}
	cfg.Nodes[1].Tags = map[string]string{"cpu": "big"}
	cfg.Prefer = fleet.PreferActive
	h := New(cfg, "", Options{ConfigFor: cfgForOf(t,
		map[string]inference.DeployConfig{"cpu-a": {Runner: "llamacpp", ModelID: "org/cold"}},
		nil)})

	topo := topologyFetch(t, h, "")
	if !topo.Wake {
		t.Error("a fleet that declares no wake policy wakes; the reply should say so")
	}
	if topo.Prefer != "active" {
		t.Errorf("prefer should be the file's, got %q", topo.Prefer)
	}
	if len(topo.Nodes) != 2 || topo.Nodes[0].Name != "gpu-a" || topo.Nodes[1].Name != "cpu-a" {
		t.Fatalf("nodes should be in the file's order, got %+v", topo.Nodes)
	}
	gpu := topo.Nodes[0]
	if gpu.Kind != fleet.KindDaemon || gpu.Tags["gpu"] != "a100" || gpu.Tags["region"] != "eu" {
		t.Errorf("the file's claims should ride on the node, got %+v", gpu)
	}
	if gpu.State != string(daemon.StateRunning) || gpu.Model != "org/live" ||
		gpu.ServedName != "the-alias" || gpu.Ready != daemon.ReadyYes {
		t.Errorf("a running node reports what it serves, got %+v", gpu)
	}
	if gpu.WakeableModel != "" {
		t.Errorf("a running engine is never displaced, so it names no wakeable model, got %q", gpu.WakeableModel)
	}
	cpu := topo.Nodes[1]
	if cpu.State != string(daemon.StateStopped) || cpu.WakeableModel != "org/cold" {
		t.Errorf("a stopped node names what a request would start it with, got %+v", cpu)
	}
}

// A node that does not answer is reported in its place, the way the fleet's
// own views report it; the rest of the reply stands.
func TestTopologyReportsADeadNodeInPlace(t *testing.T) {
	live := newFakeNode(t, string(daemon.StateRunning), "org/live")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	cfg := fleetOf(t, []string{"gpu-a", "down"}, live)
	cfg.Nodes = append(cfg.Nodes, fleet.NodeConfig{
		Name: "down", Host: "127.0.0.1", Port: port, Kind: fleet.KindDaemon,
	})
	h := New(cfg, "", Options{})

	topo := topologyFetch(t, h, "")
	if len(topo.Nodes) != 2 {
		t.Fatalf("both nodes should be reported, got %+v", topo.Nodes)
	}
	if topo.Nodes[0].State != string(daemon.StateRunning) {
		t.Errorf("the live node should report as it is, got %+v", topo.Nodes[0])
	}
	dead := topo.Nodes[1]
	if dead.State != string(fleet.OutcomeUnreachable) || dead.Detail == "" {
		t.Errorf("a dead node is reported with its outcome and its detail, got %+v", dead)
	}
	if dead.Model != "" || dead.WakeableModel != "" {
		t.Errorf("a node that does not answer reports no serving facts, got %+v", dead)
	}
}

// Settings the file does not declare are absent from the reply, not filled
// with defaults a consumer could mistake for a declaration.
func TestTopologySettingsAbsentWhereUndeclared(t *testing.T) {
	node := newFakeNode(t, string(daemon.StateIdle), "")
	cfg := fleetOf(t, []string{"box"}, node)
	h := New(cfg, "", Options{})

	req := httptest.NewRequest(http.MethodGet, "http://gw/v1/fleet", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var raw map[string]json.RawMessage
	if err := json.NewDecoder(rec.Body).Decode(&raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["prefer"]; ok {
		t.Error("an undeclared preference should be absent, not default-filled")
	}
	if _, ok := raw["concurrency"]; ok {
		t.Error("the topology carries no concurrency limits: they are the factory's own to declare")
	}
	var nodes []json.RawMessage
	if err := json.Unmarshal(raw["nodes"], &nodes); err != nil {
		t.Fatalf("nodes should be an array: %v", err)
	}
	if len(nodes) != 1 {
		t.Fatalf("one node should be reported, got %d", len(nodes))
	}
	var first map[string]json.RawMessage
	if err := json.Unmarshal(nodes[0], &first); err != nil {
		t.Fatalf("the node should be an object: %v", err)
	}
	if _, ok := first["tags"]; ok {
		t.Error("a node the file gives no tags should carry none")
	}
}

// With the fleet's wake off, no node is started on a request, so no node
// names a wakeable model — and the reply says the fleet does not wake.
func TestTopologyNamesNoWakeableModelWhenWakeIsOff(t *testing.T) {
	cold := newFakeNode(t, string(daemon.StateStopped), "")
	cfg := fleetOf(t, []string{"cold"}, cold)
	cfg.WakePolicy = fleet.WakeOff
	h := New(cfg, "", Options{ConfigFor: cfgForOf(t,
		map[string]inference.DeployConfig{"cold": {Runner: "llamacpp", ModelID: "org/cold"}},
		nil)})

	topo := topologyFetch(t, h, "")
	if topo.Wake {
		t.Error("the reply should say the fleet does not wake")
	}
	if got := topo.Nodes[0].WakeableModel; got != "" {
		t.Errorf("nothing is started when wake is off, got %q", got)
	}
}

// The topology rides the gateway's own authentication: the token through,
// its absence refused as on every other path.
func TestTopologyBehindTheCallerToken(t *testing.T) {
	cfg := fleetOf(t, []string{"box"}, newFakeNode(t, string(daemon.StateIdle), ""))
	h := New(cfg, "secret", Options{})

	req := httptest.NewRequest(http.MethodGet, "http://gw/v1/fleet", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: HTTP %d, want 401", rec.Code)
	}
	if topo := topologyFetch(t, h, "secret"); len(topo.Nodes) != 1 {
		t.Fatalf("the token gets the topology, got %+v", topo)
	}
}

// --- routing ----------------------------------------------------------------

func TestRequestGoesToTheNodeServingItsModel(t *testing.T) {
	t.Setenv("RIGHT_ENGINE_KEY", "engine-key")
	right := newFakeNode(t, string(daemon.StateRunning), "org/wanted")
	wrong := newFakeNode(t, string(daemon.StateRunning), "org/other")
	cfg := fleetOf(t, []string{"right", "wrong"}, right, wrong)
	cfg.Nodes[0].EngineTokenEnv = "RIGHT_ENGINE_KEY"
	right.engineAuth = "engine-key"
	h := New(cfg, "caller-token", Options{})

	resp, body := post(t, h, "caller-token", `{"model":"org/wanted","messages":[]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP %d, body %s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "hello") {
		t.Errorf("the engine's reply did not reach the caller: %s", body)
	}
	right.mu.Lock()
	defer right.mu.Unlock()
	// The engine got its own key, not the caller's token.
	if right.engineGotAuth != "Bearer engine-key" {
		t.Errorf("engine saw %q, want the fleet's key", right.engineGotAuth)
	}
	if strings.Contains(right.engineGotAuth, "caller-token") {
		t.Error("the caller's token travelled past the gateway")
	}
}

func TestRequestNamesNoModel(t *testing.T) {
	node := newFakeNode(t, string(daemon.StateRunning), "org/wanted")
	cfg := fleetOf(t, []string{"box"}, node)
	h := New(cfg, "", Options{})
	resp, body := post(t, h, "", `{"messages":[]}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("HTTP %d, want 400", resp.StatusCode)
	}
	if !strings.Contains(body, "no model") {
		t.Errorf("the refusal should say the request names no model: %s", body)
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if node.statusHits != 0 {
		t.Error("a refused request contacted a node")
	}
}

func TestStreamedReplyPassesThrough(t *testing.T) {
	node := newFakeNode(t, string(daemon.StateRunning), "org/wanted")
	cfg := fleetOf(t, []string{"box"}, node)
	h := New(cfg, "", Options{})
	resp, body := post(t, h, "", `{"model":"org/wanted","stream":true}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP %d, body %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Errorf("content type = %q, want the engine's stream type", resp.Header.Get("Content-Type"))
	}
	for _, want := range []string{"data: one", "data: two", "data: [DONE]"} {
		if !strings.Contains(body, want) {
			t.Errorf("stream lost %q: %s", want, body)
		}
	}
}

func TestEngineRefusalIsTheCallersError(t *testing.T) {
	t.Setenv("KEY", "k")
	failing := newFakeNode(t, string(daemon.StateRunning), "org/wanted")
	other := newFakeNode(t, string(daemon.StateRunning), "org/wanted")
	cfg := fleetOf(t, []string{"failing", "other"}, failing, other)
	h := New(cfg, "", Options{})

	resp, body := post(t, h, "", `{"model":"org/wanted","fail":true}`)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("the engine's 500 is the caller's: HTTP %d, body %s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "on fire") {
		t.Errorf("the engine's own refusal should reach the caller: %s", body)
	}
	other.mu.Lock()
	defer other.mu.Unlock()
	// The other node was never tried: its engine saw no request at all.
	if other.engineGotAuth != "" {
		t.Error("a failed request was retried at another node")
	}
}

func TestEngineDownFailsNamingTheNode(t *testing.T) {
	node := newFakeNode(t, string(daemon.StateRunning), "org/wanted")
	cfg := fleetOf(t, []string{"box"}, node)
	h := New(cfg, "", Options{})
	node.mu.Lock()
	node.engineLn.Close() // the engine dies while the daemon still reports it
	node.mu.Unlock()

	resp, body := post(t, h, "", `{"model":"org/wanted"}`)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("HTTP %d, want 502: %s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "box") {
		t.Errorf("the failure should name the node: %s", body)
	}
}

// A node reached by a non-loopback name with a loopback-bound engine, without
// an override, is not a candidate; the mark carries the daemon's explanation,
// which names the bind and the fix.
func TestReachableMarksLoopbackBoundEngines(t *testing.T) {
	cfg := &fleet.Config{Path: "fleet.yaml", Dir: t.TempDir(), Nodes: []fleet.NodeConfig{
		{Name: "bound", Host: "remote-box", Kind: fleet.KindDaemon, Port: 14242},
		{Name: "overridden", Host: "remote-box", Kind: fleet.KindDaemon, Port: 14243,
			Engine: &fleet.EngineOverride{Host: "proxy.local", Port: 9000, Path: "/v1"}},
	}}
	h := New(cfg, "", Options{})
	results := []fleet.NodeResult{
		{Name: "bound", Outcome: fleet.OutcomeOK, Status: daemon.StatusResponse{
			State: string(daemon.StateRunning), Model: "m",
			Engine: &daemon.EngineEndpoint{Port: 8080, LoopbackOnly: true},
		}},
		{Name: "overridden", Outcome: fleet.OutcomeOK, Status: daemon.StatusResponse{
			State: string(daemon.StateRunning), Model: "m",
			Engine: &daemon.EngineEndpoint{Port: 8080, LoopbackOnly: true},
		}},
	}
	marked := h.reachable(results)
	if marked[0].OK() {
		t.Fatal("a loopback-bound engine without an override is not a candidate")
	}
	if !strings.Contains(marked[0].Err.Error(), "loopback") {
		t.Errorf("the mark should carry the explanation naming the bind: %v", marked[0].Err)
	}
	if !marked[1].OK() {
		t.Errorf("an override takes responsibility for reachability: %v", marked[1].Err)
	}
}

// With nothing else matching, the failure the gateway gives names the bind
// and the fix rather than a bare "no node serving".
func TestLoopbackBoundEngineFailsNamingTheFix(t *testing.T) {
	cfg := &fleet.Config{Path: "fleet.yaml", Dir: t.TempDir(), Nodes: []fleet.NodeConfig{
		{Name: "bound", Host: "remote-box", Kind: fleet.KindDaemon, Port: 14242},
	}}
	h := New(cfg, "", Options{})
	results := []fleet.NodeResult{
		{Name: "bound", Outcome: fleet.OutcomeOK, Status: daemon.StatusResponse{
			State: string(daemon.StateRunning), Model: "org/wanted",
			Engine: &daemon.EngineEndpoint{Port: 8080, LoopbackOnly: true},
		}},
	}
	_, err := cfg.Choose(context.Background(), h.reachable(results), fleet.Want{Model: "org/wanted"})
	if err == nil {
		t.Fatal("nothing reachable serves the model, so the request must fail")
	}
	for _, want := range []string{"bound", "loopback"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("failure should name %q: %v", want, err)
		}
	}
}

// A cloud node's engine address arrives as its status's reported host —
// the control plane's published endpoint — so it is a candidate, not marked
// unreachable the way a loopback-bound engine is. Without this the gateway
// could list a cloud node's model and then refuse to route a request to it.
func TestReachableRoutesToARemoteNode(t *testing.T) {
	t.Setenv("TEST_ENGINE_KEY", "secret")
	cfg := &fleet.Config{Path: "fleet.yaml", Dir: t.TempDir(), APIKeyEnv: "TEST_ENGINE_KEY", Nodes: []fleet.NodeConfig{
		{Name: "env", Kind: fleet.KindCloud},
	}}
	h := New(cfg, "", Options{})
	results := []fleet.NodeResult{
		{Name: "env", Outcome: fleet.OutcomeOK, Status: daemon.StatusResponse{
			State:      string(daemon.StateRunning),
			Model:      "org/wanted",
			ServedName: "wanted",
			Engine:     &daemon.EngineEndpoint{Host: "1.2.3.4", Port: 8000, Path: "/v1"},
		}},
	}
	choice, err := cfg.Choose(context.Background(), h.reachable(results), fleet.Want{Model: "wanted"})
	if err != nil {
		t.Fatalf("a request for the cloud node's model should route to it: %v", err)
	}
	if choice.Node.Name != "env" {
		t.Errorf("choice = %q, want env", choice.Node.Name)
	}
	if choice.BaseURL != "http://1.2.3.4:8000/v1" {
		t.Errorf("base URL = %q, want the control plane's published address", choice.BaseURL)
	}
	if choice.APIKey != "secret" {
		t.Errorf("API key = %q, want the resolved engine key", choice.APIKey)
	}
}

func TestBurstFansOutOnce(t *testing.T) {
	node := newFakeNode(t, string(daemon.StateRunning), "org/wanted")
	cfg := fleetOf(t, []string{"box"}, node)
	now := time.Now()
	h := New(cfg, "", Options{Now: func() time.Time { return now }})

	for i := range 3 {
		resp, _ := post(t, h, "", `{"model":"org/wanted"}`)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d: HTTP %d", i, resp.StatusCode)
		}
	}
	node.mu.Lock()
	hits := node.statusHits
	node.mu.Unlock()
	if hits != 1 {
		t.Fatalf("a burst of three fanned out %d times, want once", hits)
	}

	// A request after the reading ages fans out again.
	now = now.Add(3 * time.Second)
	resp, _ := post(t, h, "", `{"model":"org/wanted"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stale-reading request: HTTP %d", resp.StatusCode)
	}
	node.mu.Lock()
	hits = node.statusHits
	node.mu.Unlock()
	if hits != 2 {
		t.Fatalf("the aged reading should have fanned out once more, got %d total", hits)
	}
}

// --- waking -----------------------------------------------------------------

func TestColdRequestWakesANode(t *testing.T) {
	t.Setenv("BOX_ENGINE_KEY", "engine-key")
	node := newFakeNode(t, string(daemon.StateIdle), "")
	node.engineDelay = 100 * time.Millisecond
	cfg := fleetOf(t, []string{"box"}, node)
	cfg.Nodes[0].EngineTokenEnv = "BOX_ENGINE_KEY"
	h := New(cfg, "", Options{
		ConfigFor: cfgForOf(t,
			map[string]inference.DeployConfig{"box": {Runner: "llamacpp", ModelID: "org/wanted", ServedModelName: "org/wanted"}},
			nil),
	})

	start := time.Now()
	resp, body := post(t, h, "", `{"model":"org/wanted"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP %d, body %s", resp.StatusCode, body)
	}
	if time.Since(start) < 100*time.Millisecond {
		t.Error("answered before the engine was up")
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if node.started != 1 {
		t.Fatalf("node started %d times, want once", node.started)
	}
	// Started with its own source's config, gated with the fleet's key.
	if node.pushed == nil || node.pushed.ModelID != "org/wanted" {
		t.Errorf("the node's own config did not reach it: %+v", node.pushed)
	}
	if node.pushedKey != "engine-key" {
		t.Errorf("the engine was gated with %q, want the fleet's key", node.pushedKey)
	}
}

func TestConcurrentColdRequestsShareOneWake(t *testing.T) {
	node := newFakeNode(t, string(daemon.StateIdle), "")
	node.engineDelay = 150 * time.Millisecond
	cfg := fleetOf(t, []string{"box"}, node)
	h := New(cfg, "", Options{
		ConfigFor: cfgForOf(t,
			map[string]inference.DeployConfig{"box": {Runner: "llamacpp", ModelID: "org/wanted"}},
			nil),
	})

	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			resp, _ := post(t, h, "", `{"model":"org/wanted"}`)
			codes[i] = resp.StatusCode
		}(i)
	}
	wg.Wait()
	for i, code := range codes {
		if code != http.StatusOK {
			t.Errorf("request %d: HTTP %d, want 200 from the shared wake", i, code)
		}
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if node.started != 1 {
		t.Fatalf("the node was started %d times, want once", node.started)
	}
}

func TestWakeTimeoutFailsTheRequestAndLeavesTheEngine(t *testing.T) {
	old := fleet.WakeTimeout
	fleet.WakeTimeout = 300 * time.Millisecond
	t.Cleanup(func() { fleet.WakeTimeout = old })

	node := newFakeNode(t, string(daemon.StateIdle), "")
	node.noEngine = true // the engine never answers
	cfg := fleetOf(t, []string{"box"}, node)
	h := New(cfg, "", Options{
		ConfigFor: cfgForOf(t,
			map[string]inference.DeployConfig{"box": {Runner: "llamacpp", ModelID: "org/wanted"}},
			nil),
	})

	resp, body := post(t, h, "", `{"model":"org/wanted"}`)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("HTTP %d, want 503: %s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "box") {
		t.Errorf("the timeout should name the node: %s", body)
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if node.started != 1 || node.state != string(daemon.StateRunning) {
		t.Error("the started engine is left running on timeout, not stopped")
	}
}

func TestWakeOffRefusesNamingTheNodeAndCommand(t *testing.T) {
	node := newFakeNode(t, string(daemon.StateIdle), "")
	cfg := fleetOf(t, []string{"box"}, node)
	cfg.WakePolicy = fleet.WakeOff
	h := New(cfg, "", Options{
		ConfigFor: cfgForOf(t,
			map[string]inference.DeployConfig{"box": {Runner: "llamacpp", ModelID: "org/wanted"}},
			nil),
	})

	resp, body := post(t, h, "", `{"model":"org/wanted"}`)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("HTTP %d, want 503", resp.StatusCode)
	}
	for _, want := range []string{"box", "spinloop fleet start box"} {
		if !strings.Contains(body, want) {
			t.Errorf("refusal should name %q: %s", want, body)
		}
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if node.started != 0 {
		t.Error("wake off starts nothing")
	}
}

func TestWakeOffWithNoMatchingSource(t *testing.T) {
	node := newFakeNode(t, string(daemon.StateIdle), "")
	cfg := fleetOf(t, []string{"box"}, node)
	cfg.WakePolicy = fleet.WakeOff
	h := New(cfg, "", Options{
		ConfigFor: cfgForOf(t,
			map[string]inference.DeployConfig{"box": {Runner: "llamacpp", ModelID: "org/something-else"}},
			nil),
	})
	resp, body := post(t, h, "", `{"model":"org/wanted"}`)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("HTTP %d, want 503", resp.StatusCode)
	}
	if !strings.Contains(body, "no node's source describes") {
		t.Errorf("the refusal should say nothing describes the model: %s", body)
	}
}

func TestNothingCanServeNamesEveryRefusal(t *testing.T) {
	a := newFakeNode(t, string(daemon.StateIdle), "")
	b := newFakeNode(t, string(daemon.StateIdle), "")
	cfg := fleetOf(t, []string{"a", "b"}, a, b)
	h := New(cfg, "", Options{
		ConfigFor: cfgForOf(t,
			map[string]inference.DeployConfig{"a": {Runner: "llamacpp", ModelID: "org/other"}},
			map[string]string{"b": "node \"b\" names no Spinloop source: no `file` field, no alias, no subdirectory"},
		),
	})

	resp, body := post(t, h, "", `{"model":"org/wanted"}`)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("HTTP %d, want 503", resp.StatusCode)
	}
	for _, want := range []string{"a", "b", "org/other", "Spinloop source"} {
		if !strings.Contains(body, want) {
			t.Errorf("the failure should name %q: %s", want, body)
		}
	}
	a.mu.Lock()
	b.mu.Lock()
	defer func() { a.mu.Unlock(); b.mu.Unlock() }()
	if a.started != 0 || b.started != 0 {
		t.Error("nothing is started when nothing can serve")
	}
}

// --- waking a cloud node -----------------------------------------------------

// cloudPlaneKey is the key cloudControlServer's plane holds for every node,
// and the one its engine accepts.
const cloudPlaneKey = "sk-plane"

// cloudControlServer serves a deployed-but-stopped cloud node's status
// until its instance is booted (POST), after which it reports running with
// an engine that actually answers an OpenAI-compatible completion — so a
// request proxied to it end to end gets a real reply, the same way it does
// against a daemon's engine.
//
// Its GET / (status) reply matches the real control plane: deploy facts
// (runner, modelId, servedName) ride along only once the node is
// running, not while it is stopped — a stopped node's status names
// only its state and base_url, the same gap that "gateway waking an
// undeployed node" is really about. GET /stats always carries runner and
// modelId (never servedName — the stats reply has none), since the stats
// Lambda reads the deploy config directly rather than relaying it alongside
// instance state; that is what the gateway now resolves a stopped remote
// node's wakeable model from. It holds the named cloud nodes in its
// inventory — the env-less stats read — which is what settles whether a
// cloud node's name exists at all.
func cloudControlServer(t *testing.T, holds ...string) (url string, started func() bool) {
	t.Helper()
	var (
		mu      sync.Mutex
		engine  net.Listener
		wasSent bool
	)
	engineHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// The engine takes the key the plane holds for the node, the way an
		// instance's engine is started with it.
		if r.Header.Get("Authorization") != "Bearer "+cloudPlaneKey {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":{"message":"Invalid API Key","type":"authentication_error","code":401}}`)
			return
		}
		fmt.Fprint(w, `{"id":"cmpl-1","object":"chat.completion","choices":[{"message":{"role":"assistant","content":"hello"}}]}`)
	})
	statusBody := func() string {
		mu.Lock()
		defer mu.Unlock()
		// One URL answers both the status and the env read on this fake, so
		// every reply carries the node's key the way the env endpoint does.
		if engine == nil {
			return `{"state":"stopped","api_key":"` + cloudPlaneKey + `","engineInstances":[]}`
		}
		_, port, _ := net.SplitHostPort(engine.Addr().String())
		return fmt.Sprintf(
			`{"state":"running","runner":"llamacpp","modelId":"org/deployed","servedName":"deployed","base_url":"http://%s/v1","api_key":%q,`+
				`"engineInstances":[{"instanceId":"engine-1","state":"running","runner":"llamacpp","model":"org/deployed","servedName":"deployed","ready":"ready","engine":{"port":%s}}]}`,
			engine.Addr(), cloudPlaneKey, port)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(statusBody()))
	})
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("env") == "" {
			// The env-less read is the inventory — the plane's own record of
			// what is deployed, which settles whether a node's name exists.
			var b strings.Builder
			b.WriteString(`{"nodes":[`)
			for i, n := range holds {
				if i > 0 {
					b.WriteString(",")
				}
				fmt.Fprintf(&b, `{"node":%q,"state":"stopped","runner":"llamacpp","modelId":"org/deployed","servedName":"deployed"}`, n)
			}
			b.WriteString("]}")
			fmt.Fprint(w, b.String())
			return
		}
		fmt.Fprint(w, `{"state":"stopped","runner":"llamacpp","modelId":"org/deployed","servedName":"deployed","contextSize":196608}`)
	})
	mux.HandleFunc("POST /", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		wasSent = true
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			mu.Unlock()
			t.Fatal(err)
		}
		engine = ln
		mu.Unlock()
		go (&http.Server{Handler: engineHandler}).Serve(ln)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"state":"ready","healthy":true,"runner":"llamacpp","modelId":"org/deployed","servedName":"deployed","base_url":"http://%s/v1"}`, ln.Addr())
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(func() {
		srv.Close()
		mu.Lock()
		defer mu.Unlock()
		if engine != nil {
			engine.Close()
		}
	})
	return srv.URL, func() bool { mu.Lock(); defer mu.Unlock(); return wasSent }
}

// A request for a model only a deployed-but-stopped cloud node serves is
// held and answered once that node's instance boots — the gateway sources
// its wakeable model from its own last status, not a Spinloop source, and
// StartWith boots it without pushing any config.
func TestColdRequestWakesADeployedCloudNode(t *testing.T) {
	shortWake := func(t *testing.T) {
		old := fleet.WakeTimeout
		fleet.WakeTimeout = 3 * time.Second
		t.Cleanup(func() { fleet.WakeTimeout = old })
	}
	shortWake(t)
	url, started := cloudControlServer(t, "cloud")
	registerCloudPlane(t, url)

	cfg := &fleet.Config{Path: "fleet.yaml", Dir: t.TempDir(), Nodes: []fleet.NodeConfig{
		{Name: "cloud", Kind: fleet.KindCloud},
	}}
	h := New(cfg, "", Options{})

	resp, body := post(t, h, "", `{"model":"org/deployed"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP %d, body %s", resp.StatusCode, body)
	}
	if !started() {
		t.Error("the node's instance was never started")
	}
}

// A request for a deployed-but-stopped cloud node's served name — the
// alias a caller knew it by while it was running, rather than its bare model
// id — still matches: the stats reply the wake path reads carries the served
// name from the deploy config, the same field the status reply carries while
// running, so a caller need not learn a second name once the node stops.
func TestColdRequestWakesADeployedCloudNodeByItsServedName(t *testing.T) {
	shortWake := func(t *testing.T) {
		old := fleet.WakeTimeout
		fleet.WakeTimeout = 3 * time.Second
		t.Cleanup(func() { fleet.WakeTimeout = old })
	}
	shortWake(t)
	url, started := cloudControlServer(t, "cloud")
	registerCloudPlane(t, url)

	cfg := &fleet.Config{Path: "fleet.yaml", Dir: t.TempDir(), Nodes: []fleet.NodeConfig{
		{Name: "cloud", Kind: fleet.KindCloud},
	}}
	h := New(cfg, "", Options{})

	resp, body := post(t, h, "", `{"model":"deployed"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP %d, body %s", resp.StatusCode, body)
	}
	if !started() {
		t.Error("the node's instance was never started")
	}
}

// A cloud node the plane holds nothing for is refused from the inventory
// before its instance is ever read: it does not match any request and the
// failure says so, naming the deploy path, without holding the request for
// the wake timeout.
func TestWakeRefusesAnUndeployedCloudNode(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"state":"undeployed"}`))
	})
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("env") == "" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"nodes":[]}`) // the plane holds nothing
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"cannot read deploy config: run spinloop cloud deploy first"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	registerCloudPlane(t, srv.URL)

	cfg := &fleet.Config{Path: "fleet.yaml", Dir: t.TempDir(), Nodes: []fleet.NodeConfig{
		{Name: "cloud", Kind: fleet.KindCloud},
	}}
	h := New(cfg, "", Options{})

	resp, body := post(t, h, "", `{"model":"org/deployed"}`)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("HTTP %d, want 503: %s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "spinloop cloud deploy") {
		t.Errorf("the failure should name the deploy path: %s", body)
	}
}

// A cloud node whose own wake is disabled is not started even though its
// last status matches the request, and the failure says waking is off for
// it rather than that nothing can serve the model at all.
func TestWakeDisabledForAMatchingCloudNodeNamesIt(t *testing.T) {
	url, started := cloudControlServer(t, "cloud")
	registerCloudPlane(t, url)

	cfg := &fleet.Config{Path: "fleet.yaml", Dir: t.TempDir(), Nodes: []fleet.NodeConfig{
		{Name: "cloud", Kind: fleet.KindCloud, WakePolicy: fleet.WakeOff},
	}}
	h := New(cfg, "", Options{})

	resp, body := post(t, h, "", `{"model":"org/deployed"}`)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("HTTP %d, want 503: %s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "cloud") {
		t.Errorf("the failure should name the node: %s", body)
	}
	if started() {
		t.Error("a node with its own wake disabled must not be started")
	}
}

// --- logging ------------------------------------------------------------------

// logField pulls one `key=value` field out of a slog text line, failing the
// test when the line does not carry it.
func logField(t *testing.T, line, key string) string {
	t.Helper()
	for _, f := range strings.Fields(line) {
		if v, ok := strings.CutPrefix(f, key+"="); ok {
			return v
		}
	}
	t.Fatalf("field %s= missing from the log line: %s", key, line)
	return ""
}

func TestRoutedRequestLeavesOneLogLine(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	node := newFakeNode(t, string(daemon.StateRunning), "org/wanted")
	cfg := fleetOf(t, []string{"box"}, node)
	h := New(cfg, "", Options{Log: log})

	body := `{"model":"org/wanted","messages":[{"content":"a secret prompt"}]}`
	resp, reply := post(t, h, "", body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP %d, want 200", resp.StatusCode)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("one routed request leaves one log line, got %d: %q", len(lines), buf.String())
	}
	line := lines[0]
	for _, want := range []string{"org/wanted", "box"} {
		if !strings.Contains(line, want) {
			t.Errorf("the log line should name %q: %s", want, line)
		}
	}
	// The request is described by its length and stream flag, never its text;
	// the reply by its length alone.
	if got := logField(t, line, "bytes"); got != strconv.Itoa(len(body)) {
		t.Errorf("bytes = %s, want %d: %s", got, len(body), line)
	}
	if got := logField(t, line, "resp_bytes"); got != strconv.Itoa(len(reply)) {
		t.Errorf("resp_bytes = %s, want %d (the engine's reply): %s", got, len(reply), line)
	}
	if got := logField(t, line, "stream"); got != "false" {
		t.Errorf("stream = %s, want false: %s", got, line)
	}
	if got := logField(t, line, "status"); got != "200" {
		t.Errorf("status = %s, want 200: %s", got, line)
	}
	for _, timing := range []string{"ttfb", "duration"} {
		if _, err := time.ParseDuration(logField(t, line, timing)); err != nil {
			t.Errorf("%s is not a duration: %s", timing, line)
		}
	}
	if strings.Contains(buf.String(), "secret prompt") {
		t.Error("the log carries the request body")
	}
}

func TestStreamedRequestIsLoggedAsStreaming(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	node := newFakeNode(t, string(daemon.StateRunning), "org/wanted")
	cfg := fleetOf(t, []string{"box"}, node)
	h := New(cfg, "", Options{Log: log})

	resp, reply := post(t, h, "", `{"model":"org/wanted","stream":true}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP %d", resp.StatusCode)
	}
	line := strings.TrimSpace(buf.String())
	if got := logField(t, line, "stream"); got != "true" {
		t.Errorf("stream = %s, want true: %s", got, line)
	}
	// The counted reply is the stream the caller received, to the byte.
	if got := logField(t, line, "resp_bytes"); got != strconv.Itoa(len(reply)) {
		t.Errorf("resp_bytes = %s, want %d (the streamed reply): %s", got, len(reply), line)
	}
	// The caller's first byte arrived before the stream ended: the first
	// byte is the model's thinking time, and it must be visible.
	ttfb, err := time.ParseDuration(logField(t, line, "ttfb"))
	if err != nil || ttfb <= 0 {
		t.Errorf("ttfb should be a positive duration, got %q: %s", logField(t, line, "ttfb"), line)
	}
}

// An engine that cannot be reached at all leaves one line — the failure is
// that request's outcome, not a second line: the pair the old `routed` and
// `route failed` lines made is the thing the single line replaces.
func TestEngineFailureLeavesOneErrorLine(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	// Running, but its engine port stays closed: the proxy dials into nothing.
	node := newFakeNode(t, string(daemon.StateIdle), "org/wanted")
	node.mu.Lock()
	node.state = string(daemon.StateRunning)
	node.mu.Unlock()
	cfg := fleetOf(t, []string{"box"}, node)
	h := New(cfg, "", Options{Log: log})

	resp, _ := post(t, h, "", `{"model":"org/wanted"}`)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("HTTP %d, want 502", resp.StatusCode)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("one failed request leaves one log line, got %d: %q", len(lines), buf.String())
	}
	line := lines[0]
	if !strings.Contains(line, "level=ERROR") {
		t.Errorf("a request the gateway could not serve should log at Error: %s", line)
	}
	if got := logField(t, line, "status"); got != "502" {
		t.Errorf("status = %s, want 502: %s", got, line)
	}
	if !strings.Contains(line, "error=") {
		t.Errorf("the line should name the failure: %s", line)
	}
	if strings.Contains(line, "route failed") {
		t.Errorf("the failure is an outcome, not its own message: %s", line)
	}
}

// An engine's own 5xx is an exchange the gateway served: it rides an Info
// line with the engine's status, not an Error.
func TestEngineFiftyIsTheLinesStatus(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	node := newFakeNode(t, string(daemon.StateRunning), "org/wanted")
	cfg := fleetOf(t, []string{"box"}, node)
	h := New(cfg, "", Options{Log: log})

	resp, _ := post(t, h, "", `{"model":"org/wanted","fail":true}`)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("HTTP %d, want the engine's 500", resp.StatusCode)
	}
	line := strings.TrimSpace(buf.String())
	if !strings.Contains(line, "level=INFO") {
		t.Errorf("the engine's own 5xx is served, not a gateway failure: %s", line)
	}
	if got := logField(t, line, "status"); got != "500" {
		t.Errorf("status = %s, want 500: %s", got, line)
	}
}

// A cold request's line names the wake and the holding: `woken=true`, and a
// duration that spans the engine coming up — the number an operator chasing
// a slow first request reads.
func TestWokenRequestLinesTheWakeAndTheWait(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	t.Setenv("BOX_ENGINE_KEY", "engine-key")
	node := newFakeNode(t, string(daemon.StateIdle), "")
	node.engineDelay = 100 * time.Millisecond
	cfg := fleetOf(t, []string{"box"}, node)
	cfg.Nodes[0].EngineTokenEnv = "BOX_ENGINE_KEY"
	h := New(cfg, "", Options{Log: log, ConfigFor: cfgForOf(t,
		map[string]inference.DeployConfig{"box": {Runner: "llamacpp", ModelID: "org/wanted"}}, nil)})

	resp, body := post(t, h, "", `{"model":"org/wanted"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP %d, body %s", resp.StatusCode, body)
	}
	var routed string
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if strings.Contains(line, "msg=routed") {
			routed = line
		}
		if strings.Contains(line, "msg=woke") {
			// The wake accounts itself: who came up, for what model, and
			// how long it took — apart from the caller's own wait.
			if got := logField(t, line, "node"); got != "box" {
				t.Errorf("woke node = %s, want box: %s", got, line)
			}
			if got := logField(t, line, "model"); got != "org/wanted" {
				t.Errorf("woke model = %s: %s", got, line)
			}
			if w, err := time.ParseDuration(logField(t, line, "waited")); err != nil || w <= 0 {
				t.Errorf("woke waited should be positive, got %q: %s", logField(t, line, "waited"), line)
			}
		}
	}
	if routed == "" {
		t.Fatalf("no routed line in: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "msg=woke") {
		t.Errorf("the wake should have left its own line: %s", buf.String())
	}
	if got := logField(t, routed, "woken"); got != "true" {
		t.Errorf("woken = %s, want true: %s", got, routed)
	}
	if d, err := time.ParseDuration(logField(t, routed, "duration")); err != nil || d < 100*time.Millisecond {
		t.Errorf("duration should span the wake, got %q: %s", logField(t, routed, "duration"), routed)
	}
}

// A refused request is not silent: one line, at Warn, naming the status and
// the refusal — and describing the request as far as the refusal reached it
// (no bytes for a 413, which read no further than the limit).
func TestRefusedRequestsLeaveOneLine(t *testing.T) {
	const limit = 64
	for _, tc := range []struct {
		name       string
		body       string
		wantStatus string
		wantErr    string
		wantBytes  int // -1 when the body was never read in full
	}{
		{"413", `{"model":"org/wanted","messages":[{"content":"a secret prompt far too big for sixty-four bytes of limit"}]}`, "413", strconv.Itoa(limit), -1},
		{"400 no model", `{"messages":[]}`, "400", "no model", len(`{"messages":[]}`)},
		{"400 malformed", `{"model": oops}`, "400", "not a JSON body", len(`{"model": oops}`)},
		{"503 nothing serving", `{"model":"org/wanted"}`, "503", "could serve org/wanted", len(`{"model":"org/wanted"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			log := slog.New(slog.NewTextHandler(&buf, nil))
			node := newFakeNode(t, string(daemon.StateIdle), "")
			cfg := fleetOf(t, []string{"box"}, node)
			h := New(cfg, "", Options{Log: log, MaxRequestBytes: limit})

			resp, respBody := post(t, h, "", tc.body)
			if resp.StatusCode >= 500 && tc.wantStatus == "413" {
				t.Fatalf("HTTP %d, want 413: %s", resp.StatusCode, respBody)
			}
			lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
			if len(lines) != 1 {
				t.Fatalf("one refused request leaves one log line, got %d: %q", len(lines), buf.String())
			}
			line := lines[0]
			if !strings.Contains(line, "level=WARN") || !strings.Contains(line, "msg=refused") {
				t.Errorf("a refusal is one Warn refused line: %s", line)
			}
			if got := logField(t, line, "status"); got != tc.wantStatus {
				t.Errorf("status = %s, want %s: %s", got, tc.wantStatus, line)
			}
			if !strings.Contains(line, tc.wantErr) {
				t.Errorf("the line should carry the refusal (%s): %s", tc.wantErr, line)
			}
			if tc.wantBytes >= 0 {
				if got := logField(t, line, "bytes"); got != strconv.Itoa(tc.wantBytes) {
					t.Errorf("bytes = %s, want %d: %s", got, tc.wantBytes, line)
				}
			} else if strings.Contains(line, "bytes=") {
				t.Errorf("a body never read in full has no size to name: %s", line)
			}
			if strings.Contains(line, "secret") {
				t.Errorf("the log carries the request body: %s", line)
			}
		})
	}
}

// --- request plumbing ---------------------------------------------------------

func TestRequestModelFlagsStreaming(t *testing.T) {
	for _, tc := range []struct {
		body      string
		limit     int64
		wantModel string
		// wantStream points at the stream flag; absent means false.
		wantStream  bool
		wantErr     bool
		wantFullGot bool // the body was read in full, so it comes back even on a parse error
	}{
		{`{"model":"m","stream":true}`, 0, "m", true, false, false},
		{`{"model":"m","stream":false}`, 0, "m", false, false, false},
		{`{"model":"m"}`, 0, "m", false, false, false},
		{``, 0, "", false, false, false},
		{`{`, 0, "", false, true, true},
		{`{"model":"m"}`, 4, "", false, true, false}, // over the limit: no body back
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(tc.body))
		rec := httptest.NewRecorder()
		limit := tc.limit
		if limit == 0 {
			limit = 1 << 20
		}
		model, stream, body, err := requestModel(rec, req, limit)
		if tc.wantErr && err == nil {
			t.Errorf("body %s: want a refusal", tc.body)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("body %s: %v", tc.body, err)
		}
		if model != tc.wantModel || stream != tc.wantStream {
			t.Errorf("body %s: model=%q stream=%v, want %q/%v", tc.body, model, stream, tc.wantModel, tc.wantStream)
		}
		switch {
		case tc.wantFullGot && string(body) != tc.body:
			t.Errorf("body %s: one read in full must travel even with its parse error, got %q", tc.body, body)
		case tc.wantErr && !tc.wantFullGot && body != nil:
			t.Errorf("body %s: a body not read in full must never come back, got %q", tc.body, body)
		}
	}
}

// flushSpy counts what reaches the writer underneath a recorder: the flushes
// the proxy must keep making, and the status lines it must keep writing.
type flushSpy struct {
	http.ResponseWriter
	flushes int
	headers []int
}

func (f *flushSpy) Flush() { f.flushes++ }

func (f *flushSpy) WriteHeader(code int) {
	f.headers = append(f.headers, code)
	f.ResponseWriter.WriteHeader(code)
}

func TestStatusRecorderRecordsTheExchange(t *testing.T) {
	t.Run("explicit status and single WriteHeader", func(t *testing.T) {
		spy := &flushSpy{ResponseWriter: httptest.NewRecorder()}
		rec := &statusRecorder{ResponseWriter: spy, start: time.Now().Add(-time.Millisecond)}
		rec.WriteHeader(http.StatusCreated)
		rec.WriteHeader(http.StatusServiceUnavailable) // a duplicate goes nowhere
		status, first := rec.result()
		if status != http.StatusCreated {
			t.Errorf("status = %d, want the first one, 201", status)
		}
		if first.IsZero() || first.Before(rec.start) {
			t.Error("the first byte should be stamped at the write")
		}
		if len(spy.headers) != 1 || spy.headers[0] != http.StatusCreated {
			t.Errorf("the caller should get one status line, got %v", spy.headers)
		}
	})
	t.Run("nothing written is an implicit 200", func(t *testing.T) {
		rec := &statusRecorder{ResponseWriter: httptest.NewRecorder(), start: time.Now()}
		status, first := rec.result()
		if status != http.StatusOK {
			t.Errorf("status = %d, want Go's implicit 200", status)
		}
		if first.Before(rec.start) {
			t.Error("the first byte of nothing should still be stamped after the request began")
		}
	})
	t.Run("reply bytes are counted, never read", func(t *testing.T) {
		rec := &statusRecorder{ResponseWriter: httptest.NewRecorder(), start: time.Now()}
		n, err := rec.Write([]byte("data: one\n\n"))
		if err != nil || n != 11 {
			t.Fatalf("Write = %d, %v", n, err)
		}
		rec.Write([]byte("data: [DONE]\n\n"))
		status, first := rec.result()
		if rec.written != 25 {
			t.Errorf("written = %d, want 25", rec.written)
		}
		if status != http.StatusOK || first.IsZero() {
			t.Errorf("a body written past no status line is still a served 200: %d %v", status, first)
		}
	})
	t.Run("flushing reaches the writer underneath", func(t *testing.T) {
		spy := &flushSpy{ResponseWriter: httptest.NewRecorder()}
		rec := &statusRecorder{ResponseWriter: spy, start: time.Now()}
		rec.Flush()
		if err := http.NewResponseController(rec).Flush(); err != nil {
			t.Fatalf("ResponseController should reach through: %v", err)
		}
		if spy.flushes != 2 {
			t.Errorf("flushes = %d, want 2: the proxy streams through this path", spy.flushes)
		}
		// And the writer underneath is reachable itself: any interface the
		// proxy may one day look for is found by unwrapping, not lost.
		if got := rec.Unwrap(); got != spy {
			t.Errorf("unwrapping should land on the writer underneath, got %T", got)
		}
	})
}

// --- lifecycle ----------------------------------------------------------------

// The startup banner names the configuration the process is serving: the
// answer to "did this gateway start from the file and flags I think it did?"
// for anyone reading a log with no shell on the other side.
func TestLogStartBanner(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	cfg := fleetOf(t, []string{"box"}, newFakeNode(t, string(daemon.StateIdle), ""))
	h := New(cfg, "", Options{Log: log, MaxRequestBytes: 1234, Version: "9.9.9"})
	h.LogStart("127.0.0.1:4000")

	line := strings.TrimSpace(buf.String())
	if !strings.Contains(line, "level=INFO") || !strings.Contains(line, "msg=starting") {
		t.Fatalf("startup is one Info starting line: %s", line)
	}
	want := map[string]string{
		"fleet":             "fleet.yaml",
		"listen":            "127.0.0.1:4000",
		"auth":              "none",
		"wake":              "true", // a file that declares nothing wakes
		"max-request-bytes": "1234",
		"nodes":             "1",
		"version":           "9.9.9",
	}
	for k, v := range want {
		if got := logField(t, line, k); got != v {
			t.Errorf("%s = %s, want %s: %s", k, got, v, line)
		}
	}
	// A file that names no preference has none on the line.
	if strings.Contains(line, "prefer=") {
		t.Errorf("no prefer was declared: %s", line)
	}

	// A gateway holding a token says token; an unnamed build is the dev
	// build, and says so.
	buf.Reset()
	New(cfg, "secret", Options{Log: log}).LogStart(":4000")
	next := strings.TrimSpace(buf.String())
	if got := logField(t, next, "auth"); got != "token" {
		t.Errorf("auth = %s, want token: %s", got, next)
	}
	if got := logField(t, next, "version"); got != "dev" {
		t.Errorf("version = %s, want dev: %s", got, next)
	}

	// A file that names a preference has it on the line.
	cfg.Prefer = fleet.PreferActive
	buf.Reset()
	h.LogStart("127.0.0.1:4100")
	if got := logField(t, strings.TrimSpace(buf.String()), "prefer"); got != "active" {
		t.Errorf("prefer = %s, want active", got)
	}
}

// A node's standing moves when its engine goes down, when it comes back
// serving something else, and when the daemon falls silent — each marked
// once, the first reading seeding in silence, and a stable fleet saying
// nothing at all.
func TestTopologyFlipsAreMarked(t *testing.T) {
	prev := cacheTTL
	cacheTTL = time.Millisecond
	t.Cleanup(func() { cacheTTL = prev })

	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	node := newFakeNode(t, string(daemon.StateRunning), "org/wanted")
	cfg := fleetOf(t, []string{"box"}, node)
	h := New(cfg, "", Options{Log: log})

	// One reading of the fleet, and the change lines it marked. The topology
	// endpoint is the poller: it takes the fan-out every reading rides on.
	read := func() []string {
		t.Helper()
		buf.Reset()
		time.Sleep(5 * time.Millisecond) // past the shortened cache
		h.ServeHTTP(httptest.NewRecorder(),
			httptest.NewRequest(http.MethodGet, "http://gw/v1/fleet", nil))
		var marks []string
		for _, line := range strings.Split(strings.TrimRight(buf.String(), "\n"), "\n") {
			if strings.Contains(line, "msg=topology") {
				marks = append(marks, line)
			}
		}
		return marks
	}

	if marks := read(); len(marks) != 0 {
		t.Errorf("the first reading marks nothing, got %q", marks)
	}

	node.mu.Lock()
	node.state = string(daemon.StateIdle)
	node.mu.Unlock()
	if marks := read(); len(marks) != 1 ||
		!strings.Contains(marks[0], "was=running:org/wanted") ||
		!strings.Contains(marks[0], "now=idle") {
		t.Errorf("running -> idle should mark one line, got %q", marks)
	}

	node.mu.Lock()
	node.state = string(daemon.StateRunning)
	node.model = "org/other"
	node.mu.Unlock()
	if marks := read(); len(marks) != 1 ||
		!strings.Contains(marks[0], "was=idle") ||
		!strings.Contains(marks[0], "now=running:org/other") {
		t.Errorf("a node back up serving another model should mark the change, got %q", marks)
	}

	if marks := read(); len(marks) != 0 {
		t.Errorf("a stable fleet marks nothing, got %q", marks)
	}

	node.daemonSrv.Close()
	if marks := read(); len(marks) != 1 ||
		!strings.Contains(marks[0], "was=running:org/other") ||
		!strings.Contains(marks[0], "now=unreachable") {
		t.Errorf("a node going dark should mark the change, got %q", marks)
	}
}

// --- a node that is running but has not answered yet -----------------------

// startingNode is a machine whose daemon reports running with its engine's
// port closed and readiness not-ready: llama.cpp fetching or loading weights.
// It is the state that made a request fail with a dial error before the
// gateway consulted readiness at all.
func startingNode(t *testing.T, model string) *fakeNode {
	t.Helper()
	f := newFakeNode(t, string(daemon.StateIdle), model)
	f.mu.Lock()
	f.state = string(daemon.StateRunning)
	f.ready = daemon.ReadyNo
	f.mu.Unlock()
	return f
}

// answersIn flips the node to ready and opens its engine port after d.
func (f *fakeNode) answersIn(d time.Duration) {
	go func() {
		time.Sleep(d)
		f.upAsEngine()
		f.mu.Lock()
		f.ready = daemon.ReadyYes
		f.mu.Unlock()
	}()
}

func TestRequestWaitsForAStartingEngine(t *testing.T) {
	node := startingNode(t, "org/wanted")
	node.answersIn(150 * time.Millisecond)
	cfg := fleetOf(t, []string{"box"}, node)
	h := New(cfg, "", Options{
		ConfigFor: cfgForOf(t,
			map[string]inference.DeployConfig{"box": {Runner: "llamacpp", ModelID: "org/wanted"}},
			nil),
	})

	start := time.Now()
	resp, body := post(t, h, "", `{"model":"org/wanted"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP %d, body %s", resp.StatusCode, body)
	}
	if time.Since(start) < 150*time.Millisecond {
		t.Error("answered before the engine was up")
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if node.started != 0 {
		t.Errorf("the node was started %d times; it was already running", node.started)
	}
}

// The node loading the model is the one to wait for, not a reason to start a
// second engine somewhere else — which on a fleet of cloud nodes costs money
// for a model that is already minutes from being served.
func TestAStartingEngineIsWaitedForRatherThanWakingAnother(t *testing.T) {
	starting := startingNode(t, "org/wanted")
	starting.answersIn(100 * time.Millisecond)
	spare := newFakeNode(t, string(daemon.StateIdle), "")
	cfg := fleetOf(t, []string{"loading", "spare"}, starting, spare)
	h := New(cfg, "", Options{
		ConfigFor: cfgForOf(t, map[string]inference.DeployConfig{
			"loading": {Runner: "llamacpp", ModelID: "org/wanted"},
			"spare":   {Runner: "llamacpp", ModelID: "org/wanted"},
		}, nil),
	})

	resp, body := post(t, h, "", `{"model":"org/wanted"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP %d, body %s", resp.StatusCode, body)
	}
	spare.mu.Lock()
	defer spare.mu.Unlock()
	if spare.started != 0 {
		t.Errorf("the spare node was started %d times, want none", spare.started)
	}
}

// An engine that never answers fails the request with a message naming the
// node, not the dial error the caller used to get on every attempt.
func TestStartingEngineThatNeverAnswersFailsNamingTheNode(t *testing.T) {
	old := fleet.WakeTimeout
	fleet.WakeTimeout = 200 * time.Millisecond
	t.Cleanup(func() { fleet.WakeTimeout = old })

	node := startingNode(t, "org/wanted")
	cfg := fleetOf(t, []string{"box"}, node)
	h := New(cfg, "", Options{
		ConfigFor: cfgForOf(t,
			map[string]inference.DeployConfig{"box": {Runner: "llamacpp", ModelID: "org/wanted"}},
			nil),
	})

	resp, body := post(t, h, "", `{"model":"org/wanted"}`)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("HTTP %d, body %s", resp.StatusCode, body)
	}
	for _, want := range []string{"box", "still be loading"} {
		if !strings.Contains(body, want) {
			t.Errorf("body should mention %q, got: %s", want, body)
		}
	}
	if strings.Contains(body, "connect: connection refused") {
		t.Errorf("the caller should not be given a dial error: %s", body)
	}
}

// paddedRequest is a valid completion request of exactly size bytes.
func paddedRequest(size int) string {
	const head = `{"model":"org/wanted","messages":[{"role":"user","content":"`
	const tail = `"}]}`
	return head + strings.Repeat("a", size-len(head)-len(tail)) + tail
}

func TestRequestAtTheLimitIsForwardedInFull(t *testing.T) {
	node := newFakeNode(t, string(daemon.StateRunning), "org/wanted")
	h := New(fleetOf(t, []string{"box"}, node), "", Options{MaxRequestBytes: 4096})
	req := paddedRequest(4096)

	resp, body := post(t, h, "", req)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP %d, body %s", resp.StatusCode, body)
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if node.engineGotBody != req {
		t.Errorf("the engine read %d bytes, want the full %d", len(node.engineGotBody), len(req))
	}
}

func TestRequestOverTheLimitIsRefusedWith413(t *testing.T) {
	node := newFakeNode(t, string(daemon.StateRunning), "org/wanted")
	h := New(fleetOf(t, []string{"box"}, node), "", Options{MaxRequestBytes: 4096})

	resp, body := post(t, h, "", paddedRequest(4097))
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("HTTP %d, want 413; body %s", resp.StatusCode, body)
	}
	for _, want := range []string{"4096", "--max-request-bytes"} {
		if !strings.Contains(body, want) {
			t.Errorf("the refusal should name %q: %s", want, body)
		}
	}
	if strings.Contains(body, "not a JSON body") {
		t.Errorf("an over-limit body must not read as malformed JSON: %s", body)
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if node.statusHits != 0 || node.engineGotBody != "" {
		t.Error("an over-limit request reached a node")
	}
}

func TestDefaultRequestLimitAdmitsWhatOneMiBRefused(t *testing.T) {
	node := newFakeNode(t, string(daemon.StateRunning), "org/wanted")
	h := New(fleetOf(t, []string{"box"}, node), "", Options{})

	resp, body := post(t, h, "", paddedRequest(2<<20))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP %d, body %s", resp.StatusCode, body)
	}
}

// failingBody yields some bytes and then a read error, the way a client that
// drops its connection part-way through a body does.
type failingBody struct{ sent bool }

func (b *failingBody) Read(p []byte) (int, error) {
	if b.sent {
		return 0, fmt.Errorf("connection reset")
	}
	b.sent = true
	return copy(p, `{"model":"org/wanted","messages":[`), nil
}

func TestPartiallyReadRequestIsNeverForwarded(t *testing.T) {
	node := newFakeNode(t, string(daemon.StateRunning), "org/wanted")
	h := New(fleetOf(t, []string{"box"}, node), "", Options{})
	req := httptest.NewRequest(http.MethodPost, "http://gw/v1/chat/completions", &failingBody{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("HTTP %d, want 400", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "reading the request") {
		t.Errorf("the refusal should say the read failed: %s", rec.Body.String())
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if node.statusHits != 0 || node.engineGotBody != "" {
		t.Error("a partly read request reached a node")
	}
}

func TestMalformedJSONStillReadsAsMalformed(t *testing.T) {
	node := newFakeNode(t, string(daemon.StateRunning), "org/wanted")
	h := New(fleetOf(t, []string{"box"}, node), "", Options{})
	resp, body := post(t, h, "", `{"model":`)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "not a JSON body") {
		t.Fatalf("HTTP %d, body %s; want 400 naming malformed JSON", resp.StatusCode, body)
	}
}
