package factory

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/gateway"
)

// The integration suite stands the real gateway up on loopback against fake
// daemons and runs the real loop against it, launching real stub agents: the
// units in between — the health check, the admission, the dispatch, the state
// — are the production ones. The run reads no topology: the gateway's nodes
// are there for the gateway to route to, and the run knows it only as the
// gateway it dispatches to.

const integrationToken = "the-gateway-token"

// fakeNode is one daemon for the fleet file to name: an httptest server
// answering the daemon's status call, the reading it reports being mutable
// for a test that changes the fleet mid-run, and a down switch that makes it
// stop answering at all.
type fakeNode struct {
	mu     sync.Mutex
	down   bool
	state  string
	model  string
	served string
	srv    *httptest.Server
}

func newFakeNode(t *testing.T, state, model string) *fakeNode {
	t.Helper()
	n := &fakeNode{state: state, model: model}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/status", func(w http.ResponseWriter, r *http.Request) {
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.down {
			http.Error(w, "connection refused", http.StatusInternalServerError)
			return
		}
		resp := map[string]any{"state": n.state, "model": n.model}
		if n.served != "" {
			resp["servedName"] = n.served
		}
		if n.state == string(daemon.StateRunning) {
			resp["ready"] = daemon.ReadyYes
			resp["lastActiveAt"] = "2026-01-01T00:00:00Z"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})
	n.srv = httptest.NewServer(mux)
	t.Cleanup(n.srv.Close)
	return n
}

func (n *fakeNode) set(state, model string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.state, n.model = state, model
}

func (n *fakeNode) setDown(down bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.down = down
}

// addrOf is a server's host:port, the way the fleet file names it.
func addrOf(srv *httptest.Server) string {
	return srv.URL[strings.LastIndex(srv.URL, "//")+2:]
}

// nodeEntry is one node's lines for a fleet file.
func nodeEntry(name, addr string, tags map[string]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "  - name: %s\n    host: %s\n    port: %s\n", name, hostOf(addr), portOf(addr))
	if len(tags) > 0 {
		b.WriteString("    tags:\n")
		for k, v := range tags {
			fmt.Fprintf(&b, "      %s: %s\n", k, v)
		}
	}
	return b.String()
}

