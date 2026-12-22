package gateway

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/fleet"
)

// keyedCloudFleet stands in for a control plane holding running cloud nodes,
// each with its own engine. For every node, planeKey is what the plane's env
// endpoint returns and engineKey is what that node's engine accepts; a test
// changes them to stand in for a redeploy. attempts counts the requests each
// engine received, and envReads the env reads per node. With envFails set,
// every env read answers HTTP 500.
type keyedCloudFleet struct {
	mu        sync.Mutex
	planeKey  map[string]string
	engineKey map[string]string
	attempts  map[string]int
	envReads  map[string]int
	envFails  bool
	engines   map[string]*httptest.Server
}

// newKeyedCloudFleet starts one engine per node name, serving the model of
// the same name, and a plane in front of them. Each node starts with its
// plane key and engine key both "sk-<name>".
func newKeyedCloudFleet(t *testing.T, names ...string) *keyedCloudFleet {
	t.Helper()
	f := &keyedCloudFleet{
		planeKey:  map[string]string{},
		engineKey: map[string]string{},
		attempts:  map[string]int{},
		envReads:  map[string]int{},
		engines:   map[string]*httptest.Server{},
	}
	for _, name := range names {
		f.planeKey[name] = "sk-" + name
		f.engineKey[name] = "sk-" + name
		f.engines[name] = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			f.attempts[name]++
			want := f.engineKey[name]
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if r.Header.Get("Authorization") != "Bearer "+want {
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, `{"error":{"message":"Invalid API Key","type":"authentication_error","code":401}}`)
				return
			}
			// A resent request must carry the body the caller sent.
			if data, _ := io.ReadAll(r.Body); !strings.Contains(string(data), fmt.Sprintf(`"model":%q`, name)) {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprintf(w, `{"error":"body arrived as %q"}`, data)
				return
			}
			fmt.Fprintf(w, `{"id":"cmpl-1","node":%q}`, name)
		}))
		t.Cleanup(f.engines[name].Close)
	}

	status := func(name string) string {
		_, port, _ := net.SplitHostPort(strings.TrimPrefix(f.engines[name].URL, "http://"))
		return fmt.Sprintf(
			`{"state":"running","healthy":true,"runner":"llamacpp","modelId":%q,"servedName":%q,"base_url":"%s/v1",`+
				`"engineInstances":[{"instanceId":"engine-1","state":"running","runner":"llamacpp","model":%q,"servedName":%q,"ready":"ready","engine":{"port":%s}}]}`,
			name, name, f.engines[name].URL, name, name, port)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, status(r.URL.Query().Get("env")))
	})
	mux.HandleFunc("GET /env", func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Query().Get("env")
		f.mu.Lock()
		f.envReads[name]++
		fails, key := f.envFails, f.planeKey[name]
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if fails {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":"failed to retrieve endpoint node: AccessDeniedException"}`)
			return
		}
		fmt.Fprintf(w, `{"base_url":"%s/v1","api_key":%q}`, f.engines[name].URL, key)
	})
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("env") == "" {
			var b strings.Builder
			b.WriteString(`{"nodes":[`)
			for i, n := range names {
				if i > 0 {
					b.WriteString(",")
				}
				fmt.Fprintf(&b, `{"node":%q,"state":"running","runner":"llamacpp","modelId":%q,"servedName":%q}`, n, n, n)
			}
			b.WriteString("]}")
			fmt.Fprint(w, b.String())
			return
		}
		fmt.Fprint(w, `{}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	registerCloudPlane(t, srv.URL)
	t.Setenv("SPINLOOP_CLOUD_ENV_URL", srv.URL+"/env")
	return f
}

func (f *keyedCloudFleet) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *keyedCloudFleet) count(m map[string]int, name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return m[name]
}

// loadCloudFleet writes a fleet file listing the named cloud nodes, with the
// extra top-level lines given, and loads it — so the config carries the
// in-memory key cache a gateway has.
func loadCloudFleet(t *testing.T, extra string, names ...string) *fleet.Config {
	t.Helper()
	var b strings.Builder
	b.WriteString(extra)
	b.WriteString("nodes:\n")
	for _, n := range names {
		fmt.Fprintf(&b, "  - name: %s\n    kind: cloud\n", n)
	}
	path := filepath.Join(t.TempDir(), "fleet.yaml")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := fleet.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// Two cloud nodes with different keys are each reached with their own, and
// neither with the fleet-wide variable's value — the multi-node gateway that
// used to get "Invalid API Key" for every request.
func TestEachCloudNodeIsReachedWithItsOwnPlaneKey(t *testing.T) {
	newKeyedCloudFleet(t, "dev-1", "dev-4")
	t.Setenv("FLEET_KEY", "foo")
	cfg := loadCloudFleet(t, "apiKeyEnv: FLEET_KEY\n", "dev-1", "dev-4")
	h := New(cfg, "", Options{})

	for _, model := range []string{"dev-1", "dev-4"} {
		resp, body := post(t, h, "", fmt.Sprintf(`{"model":%q}`, model))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: HTTP %d, body %s", model, resp.StatusCode, body)
		}
		if !strings.Contains(body, fmt.Sprintf(`"node":%q`, model)) {
			t.Errorf("%s: answered by the wrong engine: %s", model, body)
		}
	}
}

// A key changed since the gateway read it is picked up: the engine's 401
// leads to one more read of the plane and one resend, and the caller gets the
// second answer. The gateway is not restarted.
func TestChangedCloudKeyIsReadAgainAndTheRequestResent(t *testing.T) {
	f := newKeyedCloudFleet(t, "dev-1")
	cfg := loadCloudFleet(t, "", "dev-1")
	h := New(cfg, "", Options{})

	if resp, body := post(t, h, "", `{"model":"dev-1"}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("first request: HTTP %d, body %s", resp.StatusCode, body)
	}
	// A redeploy: the plane and the engine now hold a new key.
	f.set(func() { f.planeKey["dev-1"], f.engineKey["dev-1"] = "sk-new", "sk-new" })

	resp, body := post(t, h, "", `{"model":"dev-1"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("after the key changed: HTTP %d, body %s", resp.StatusCode, body)
	}
	if got := f.count(f.attempts, "dev-1"); got != 3 {
		t.Errorf("engine saw %d attempts, want 3 (one, then a refused one and its resend)", got)
	}
	if got := f.count(f.envReads, "dev-1"); got != 2 {
		t.Errorf("plane env read %d times, want 2 (first use, then the refresh)", got)
	}
	// The new key is kept: the next request needs no refresh.
	if resp, _ := post(t, h, "", `{"model":"dev-1"}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("third request: HTTP %d", resp.StatusCode)
	}
	if got := f.count(f.envReads, "dev-1"); got != 2 {
		t.Errorf("plane env read %d times after a third request, want still 2", got)
	}
}

