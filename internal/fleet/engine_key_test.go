package fleet

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/daemon"
)

// stubPlaneKeys resolves a plane without a stack read and replaces the env
// endpoint read with one answering from keys, by node name. A node absent
// from keys — or a nil map — fails the read. It returns a counter of reads.
// The keys map may be changed between calls to stand in for a redeploy.
func stubPlaneKeys(t *testing.T, keys map[string]string) *int {
	t.Helper()
	stubPlaneEndpoints(t, "http://127.0.0.1:1")
	var mu sync.Mutex
	reads := new(int)
	prev := CloudEnvFn
	CloudEnvFn = func(_ context.Context, cfg cloud.Config) (*cloud.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		*reads++
		key, ok := keys[cfg.Node]
		if !ok {
			return nil, errors.New("env failed (HTTP 500): node has no API key")
		}
		return &cloud.Response{APIKey: key}, nil
	}
	t.Cleanup(func() { CloudEnvFn = prev })
	return reads
}

func cloudCfg(t *testing.T) *Config {
	return &Config{Path: "fleet.yaml", Dir: t.TempDir(), engineKeys: newEngineKeyCache()}
}

// Each cloud node is reached with the key the plane holds for it, whatever the
// fleet-wide reference holds: one variable cannot stand in for several
// generated keys.
func TestCloudEngineKeyComesFromThePlane(t *testing.T) {
	stubPlaneKeys(t, map[string]string{"dev-1": "sk-one", "dev-4": "sk-four"})
	cfg := cloudCfg(t)
	cfg.APIKeyEnv = "FLEET_KEY"
	t.Setenv("FLEET_KEY", "sk-fleet")
	ctx := context.Background()

	for name, want := range map[string]string{"dev-1": "sk-one", "dev-4": "sk-four"} {
		key, fromPlane, err := cfg.engineKeyFor(ctx, NodeConfig{Name: name, Kind: KindCloud}, daemon.StatusResponse{})
		if err != nil || key != want || !fromPlane {
			t.Errorf("%s: key = %q, fromPlane %v, %v; want %q from the plane", name, key, fromPlane, err, want)
		}
	}
}

// The plane is read once per node; later lookups answer from memory, and a
// refresh reads again and replaces the entry.
func TestCloudEngineKeyIsCachedUntilRefreshed(t *testing.T) {
	keys := map[string]string{"dev-1": "sk-old"}
	reads := stubPlaneKeys(t, keys)
	cfg := cloudCfg(t)
	node := NodeConfig{Name: "dev-1", Kind: KindCloud}
	ctx := context.Background()

	for range 3 {
		if key, _, err := cfg.cloudEngineKey(ctx, node, false); err != nil || key != "sk-old" {
			t.Fatalf("key = %q, %v; want sk-old", key, err)
		}
	}
	if *reads != 1 {
		t.Errorf("plane read %d times for three lookups, want 1", *reads)
	}

	keys["dev-1"] = "sk-new"
	if key, err := cfg.RefreshCloudEngineKey(ctx, node); err != nil || key != "sk-new" {
		t.Fatalf("refresh = %q, %v; want sk-new", key, err)
	}
	if key, _, _ := cfg.cloudEngineKey(ctx, node, false); key != "sk-new" {
		t.Errorf("after refresh the cached key = %q, want sk-new", key)
	}
	if *reads != 2 {
		t.Errorf("plane read %d times, want 2", *reads)
	}
}

// A fleet built by hand carries no cache, and reads the plane each time.
func TestCloudEngineKeyWithoutCacheReadsEachTime(t *testing.T) {
	reads := stubPlaneKeys(t, map[string]string{"dev-1": "sk"})
	cfg := &Config{Path: "fleet.yaml", Dir: t.TempDir()}
	node := NodeConfig{Name: "dev-1", Kind: KindCloud}
	for range 2 {
		if _, _, err := cfg.cloudEngineKey(context.Background(), node, false); err != nil {
			t.Fatal(err)
		}
	}
	if *reads != 2 {
		t.Errorf("plane read %d times, want 2", *reads)
	}
}