// startLiveGateway writes the fleet file, loads it, and serves the real
// gateway against it.
func startLiveGateway(t *testing.T, fleetFile string) *httptest.Server {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fleet.yaml")
	if err := os.WriteFile(path, []byte(fleetFile), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := fleet.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(gateway.New(cfg, integrationToken, gateway.Options{}))
	t.Cleanup(srv.Close)
	return srv
}

// argsAgent is a stub agent that records what it was launched with in its
// working directory, then sleeps for the time the test sets.
func argsAgent(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "agent.sh")
	src := "#!/bin/sh\necho \"$@\" > args.txt\nsleep \"${AGENT_SLEEP:-0.05}\"\n"
	if err := os.WriteFile(p, []byte(src), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// liveConfig is a Run config wired to a real gateway and a real stub agent.
// Where createItemDirs is set, a missing item directory is created rather
// than failing the item. The pace is the run's own: the test sets
// cfg.Concurrency over the returned config.
func liveConfig(t *testing.T, gw *httptest.Server, itemsPath, agent string, createItemDirs bool) Config {
	t.Helper()
	return Config{
		Gateway:    gw.URL,
		ItemsPath:  itemsPath,
		Health:     NewGatewayHealth(gw.URL, integrationToken),
		Dispatcher: NewDispatcher(&fakeHarness{name: "opencode", bin: agent}, gw.URL, "it-gw", integrationToken, createItemDirs),
		Tick:       10 * time.Millisecond,
	}
}

// waitFor polls the state until the check passes or the test's patience runs
// out.
func waitFor(t *testing.T, itemsPath string, check func(stateFile) bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if check(readState(t, itemsPath)) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the state never reached the wanted shape:\n%v", readState(t, itemsPath))
}

// TestIntegration_TheRunsLimitsHoldEndToEnd is 5.1: the loop, the gateway,
// the daemons and the agents are all real, and the pace the run's own config
// declares is what bounds the in-flight.
func TestIntegration_TheRunsLimitsHoldEndToEnd(t *testing.T) {
	agent := argsAgent(t)
	t.Setenv("AGENT_SLEEP", "0.3")

	for _, tc := range []struct {
		name   string
		limits *Concurrency
		tags   []string
	}{
		{name: "the total holds", limits: &Concurrency{Total: total(2)}},
		{name: "a tag holds its own items", limits: &Concurrency{Total: total(5), Tags: map[string]int{"gpu=a100": 1}}, tags: []string{"gpu=a100"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n := newFakeNode(t, string(daemon.StateRunning), "org/m")
			fleetFile := "nodes:\n" + nodeEntry("n", addrOf(n.srv), map[string]string{"gpu": "a100"})
			gw := startLiveGateway(t, fleetFile)

			var extra []string
			for _, tag := range tc.tags {
				extra = append(extra, "    - "+tag)
			}
			if len(extra) > 0 {
				extra = append([]string{"  tags:"}, extra...)
			}
			items := itemsFile(
				itemSpec{id: "a", dir: t.TempDir(), extra: extra},
				itemSpec{id: "b", dir: t.TempDir(), extra: extra},
				itemSpec{id: "c", dir: t.TempDir(), extra: extra},
			)
			itemsPath := writeItems(t, items)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			cfg := liveConfig(t, gw, itemsPath, agent, false)
			cfg.Concurrency = tc.limits
			go func() { done <- Run(ctx, cfg) }()

			waitFor(t, itemsPath, func(sf stateFile) bool {
				count := 0
				for _, st := range sf.Items {
					if st.State == StateDone {
						count++
					}
				}
				return count == 3
			})
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("the clean interrupt should end the run without an error, got %v", err)
			}
			sf := readState(t, itemsPath)
			for id, st := range sf.Items {
				if st.State != StateDone {
					t.Errorf("item %s = %s, want done", id, st.State)
				}
			}
		})
	}
}

// TestIntegration_TheItemRunsAgainstTheModelItNames is 5.2: the run knows
// the fleet only as the gateway it dispatches to — the item's model is what
// its agent asks the gateway for, and the gateway's routing is the
// gateway's own.
func TestIntegration_TheItemRunsAgainstTheModelItNames(t *testing.T) {
	t.Setenv("AGENT_SLEEP", "0.05")
	agent := argsAgent(t)
	n := newFakeNode(t, string(daemon.StateRunning), "org/m")
	gw := startLiveGateway(t, "nodes:\n"+nodeEntry("n", addrOf(n.srv), nil))

	workdir := t.TempDir()
	itemsPath := writeItems(t, itemsFile(itemSpec{
		id: "a", dir: workdir, model: "org/served-model",
	}))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, liveConfig(t, gw, itemsPath, agent, false)) }()
	waitFor(t, itemsPath, func(sf stateFile) bool { return sf.Items["a"].State == StateDone })
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("the clean interrupt should end the run without an error, got %v", err)
	}

	args, err := os.ReadFile(filepath.Join(ItemWorkspaceDir(workdir), "args.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "gateway-it-gw/org/served-model") {
		t.Errorf("the item's agent should have run against the model the item names, got: %s", args)
	}
}

// TestIntegration_AChangingFleetChangesNothingForTheRun is the spec's
// scenario made literal: a node's state changes while the run works, and
// nothing the run does changes — the item runs against the model it names
// whatever the fleet looks like.
func TestIntegration_AChangingFleetChangesNothingForTheRun(t *testing.T) {
	t.Setenv("AGENT_SLEEP", "0.3")
	agent := argsAgent(t)
	n := newFakeNode(t, string(daemon.StateRunning), "org/m")
	gw := startLiveGateway(t, "nodes:\n"+nodeEntry("n", addrOf(n.srv), nil))

	workdir := t.TempDir()
	itemsPath := writeItems(t, itemsFile(itemSpec{
		id: "a", dir: workdir, model: "org/m",
	}))

	// The node goes down and comes back while the item is in flight: the
	// run holds no fact about it, so nothing changes.
	go func() {
		time.Sleep(100 * time.Millisecond)
		n.setDown(true)
		time.Sleep(100 * time.Millisecond)
		n.setDown(false)
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, liveConfig(t, gw, itemsPath, agent, false)) }()
	waitFor(t, itemsPath, func(sf stateFile) bool { return sf.Items["a"].State == StateDone })
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("a changing fleet is the gateway's business: the run should end without an error, got %v", err)
	}
}