// When the plane still holds the key the engine refused, the 401 reaches the
// caller unchanged and the request is not sent again.
func TestUnchangedCloudKeyIsNotResent(t *testing.T) {
	f := newKeyedCloudFleet(t, "dev-1")
	f.set(func() { f.engineKey["dev-1"] = "sk-something-else" })
	h := New(loadCloudFleet(t, "", "dev-1"), "", Options{})

	resp, body := post(t, h, "", `{"model":"dev-1"}`)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "Invalid API Key") {
		t.Fatalf("HTTP %d, body %s; want the engine's 401", resp.StatusCode, body)
	}
	if got := f.count(f.attempts, "dev-1"); got != 1 {
		t.Errorf("engine saw %d attempts, want 1", got)
	}
}

// A resend that is refused too is the caller's answer: there is no third
// attempt.
func TestCloudKeyIsResentAtMostOnce(t *testing.T) {
	f := newKeyedCloudFleet(t, "dev-1")
	h := New(loadCloudFleet(t, "", "dev-1"), "", Options{})
	if resp, _ := post(t, h, "", `{"model":"dev-1"}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("first request: HTTP %d", resp.StatusCode)
	}
	// The plane has a new key, but the engine accepts neither.
	f.set(func() { f.planeKey["dev-1"], f.engineKey["dev-1"] = "sk-new", "sk-other" })

	resp, body := post(t, h, "", `{"model":"dev-1"}`)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "Invalid API Key") {
		t.Fatalf("HTTP %d, body %s; want the engine's 401", resp.StatusCode, body)
	}
	if got := f.count(f.attempts, "dev-1"); got != 3 {
		t.Errorf("engine saw %d attempts, want 3 (one, then a refused one and one resend)", got)
	}
}

// A key from the fleet file's references, used because the plane could not
// be read, is not refreshed: its 401 passes straight through.
func TestFallbackCloudKeyIsNotRefreshed(t *testing.T) {
	f := newKeyedCloudFleet(t, "dev-1")
	f.set(func() { f.envFails = true })
	t.Setenv("FLEET_KEY", "sk-wrong")
	h := New(loadCloudFleet(t, "apiKeyEnv: FLEET_KEY\n", "dev-1"), "", Options{})

	resp, body := post(t, h, "", `{"model":"dev-1"}`)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("HTTP %d, body %s; want the engine's 401", resp.StatusCode, body)
	}
	if got := f.count(f.attempts, "dev-1"); got != 1 {
		t.Errorf("engine saw %d attempts, want 1", got)
	}
	if got := f.count(f.envReads, "dev-1"); got != 1 {
		t.Errorf("plane env read %d times, want 1 (the failed first read, no refresh)", got)
	}
}

// A fallback key that is right is used when the plane cannot be read.
func TestFallbackCloudKeyIsUsedWhenThePlaneFails(t *testing.T) {
	f := newKeyedCloudFleet(t, "dev-1")
	f.set(func() { f.envFails = true })
	t.Setenv("FLEET_KEY", "sk-dev-1")
	h := New(loadCloudFleet(t, "apiKeyEnv: FLEET_KEY\n", "dev-1"), "", Options{})

	if resp, body := post(t, h, "", `{"model":"dev-1"}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP %d, body %s", resp.StatusCode, body)
	}
}