// When the plane cannot be read, the node's own reference wins over the
// fleet-wide one, and either is reported as not from the plane.
func TestCloudEngineKeyFallsBackToReferences(t *testing.T) {
	stubPlaneKeys(t, nil)
	cfg := cloudCfg(t)
	cfg.APIKeyEnv = "FLEET_KEY"
	t.Setenv("FLEET_KEY", "sk-fleet")
	t.Setenv("NODE_ENGINE_KEY", "sk-node")
	ctx := context.Background()

	key, fromPlane, err := cfg.cloudEngineKey(ctx, NodeConfig{Name: "cloud", Kind: KindCloud}, false)
	if err != nil || key != "sk-fleet" || fromPlane {
		t.Errorf("key = %q, fromPlane %v, %v; want sk-fleet as a fallback", key, fromPlane, err)
	}
	own := NodeConfig{Name: "cloud", Kind: KindCloud, EngineTokenEnv: "NODE_ENGINE_KEY"}
	key, fromPlane, err = cfg.cloudEngineKey(ctx, own, false)
	if err != nil || key != "sk-node" || fromPlane {
		t.Errorf("key = %q, fromPlane %v, %v; want sk-node as a fallback", key, fromPlane, err)
	}
	// A fallback key is not cached as a plane key.
	if _, ok := cfg.engineKeys.get("cloud"); ok {
		t.Error("a fallback key was cached as the plane's")
	}
}

// A reference that is named but set nowhere names the variable.
func TestCloudEngineKeyUnsetReferenceNamesItself(t *testing.T) {
	stubPlaneKeys(t, nil)
	cfg := cloudCfg(t)
	cfg.APIKeyEnv = "MISSING_FLEET_KEY"
	_, _, err := cfg.cloudEngineKey(context.Background(), NodeConfig{Name: "cloud", Kind: KindCloud}, false)
	if err == nil || !strings.Contains(err.Error(), "MISSING_FLEET_KEY") {
		t.Errorf("err = %v; want it to name MISSING_FLEET_KEY", err)
	}
}

// With the plane failing and nothing named, the error names the node, the
// plane's failure, and both places a reference can be named.
func TestCloudEngineKeyNothingAnywhereFails(t *testing.T) {
	stubPlaneKeys(t, nil)
	cfg := cloudCfg(t)
	_, _, err := cfg.cloudEngineKey(context.Background(), NodeConfig{Name: "cloud", Kind: KindCloud}, false)
	if err == nil {
		t.Fatal("a cloud node with no key anywhere should fail")
	}
	for _, want := range []string{`"cloud"`, "node has no API key", "engineTokenEnv", "apiKeyEnv"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message should mention %q, got: %v", want, err)
		}
	}
}

// A reply carrying no key is a failed read, not an empty key.
func TestCloudEngineKeyEmptyReplyIsAFailure(t *testing.T) {
	stubPlaneKeys(t, map[string]string{"cloud": ""})
	cfg := cloudCfg(t)
	_, _, err := cfg.cloudEngineKey(context.Background(), NodeConfig{Name: "cloud", Kind: KindCloud}, false)
	if err == nil || !strings.Contains(err.Error(), "no key") {
		t.Errorf("err = %v; want a no-key failure", err)
	}
}

// A refresh never falls back to the references: only the plane's current
// value is of use once the engine has refused a key.
func TestRefreshCloudEngineKeyDoesNotFallBack(t *testing.T) {
	stubPlaneKeys(t, nil)
	cfg := cloudCfg(t)
	cfg.APIKeyEnv = "FLEET_KEY"
	t.Setenv("FLEET_KEY", "sk-fleet")
	if key, err := cfg.RefreshCloudEngineKey(context.Background(), NodeConfig{Name: "cloud", Kind: KindCloud}); err == nil {
		t.Errorf("refresh = %q; want an error when the plane cannot be read", key)
	}
}

// The fallback reference is the node's own, else the fleet's, else none.
func TestCloudEngineKeyReference(t *testing.T) {
	cfg := &Config{APIKeyEnv: "FLEET_KEY"}
	if got := cfg.CloudEngineKeyReference(NodeConfig{Name: "a"}); got != "FLEET_KEY" {
		t.Errorf("got %q, want FLEET_KEY", got)
	}
	if got := cfg.CloudEngineKeyReference(NodeConfig{Name: "a", EngineTokenEnv: "OWN"}); got != "OWN" {
		t.Errorf("got %q, want OWN", got)
	}
	if got := (&Config{}).CloudEngineKeyReference(NodeConfig{Name: "a"}); got != "" {
		t.Errorf("got %q, want empty", got)
	}
}