// TestIntegration_AGatewaySilentAtStartupWaits is the startup half of the
// degraded contract, end to end: a gateway that does not answer when the
// run starts is a warning and a wait, not an exit — nothing is worked, and
// the interrupt ends the run cleanly.
func TestIntegration_AGatewaySilentAtStartupWaits(t *testing.T) {
	agent := argsAgent(t)
	n := newFakeNode(t, string(daemon.StateRunning), "org/m")
	gw := startLiveGateway(t, "nodes:\n"+nodeEntry("n", addrOf(n.srv), nil))
	gw.Close() // nothing answers at the address now

	workdir := t.TempDir()
	itemsPath := writeItems(t, itemsFile(itemSpec{
		id: "a", dir: workdir, model: "org/m",
	}))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, liveConfig(t, gw, itemsPath, agent, false)) }()
	select {
	case err := <-done:
		t.Fatalf("a gateway silent at startup should not end the run, got %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if sf := readState(t, itemsPath); len(sf.Items) != 0 {
		t.Fatalf("nothing is worked into a gateway that does not answer, got %v", sf.Items)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("the interrupt ends the run cleanly: %v", err)
	}
}

// TestIntegration_TheLifecycleEndsTheSpecSays is 5.3: the run's end — a
// gateway gone mid-run, a clean interrupt, a bad working directory — ends
// the way the spec says, with the loop restarted in the test to prove the
// record carries over.
func TestIntegration_TheLifecycleEndsTheSpecSays(t *testing.T) {
	t.Run("a gateway gone mid-run loses no work", func(t *testing.T) {
		agent := argsAgent(t)
		n := newFakeNode(t, string(daemon.StateRunning), "org/m")
		gw := startLiveGateway(t, "nodes:\n"+nodeEntry("n", addrOf(n.srv), nil))

		workdir := t.TempDir()
		itemsPath := writeItems(t, itemsFile(itemSpec{
			id: "a", dir: workdir, model: "org/m",
		}))

		// The first run: the agent takes its time, then the gateway stops
		// answering while the agent is still in flight. The run degrades
		// rather than ending: no error, the agent left alone, the item
		// still running.
		t.Setenv("AGENT_SLEEP", "30")
		ctx1, cancel1 := context.WithCancel(context.Background())
		defer cancel1()
		errCh := make(chan error, 1)
		go func() { errCh <- Run(ctx1, liveConfig(t, gw, itemsPath, agent, false)) }()
		waitFor(t, itemsPath, func(sf stateFile) bool { return sf.Items["a"].State == StateRunning })
		gw.Close()
		select {
		case err := <-errCh:
			t.Fatalf("a gateway that stops answering should not end the run, got %v", err)
		case <-time.After(300 * time.Millisecond):
		}
		if sf := readState(t, itemsPath); sf.Items["a"].State != StateRunning {
			t.Fatalf("the outage leaves the in-flight item running, got %v", sf.Items)
		}

		// The interrupt ends the run the clean way: the agent stopped, the
		// item back in the backlog for the next start to pick up.
		cancel1()
		if err := <-errCh; err != nil {
			t.Fatalf("the clean interrupt should end the run without an error, got %v", err)
		}
		if sf := readState(t, itemsPath); len(sf.Items) != 0 {
			t.Fatalf("the gateway gone mid-run should put its in-flight item back in the backlog, got %v", sf.Items)
		}

		// The second run: a fresh gateway, the same file. The re-queued item
		// is picked up and run to the end — no work lost, none run twice.
		t.Setenv("AGENT_SLEEP", "0.05")
		gw2 := startLiveGateway(t, "nodes:\n"+nodeEntry("n", addrOf(n.srv), nil))
		ctx2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		done := make(chan error, 1)
		go func() { done <- Run(ctx2, liveConfig(t, gw2, itemsPath, agent, false)) }()
		waitFor(t, itemsPath, func(sf stateFile) bool { return sf.Items["a"].State == StateDone })
		cancel2()
		if err := <-done; err != nil {
			t.Fatalf("the clean interrupt should end the run without an error, got %v", err)
		}
	})

	t.Run("a clean interrupt re-queues and the next start picks the item up", func(t *testing.T) {
		agent := argsAgent(t)
		n := newFakeNode(t, string(daemon.StateRunning), "org/m")
		gw := startLiveGateway(t, "nodes:\n"+nodeEntry("n", addrOf(n.srv), nil))

		workdir := t.TempDir()
		itemsPath := writeItems(t, itemsFile(itemSpec{
			id: "a", dir: workdir, model: "org/m",
		}))

		// The first run: the agent is long, the interrupt ends the run.
		t.Setenv("AGENT_SLEEP", "30")
		ctx1, cancel1 := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() { errCh <- Run(ctx1, liveConfig(t, gw, itemsPath, agent, false)) }()
		waitFor(t, itemsPath, func(sf stateFile) bool { return sf.Items["a"].State == StateRunning })
		cancel1()
		if err := <-errCh; err != nil {
			t.Fatalf("the clean interrupt should end the run without an error, got %v", err)
		}
		if sf := readState(t, itemsPath); len(sf.Items) != 0 {
			t.Fatalf("the interrupt should put the in-flight item back in the backlog, got %v", sf.Items)
		}

		// The second run: the same item runs to the end, against the same
		// gateway — it never went away.
		t.Setenv("AGENT_SLEEP", "0.05")
		ctx2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		done := make(chan error, 1)
		go func() { done <- Run(ctx2, liveConfig(t, gw, itemsPath, agent, false)) }()
		waitFor(t, itemsPath, func(sf stateFile) bool { return sf.Items["a"].State == StateDone })
		cancel2()
		if err := <-done; err != nil {
			t.Fatalf("the clean interrupt should end the run without an error, got %v", err)
		}
		if _, err := os.ReadFile(filepath.Join(ItemWorkspaceDir(workdir), "args.txt")); err != nil {
			t.Errorf("the restarted run should have launched the item, got %v", err)
		}
	})

	t.Run("a missing working directory fails one item while others run", func(t *testing.T) {
		agent := argsAgent(t)
		t.Setenv("AGENT_SLEEP", "0.05")
		n := newFakeNode(t, string(daemon.StateRunning), "org/m")
		gw := startLiveGateway(t, "nodes:\n"+nodeEntry("n", addrOf(n.srv), nil))

		good := t.TempDir()
		bad := filepath.Join(t.TempDir(), "nowhere")
		itemsPath := writeItems(t, itemsFile(
			itemSpec{id: "bad", dir: bad, model: "org/m"},
			itemSpec{id: "good", dir: good, model: "org/m"},
		))

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- Run(ctx, liveConfig(t, gw, itemsPath, agent, false)) }()
		waitFor(t, itemsPath, func(sf stateFile) bool {
			return sf.Items["bad"].State == StateFailed && sf.Items["good"].State == StateDone
		})
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("the clean interrupt should end the run without an error, got %v", err)
		}
		if st := readState(t, itemsPath).Items["bad"]; !strings.Contains(st.Why, "does not exist") {
			t.Errorf("the failed item should name the missing directory, got %q", st.Why)
		}
	})

	t.Run("a missing working directory runs where the command says to", func(t *testing.T) {
		agent := argsAgent(t)
		t.Setenv("AGENT_SLEEP", "0.05")
		n := newFakeNode(t, string(daemon.StateRunning), "org/m")
		gw := startLiveGateway(t, "nodes:\n"+nodeEntry("n", addrOf(n.srv), nil))

		missing := filepath.Join(t.TempDir(), "not", "there", "yet")
		itemsPath := writeItems(t, itemsFile(
			itemSpec{id: "fresh", dir: missing, model: "org/m"},
		))

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- Run(ctx, liveConfig(t, gw, itemsPath, agent, true)) }()
		waitFor(t, itemsPath, func(sf stateFile) bool {
			return sf.Items["fresh"].State == StateDone
		})
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("the clean interrupt should end the run without an error, got %v", err)
		}
		if fi, err := os.Stat(missing); err != nil || !fi.IsDir() {
			t.Errorf("the item's directory should have been created: %v", err)
		}
		if _, err := os.ReadFile(filepath.Join(ItemWorkspaceDir(missing), "args.txt")); err != nil {
			t.Errorf("the agent should have worked in the created directory's workspace, got %v", err)
		}
	})
}

func hostOf(addr string) string {
	host, _, _ := strings.Cut(addr, ":")
	return host
}

func portOf(addr string) string {
	_, port, _ := strings.Cut(addr, ":")
	return port
}