// A refresh the plane cannot answer leaves the engine's 401 as the reply.
func TestFailedCloudKeyRefreshPassesThe401Through(t *testing.T) {
	f := newKeyedCloudFleet(t, "dev-1")
	h := New(loadCloudFleet(t, "", "dev-1"), "", Options{})
	if resp, _ := post(t, h, "", `{"model":"dev-1"}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("first request: HTTP %d", resp.StatusCode)
	}
	f.set(func() { f.engineKey["dev-1"] = "sk-new"; f.envFails = true })

	resp, body := post(t, h, "", `{"model":"dev-1"}`)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("HTTP %d, body %s; want the engine's 401", resp.StatusCode, body)
	}
	if got := f.count(f.attempts, "dev-1"); got != 2 {
		t.Errorf("engine saw %d attempts, want 2 (one per request, no resend)", got)
	}
}

// With the plane's env read failing and no reference named anywhere, the
// request fails naming the node and the two places a key can be named, and
// the engine is never sent an ungated request.
func TestCloudNodeWithNoKeyAnywhereFailsWithoutContactingTheEngine(t *testing.T) {
	f := newKeyedCloudFleet(t, "dev-1")
	f.set(func() { f.envFails = true })
	h := New(loadCloudFleet(t, "", "dev-1"), "", Options{})

	resp, body := post(t, h, "", `{"model":"dev-1"}`)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("HTTP %d, body %s; want 502", resp.StatusCode, body)
	}
	for _, want := range []string{"dev-1", "AccessDeniedException", "engineTokenEnv", "apiKeyEnv"} {
		if !strings.Contains(body, want) {
			t.Errorf("the failure should mention %q, got: %s", want, body)
		}
	}
	if got := f.count(f.attempts, "dev-1"); got != 0 {
		t.Errorf("engine saw %d attempts, want 0: a cloud node is never reached ungated", got)
	}
}

// Concurrent requests to a node share the in-memory key without a race, and
// all reach the engine with the plane's key.
func TestConcurrentRequestsShareTheCloudKey(t *testing.T) {
	f := newKeyedCloudFleet(t, "dev-1")
	h := New(loadCloudFleet(t, "", "dev-1"), "", Options{})
	var wg sync.WaitGroup
	codes := make([]int, 8)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, _ := post(t, h, "", `{"model":"dev-1"}`)
			codes[i] = resp.StatusCode
		}()
	}
	wg.Wait()
	for i, c := range codes {
		if c != http.StatusOK {
			t.Errorf("request %d: HTTP %d", i, c)
		}
	}
	if got := f.count(f.attempts, "dev-1"); got != len(codes) {
		t.Errorf("engine saw %d attempts, want %d", got, len(codes))
	}
}