// A running cloud node's choice carries the plane key and says so, so the
// gateway can read it again on a 401.
func TestChoiceForRunningCloudNodeCarriesPlaneKey(t *testing.T) {
	stubPlaneKeys(t, map[string]string{"cloud": "sk-plane"})
	cfg := cloudCfg(t)
	cand := candidate{
		entry:  NodeConfig{Name: "cloud", Kind: KindCloud},
		result: NodeResult{Name: "cloud", Outcome: OutcomeOK, Status: daemon.StatusResponse{State: "running", Engine: &daemon.EngineEndpoint{Host: "10.0.0.1", Port: 8080, Path: "/v1"}}},
	}
	choice, err := cfg.choiceFor(context.Background(), cand, Want{Model: "m"}, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if choice.APIKey != "sk-plane" || !choice.KeyFromPlane {
		t.Errorf("choice key = %q, fromPlane %v; want sk-plane from the plane", choice.APIKey, choice.KeyFromPlane)
	}
}

// A woken cloud node is reached with its plane key, not the key a wake passes
// — which for a cloud node is the daemon-style reference, usually empty.
func TestChoiceForWokenCloudNodeCarriesPlaneKey(t *testing.T) {
	stubPlaneKeys(t, map[string]string{"cloud": "sk-plane"})
	cfg := cloudCfg(t)
	cand := candidate{
		entry:  NodeConfig{Name: "cloud", Kind: KindCloud},
		result: NodeResult{Name: "cloud", Outcome: OutcomeOK, Status: daemon.StatusResponse{State: "running", Engine: &daemon.EngineEndpoint{Host: "10.0.0.1", Port: 8080, Path: "/v1"}}},
	}
	choice, err := cfg.choiceFor(context.Background(), cand, Want{Model: "m"}, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if choice.APIKey != "sk-plane" || !choice.KeyFromPlane || !choice.Woken {
		t.Errorf("choice = key %q, fromPlane %v, woken %v; want sk-plane from the plane, woken", choice.APIKey, choice.KeyFromPlane, choice.Woken)
	}
}

// A woken daemon node keeps the key the wake gated it with.
func TestChoiceForWokenDaemonNodeKeepsWakeKey(t *testing.T) {
	reads := stubPlaneKeys(t, nil)
	cfg := cloudCfg(t)
	cand := candidate{
		entry:  NodeConfig{Name: "box", Kind: KindDaemon, Host: "box.local"},
		result: NodeResult{Name: "box", Outcome: OutcomeOK, Status: daemon.StatusResponse{State: "running", Engine: &daemon.EngineEndpoint{Port: 8080, RequiresKey: true}}},
	}
	choice, err := cfg.choiceFor(context.Background(), cand, Want{Model: "m"}, true, "sk-wake")
	if err != nil {
		t.Fatal(err)
	}
	if choice.APIKey != "sk-wake" || choice.KeyFromPlane {
		t.Errorf("choice key = %q, fromPlane %v; want sk-wake, not from the plane", choice.APIKey, choice.KeyFromPlane)
	}
	if *reads != 0 {
		t.Errorf("a daemon wake read the plane %d times, want 0", *reads)
	}
}

// A cloud node whose key cannot be found anywhere yields no choice, so nothing
// is launched against an engine it cannot authenticate to.
func TestChoiceForCloudNodeWithNoKeyFails(t *testing.T) {
	stubPlaneKeys(t, nil)
	cfg := cloudCfg(t)
	cand := candidate{
		entry:  NodeConfig{Name: "cloud", Kind: KindCloud},
		result: NodeResult{Name: "cloud", Outcome: OutcomeOK, Status: daemon.StatusResponse{State: "running", Engine: &daemon.EngineEndpoint{Host: "10.0.0.1", Port: 8080, Path: "/v1"}}},
	}
	choice, err := cfg.choiceFor(context.Background(), cand, Want{Model: "m"}, false, "")
	if err == nil || choice != nil {
		t.Fatalf("choice = %+v, err = %v; want no choice and an error", choice, err)
	}
	if !strings.Contains(err.Error(), "apiKeyEnv") {
		t.Errorf("err = %v; want it to name where a key can be set", err)
	}
}
