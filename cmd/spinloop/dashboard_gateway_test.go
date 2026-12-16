package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/fleet"
)

// A fleet file naming a gateway carries a card first; a file naming none
// carries none.
func TestDashModelForGatewayCard(t *testing.T) {
	t.Setenv("GW_CARD_TEST", "secret-token")
	writeFleetFile(t, "nodes:\n  - name: alpha-node\n    host: 127.0.0.1\n    port: 4242\ngateway:\n  url: http://127.0.0.1:9999\n  tokenEnv: GW_CARD_TEST\n")
	m, err := dashModelFor(context.Background(), fleetTarget{})
	if err != nil {
		t.Fatal(err)
	}
	if m.gw == nil {
		t.Fatal("the board did not carry the gateway card")
	}
	if m.gw.url != "http://127.0.0.1:9999" {
		t.Errorf("card url = %q", m.gw.url)
	}
	if m.gw.token != "secret-token" {
		t.Errorf("card token = %q", m.gw.token)
	}
	if m.tileCount() != 2 {
		t.Fatalf("tiles = %d, want 2 (one node + the card)", m.tileCount())
	}
	m.width, m.height = 120, 40
	view := m.View()
	if !strings.Contains(view, "127.0.0.1:9999") {
		t.Errorf("board does not show the card's address:\n%s", view)
	}
	if !strings.Contains(view, "gateway + 1 node") {
		t.Errorf("header does not count the gateway card:\n%s", view)
	}
	// The card is drawn first: its address comes before the node's tile.
	cardAt := strings.Index(view, "127.0.0.1:9999")
	nodeAt := strings.Index(view, "alpha-node")
	if cardAt < 0 || nodeAt < 0 {
		t.Fatalf("the grid is missing the card or the node:\n%s", view)
	}
	if cardAt > nodeAt {
		t.Errorf("the card is not drawn first:\n%s", view)
	}
}

// A fleet file with no gateway section carries no card, and the board is
// exactly the nodes.
func TestDashModelForNoGatewayCard(t *testing.T) {
	writeFleetFile(t, "nodes:\n  - name: a\n    host: 127.0.0.1\n    port: 4242\n")
	m, err := dashModelFor(context.Background(), fleetTarget{})
	if err != nil {
		t.Fatal(err)
	}
	if m.gw != nil {
		t.Fatal("the board carried a gateway card for a file that names none")
	}
	if m.tileCount() != 1 {
		t.Fatalf("tiles = %d, want 1", m.tileCount())
	}
	if cmd := m.startGatewayProbeRound(); cmd != nil {
		t.Error("a board with no gateway started a probe round")
	}
}

// A narrowed board — the --node flag's one node — still carries the gateway
// card: the card is a fact of the file, not of the narrowing.
func TestDashModelForGatewayCardNarrowedBoard(t *testing.T) {
	t.Setenv("GW_CARD_TEST", "secret-token")
	writeFleetFile(t, "nodes:\n  - name: a\n    host: 127.0.0.1\n    port: 4242\n  - name: b\n    host: 127.0.0.1\n    port: 4243\ngateway:\n  url: http://127.0.0.1:9999\n  tokenEnv: GW_CARD_TEST\n")
	m, err := dashModelFor(context.Background(), fleetTarget{nodeName: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if m.gw == nil {
		t.Fatal("a narrowed board lost the gateway card")
	}
	if len(m.entries) != 1 || m.entries[0].name != "a" {
		t.Fatalf("the board is not narrowed to one node: %+v", m.entries)
	}
	if m.tileCount() != 2 {
		t.Fatalf("tiles = %d, want 2 (one node + the card)", m.tileCount())
	}
}

// A gateway token reference that resolves to nothing is a standing reason on
// the card — the board still opens, the health poll never starts, and the
// card shows the reason.
func TestDashModelForGatewayTokenError(t *testing.T) {
	writeFleetFile(t, "nodes:\n  - name: a\n    host: 127.0.0.1\n    port: 4242\ngateway:\n  url: http://127.0.0.1:9999\n  tokenEnv: NO_SUCH_SPINLOOP_VAR\n")
	m, err := dashModelFor(context.Background(), fleetTarget{})
	if err != nil {
		t.Fatalf("a gateway with an unresolvable token failed the board open: %v", err)
	}
	if m.gw == nil {
		t.Fatal("the board did not carry the gateway card")
	}
	if m.gw.healthSkip == false {
		t.Error("the card does not carry the health-skip flag")
	}
	if m.gw.reason == "" {
		t.Error("the card carries no reason for the unresolvable token")
	}
	if !strings.Contains(m.gw.reason, "NO_SUCH_SPINLOOP_VAR") {
		t.Errorf("reason = %q, want it to name the token variable", m.gw.reason)
	}
	if cmd := m.startGatewayProbeRound(); cmd != nil {
		t.Error("a card whose token never resolved started a probe round")
	}
	m.width, m.height = 80, 24
	if !strings.Contains(m.View(), "NO_SUCH_SPINLOOP_VAR") {
		t.Errorf("card does not show the reason:\n%s", m.View())
	}
}

// The health round polls /health and folds the answer into the card.
func TestDashGatewayHealthPoll(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()
	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: up.URL, token: "secret-token", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		width:   80, height: 24,
	}
	cmd := m.startGatewayProbeRound()
	if cmd == nil {
		t.Fatal("no probe round to run")
	}
	msg, ok := cmd().(dashGatewayProbeMsg)
	if !ok {
		t.Fatalf("probe round answered %T, want dashGatewayProbeMsg", msg)
	}
	if !msg.up {
		t.Fatalf("a reachable gateway read not-up: %v", msg.reason)
	}
	// Fold the answer in the way the program does.
	m2, _ := m.Update(msg)
	mm := m2.(*dashModel)
	if !mm.gw.up {
		t.Fatal("the card did not carry the answer")
	}
	if mm.gw.at.IsZero() {
		t.Fatal("the card did not carry the poll's instant")
	}
}

// An unreachable gateway reads with its reason, not as up.
func TestDashGatewayHealthPollUnreachable(t *testing.T) {
	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:1", token: "", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		width:   80, height: 24,
	}
	cmd := m.startGatewayProbeRound()
	msg := cmd().(dashGatewayProbeMsg)
	if msg.up {
		t.Fatal("an unreachable gateway read up")
	}
	if msg.reason == "" {
		t.Fatal("the card did not carry the reason it could not be reached")
	}
}

// A wrong token reads as the reason, not as up.
func TestDashGatewayHealthPollWrongToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: srv.URL, token: "wrong", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		width:   80, height: 24,
	}
	cmd := m.startGatewayProbeRound()
	msg := cmd().(dashGatewayProbeMsg)
	if msg.up {
		t.Fatal("a gateway that rejects the token read up")
	}
	if !strings.Contains(msg.reason, "401") {
		t.Errorf("reason = %q, want it to name the answer", msg.reason)
	}
}

// The card renders in the grid, carries the address and the reachability, and
// is selectable like a node.
func TestDashGatewayCardRenders(t *testing.T) {
	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", up: true, at: time.Now(), nodeCount: 3, cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		width:   80, height: 40,
	}
	view := m.View()
	if !strings.Contains(view, "http://127.0.0.1:9999") {
		t.Errorf("grid does not show the card's address:\n%s", view)
	}
	if !strings.Contains(view, "up") {
		t.Errorf("grid does not show the card's reachability:\n%s", view)
	}
	if !strings.Contains(view, "nodes: 3") {
		t.Errorf("grid does not show the card's node count:\n%s", view)
	}
	// A card with the selection on the node renders unselected.
	m.cursor = 1
	if view := m.View(); !strings.Contains(view, "nodes: 3") {
		t.Errorf("an unselected card does not show the node count:\n%s", view)
	}
	// The selection follows the grid: moving up from the node lands on
	// the card.
	m2, _ := m.Update(dashKey("up"))
	mm := m2.(*dashModel)
	if mm.cursor != 0 {
		t.Fatalf("up did not move the selection onto the card: %d", mm.cursor)
	}
	if !mm.isGatewayCursor() {
		t.Fatal("the cursor is on the card but isGatewayCursor says no")
	}
}

// The keys that drive a node drive nothing for the card, and the footer does
// not name them.
func TestDashGatewayCardTakesNoActions(t *testing.T) {
	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		cursor:  0,
		width:   80, height: 24,
	}
	for _, key := range []string{"s", "x", "k", "a"} {
		m2, cmd := m.Update(dashKey(key))
		mm := m2.(*dashModel)
		if cmd != nil {
			t.Errorf("%q returned a command: %v", key, cmd)
		}
		if mm.confirm || mm.keepPrompt {
			t.Errorf("%q opened a prompt on the card", key)
		}
		if len(mm.actions) > 0 && mm.actions[0].verb != "" {
			t.Errorf("%q started an action on the node behind the card", key)
		}
		if mm.cursor != 0 {
			t.Errorf("%q moved the selection", key)
		}
		m = mm
	}
	view := m.View()
	if strings.Contains(view, "s start") || strings.Contains(view, "x stop") || strings.Contains(view, "k keep") || strings.Contains(view, "a abort") {
		t.Errorf("footer names node keys for the card:\n%s", view)
	}
	if !strings.Contains(view, "g format") {
		t.Errorf("footer omits the board-level format key:\n%s", view)
	}
}

// The format key still works for the card — it is board-level.
func TestDashGatewayCardFormatToggleWorks(t *testing.T) {
	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		cursor:  0,
		gauge:   true,
		width:   80, height: 24,
	}
	m2, _ := m.Update(dashKey("g"))
	mm := m2.(*dashModel)
	if mm.gauge {
		t.Fatal("g did not toggle the board's format")
	}
}

// The gateway card is opened by enter and closed by escape, like a node, and
// the refresh continues behind it.
func TestDashGatewayEnterOpensEscapeReturns(t *testing.T) {
	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		cursor:  0,
		width:   80, height: 24,
	}
	m2, _ := m.Update(dashKey("enter"))
	mm := m2.(*dashModel)
	if !mm.detail {
		t.Fatal("enter did not open the gateway's details screen")
	}
	if mm.cursor != 0 {
		t.Fatalf("enter moved the selection: %d", mm.cursor)
	}
	if !strings.Contains(mm.View(), "gateway: gw") {
		t.Errorf("details screen is not showing the gateway:\n%s", mm.View())
	}
	m3, _ := mm.Update(dashKey("esc"))
	mm2 := m3.(*dashModel)
	if mm2.detail {
		t.Fatal("escape did not close the details screen")
	}
	if mm2.cursor != 0 {
		t.Fatalf("escape moved the selection: %d", mm2.cursor)
	}
}

// The board's refresh continues behind the gateway's details screen: the
// health poll is due on the board's tick whatever is open.
func TestDashGatewayRefreshContinuesBehindTheDetailScreen(t *testing.T) {
	// The health fetch is never run: the tick starts the round and the
	// test discards the command, so no network call happens.
	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		cursor:  0,
		width:   80, height: 24,
	}
	m.openGatewayDetail()
	if !m.detail {
		t.Fatal("the details screen did not open")
	}
	if m.gwHealthBusy {
		t.Fatal("the open started a health round")
	}
	m2, _ := m.Update(dashTickMsg{})
	mm := m2.(*dashModel)
	if !mm.gwHealthBusy {
		t.Fatal("the board did not refresh the gateway behind the details screen")
	}
}

// The probe runs on open, not on board open: building the board and the
// board's own ticks never probe; only the details screen's open starts the
// probe.
func TestDashGatewayProbeRunsOnOpen(t *testing.T) {
	t.Setenv("GW_PROBE_TEST", "secret-token")
	writeFleetFile(t, "nodes:\n  - name: a\n    host: 127.0.0.1\n    port: 4242\ngateway:\n  url: http://127.0.0.1:9999\n  tokenEnv: GW_PROBE_TEST\n")
	probed := 0
	origProbe := probeGatewayStack
	probeGatewayStack = func(ctx context.Context) (string, error) {
		probed++
		return "/cloud-vm-llm/lambda/gateway", nil
	}
	defer func() { probeGatewayStack = origProbe }()
	origFetch := fetchGatewayLogsFn
	fetchGatewayLogsFn = func(ctx context.Context, region, group string, limit int, start time.Time) (cloud.LogResult, error) {
		return cloud.LogResult{}, nil
	}
	defer func() { fetchGatewayLogsFn = origFetch }()

	m, err := dashModelFor(context.Background(), fleetTarget{})
	if err != nil {
		t.Fatal(err)
	}
	// The board's own cadence: a tick must not probe — the probe is the
	// details screen's open, never the board's.
	m2, _ := m.Update(dashTickMsg{})
	mm := m2.(*dashModel)
	if probed != 0 {
		t.Fatalf("the probe ran on board open or on a board tick: %d probes", probed)
	}
	_, cmd := mm.Update(dashKey("enter"))
	if cmd == nil {
		t.Fatal("open started no command")
	}
	runOpenedLogRound(t, cmd)
	if probed != 1 {
		t.Fatalf("the probe ran %d times, want exactly one on open", probed)
	}
}

// A stack that is not deployed is reported as not cloud-deployed: the screen
// states the limit and the probe's reason.
func TestDashGatewayNotDeployedStatesTheLimit(t *testing.T) {
	origProbe := probeGatewayStack
	probeGatewayStack = func(ctx context.Context) (string, error) {
		return "", errors.New("stack \"cloud-vm-llm-gateway\" is not deployed")
	}
	defer func() { probeGatewayStack = origProbe }()

	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		cursor:  0,
		width:   80, height: 24,
	}
	cmd := m.openGatewayDetail()
	if cmd == nil {
		t.Fatal("open started no round")
	}
	// Run the round the open started — the probe is its first step, and the
	// log read is never reached when the probe fails.
	msg := runOpenedLogRound(t, cmd)
	m2, _ := m.Update(msg)
	mm := m2.(*dashModel)
	view := mm.View()
	if !strings.Contains(view, "log streaming is only available for cloud-deployed gateways") {
		t.Errorf("details screen does not state the limit:\n%s", view)
	}
	if !strings.Contains(view, "is not deployed") {
		t.Errorf("details screen does not carry the probe's reason:\n%s", view)
	}
	if !strings.Contains(view, "http://127.0.0.1:9999") {
		t.Errorf("details screen omits the address:\n%s", view)
	}
}

// runOpenedLogRound runs the log round the open batches with the tick and
// gives back its message. The tick is never run: it waits a full interval.
func runOpenedLogRound(t *testing.T, cmd tea.Cmd) dashGatewayLogMsg {
	t.Helper()
	batch, ok := cmd().(tea.BatchMsg)
	if !ok || len(batch) < 2 {
		t.Fatalf("open answered %T, want a batch carrying the tick and the log round", cmd)
	}
	msg, ok := batch[1]().(dashGatewayLogMsg)
	if !ok {
		t.Fatalf("log round answered %T, want dashGatewayLogMsg", msg)
	}
	return msg
}

// A cloud-deployed gateway streams its log lines; the events appear in the pane.
func TestDashGatewayLogStreams(t *testing.T) {
	origProbe := probeGatewayStack
	probeGatewayStack = func(ctx context.Context) (string, error) {
		return "/cloud-vm-llm/lambda/gateway", nil
	}
	defer func() { probeGatewayStack = origProbe }()
	origFetch := fetchGatewayLogsFn
	fetchGatewayLogsFn = func(ctx context.Context, region, group string, limit int, start time.Time) (cloud.LogResult, error) {
		return cloud.LogResult{Events: []cloud.LogEvent{
			{Timestamp: time.Now(), Source: cloud.LogSourceGateway, Message: "gateway line one", ID: "a"},
			{Timestamp: time.Now().Add(time.Second), Source: cloud.LogSourceGateway, Message: "gateway line two", ID: "b"},
		}}, nil
	}
	defer func() { fetchGatewayLogsFn = origFetch }()

	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		cursor:  0,
		width:   80, height: 24,
	}
	cmd := m.openGatewayDetail()
	msg := runOpenedLogRound(t, cmd)
	m2, _ := m.Update(msg)
	mm := m2.(*dashModel)
	view := mm.View()
	if !strings.Contains(view, "gateway line one") || !strings.Contains(view, "gateway line two") {
		t.Errorf("log pane does not show the gateway's events:\n%s", view)
	}
	if !mm.gw.cloudDeployed {
		t.Error("the model did not carry the probe's answer")
	}
}

// Pausing the log stops the chain; resuming fetches whatever was written in
// the meantime.
func TestDashGatewayPauseResumesLog(t *testing.T) {
	origProbe := probeGatewayStack
	probeGatewayStack = func(ctx context.Context) (string, error) {
		return "/cloud-vm-llm/lambda/gateway", nil
	}
	defer func() { probeGatewayStack = origProbe }()
	calls := 0
	origFetch := fetchGatewayLogsFn
	fetchGatewayLogsFn = func(ctx context.Context, region, group string, limit int, start time.Time) (cloud.LogResult, error) {
		calls++
		return cloud.LogResult{Events: []cloud.LogEvent{
			{Timestamp: time.Now(), Source: cloud.LogSourceGateway, Message: fmt.Sprintf("line %d", calls), ID: fmt.Sprintf("id-%d", calls)},
		}}, nil
	}
	defer func() { fetchGatewayLogsFn = origFetch }()

	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		cursor:  0,
		width:   80, height: 24,
	}
	cmd := m.openGatewayDetail()
	msg := runOpenedLogRound(t, cmd)
	m2, _ := m.Update(msg)
	mm := m2.(*dashModel)
	// Pause the log.
	m3, _ := mm.Update(dashKey("f"))
	mm = m3.(*dashModel)
	if mm.detailLog.follow {
		t.Fatal("f did not pause the log")
	}
	// The header shows the paused state.
	if !strings.Contains(mm.View(), "log: paused") {
		t.Errorf("the header does not name the paused state:\n%s", mm.View())
	}
	// The tick must not start a round while paused.
	m4, cmd := mm.Update(detailLogTickMsg{})
	mm = m4.(*dashModel)
	if cmd == nil {
		t.Fatal("the tick stopped while the screen was open")
	}
	if calls != 1 {
		t.Fatalf("the paused tick started a round: calls = %d", calls)
	}
	// Resume — the tick starts a round again, and the round fetches the
	// events the gateway wrote while paused.
	m5, _ := mm.Update(dashKey("f"))
	mm = m5.(*dashModel)
	m6, cmd := mm.Update(detailLogTickMsg{})
	mm = m6.(*dashModel)
	if !mm.detailLog.follow {
		t.Fatal("f did not resume the log")
	}
	if cmd == nil {
		t.Fatal("the resumed tick started no round")
	}
	msg = runOpenedLogRound(t, cmd)
	m7, _ := mm.Update(msg)
	mm = m7.(*dashModel)
	if calls != 2 {
		t.Fatalf("the resumed tick did not fetch: calls = %d, want 2", calls)
	}
	if !strings.Contains(mm.View(), "line 2") {
		t.Errorf("the resumed pane does not show the events the gateway wrote while paused:\n%s", mm.View())
	}
}

// A stale reply from a closed or reopened view is discarded — and leaves the
// round the view is waiting for untouched, busy flag and all.
func TestDashGatewayStaleReplyLeavesTheInFlightRoundAlone(t *testing.T) {
	origProbe := probeGatewayStack
	probeGatewayStack = func(ctx context.Context) (string, error) {
		return "/cloud-vm-llm/lambda/gateway", nil
	}
	defer func() { probeGatewayStack = origProbe }()
	origFetch := fetchGatewayLogsFn
	fetchGatewayLogsFn = func(ctx context.Context, region, group string, limit int, start time.Time) (cloud.LogResult, error) {
		return cloud.LogResult{Events: []cloud.LogEvent{
			{Timestamp: time.Now(), Source: cloud.LogSourceGateway, Message: "fresh line", ID: "id-1"},
		}}, nil
	}
	defer func() { fetchGatewayLogsFn = origFetch }()

	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		cursor:  0,
		width:   80, height: 24,
	}
	// Open the screen: gen 1, and the open's own round is in flight.
	cmd := m.openGatewayDetail()
	if !m.detailLog.busy {
		t.Fatal("the open started no round")
	}
	// A stale reply from the previous open (gen 0) must not clear the flag
	// the round the view is waiting for owns.
	m2, _ := m.Update(dashGatewayLogMsg{gen: 0, events: []cloud.LogEvent{
		{Timestamp: time.Now(), Source: cloud.LogSourceGateway, Message: "stale line", ID: "stale"},
	}})
	mm := m2.(*dashModel)
	if !mm.detailLog.busy {
		t.Fatal("a stale reply cleared the in-flight round's busy flag")
	}
	if strings.Contains(mm.View(), "stale line") {
		t.Error("a stale reply folded its content into the pane")
	}
	// The reply of the round the view is waiting for clears the flag.
	msg := runOpenedLogRound(t, cmd)
	m3, _ := mm.Update(msg)
	mm = m3.(*dashModel)
	if mm.detailLog.busy {
		t.Fatal("the current reply did not clear the busy flag")
	}
	if !strings.Contains(mm.View(), "fresh line") {
		t.Errorf("the current reply did not fold into the pane:\n%s", mm.View())
	}
}

// The gateway's details screen shows the address and the reachability in its
// status section — the same facts the card shows.
func TestDashGatewayDetailStatusSection(t *testing.T) {
	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", up: true, at: time.Now(), cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		cursor:  0,
		width:   80, height: 24,
	}
	m.openGatewayDetail()
	view := m.View()
	if !strings.Contains(view, "address:  http://127.0.0.1:9999") {
		t.Errorf("status section omits the address:\n%s", view)
	}
	if !strings.Contains(view, "status:   up") {
		t.Errorf("status section omits the reachability:\n%s", view)
	}
}

// The wrap toggle turns wrapping off and on for the gateway's details screen.
func TestDashGatewayWrapToggle(t *testing.T) {
	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		cursor:  0,
		width:   80, height: 24,
	}
	m.openGatewayDetail()
	if m.detailLog.clip {
		t.Fatal("the log does not open wrapped")
	}
	m2, _ := m.Update(dashKey("w"))
	mm := m2.(*dashModel)
	if !mm.detailLog.clip {
		t.Fatal("w did not turn wrapping off")
	}
	if !strings.Contains(mm.View(), "wrap: off") {
		t.Errorf("header does not name the wrap state:\n%s", mm.View())
	}
	m3, _ := mm.Update(dashKey("w"))
	mm = m3.(*dashModel)
	if mm.detailLog.clip {
		t.Fatal("w did not turn wrapping back on")
	}
}

// A round that returns no events leaves the pane saying it is waiting.
func TestDashGatewayWaitingForTheLog(t *testing.T) {
	origProbe := probeGatewayStack
	probeGatewayStack = func(ctx context.Context) (string, error) {
		return "/cloud-vm-llm/lambda/gateway", nil
	}
	defer func() { probeGatewayStack = origProbe }()
	origFetch := fetchGatewayLogsFn
	fetchGatewayLogsFn = func(ctx context.Context, region, group string, limit int, start time.Time) (cloud.LogResult, error) {
		return cloud.LogResult{}, nil
	}
	defer func() { fetchGatewayLogsFn = origFetch }()

	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		cursor:  0,
		width:   80, height: 24,
	}
	cmd := m.openGatewayDetail()
	msg := runOpenedLogRound(t, cmd)
	m2, _ := m.Update(msg)
	mm := m2.(*dashModel)
	if !strings.Contains(mm.View(), "waiting for the log") {
		t.Errorf("pane does not say it is waiting:\n%s", mm.View())
	}
}

// A round whose read fails leaves the pane saying why — and never blanks the
// content that came before it.
func TestDashGatewayLogReadFailureKeepsContent(t *testing.T) {
	origProbe := probeGatewayStack
	probeGatewayStack = func(ctx context.Context) (string, error) {
		return "/cloud-vm-llm/lambda/gateway", nil
	}
	defer func() { probeGatewayStack = origProbe }()
	calls := 0
	origFetch := fetchGatewayLogsFn
	fetchGatewayLogsFn = func(ctx context.Context, region, group string, limit int, start time.Time) (cloud.LogResult, error) {
		calls++
		if calls == 1 {
			return cloud.LogResult{Events: []cloud.LogEvent{
				{Timestamp: time.Now(), Source: cloud.LogSourceGateway, Message: "gateway line one", ID: "a"},
			}}, nil
		}
		return cloud.LogResult{}, errors.New("the gateway's log group does not exist")
	}
	defer func() { fetchGatewayLogsFn = origFetch }()

	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		cursor:  0,
		width:   80, height: 24,
	}
	cmd := m.openGatewayDetail()
	msg := runOpenedLogRound(t, cmd)
	m2, _ := m.Update(msg)
	mm := m2.(*dashModel)
	// The next round fails; it must not blank the content that landed first.
	mm.detailLog.busy = false
	cmd2 := mm.startGatewayLogRound()
	msg2, ok := cmd2().(dashGatewayLogMsg)
	if !ok {
		t.Fatalf("second round answered %T, want dashGatewayLogMsg", msg2)
	}
	m3, _ := mm.Update(msg2)
	mm3 := m3.(*dashModel)
	view := mm3.View()
	if !strings.Contains(view, "gateway line one") {
		t.Errorf("the failed round blanked the content that came before it:\n%s", view)
	}
	if strings.Contains(view, "does not exist") {
		t.Errorf("a failed round with content already shown should not surface a new reason:\n%s", view)
	}
}

// A gateway that is not answering renders the card with its reason, not as up.
func TestDashGatewayCardNotAnswering(t *testing.T) {
	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", up: false, reason: "answered 503", at: time.Now(), cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		width:   80, height: 40,
	}
	view := m.View()
	if !strings.Contains(view, "not answering") || !strings.Contains(view, "answered 503") {
		t.Errorf("card does not show the reason it cannot be reached:\n%s", view)
	}
}

// A very short frame still draws the card and the screen: the log pane is
// floored at one row rather than collapsing the frame.
func TestDashGatewayShortFrame(t *testing.T) {
	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", up: true, at: time.Now(), cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		cursor:  0,
		width:   80, height: 5,
	}
	m.openGatewayDetail()
	view := m.View()
	if !strings.Contains(view, "gateway: gw") {
		t.Errorf("short frame does not draw the header:\n%s", view)
	}
	if !strings.Contains(view, "address:") {
		t.Errorf("short frame does not draw the status section:\n%s", view)
	}
}

// The probe reports the stack's log group, and refuses a function that names
// none — the same answers `gateway status` prints.
func TestProbeGatewayStack(t *testing.T) {
	origStack := stackInfoFn
	origFunc := functionInfoFn
	defer func() { stackInfoFn, functionInfoFn = origStack, origFunc }()

	stackInfoFn = func(ctx context.Context, cfg aws.Config, stack string) (cloud.StackInfo, error) {
		return cloud.StackInfo{Status: "CREATE_COMPLETE"}, nil
	}
	functionInfoFn = func(ctx context.Context, cfg aws.Config) (cloud.GatewayFunctionInfo, error) {
		return cloud.GatewayFunctionInfo{LogGroup: "/cloud-vm-llm/lambda/gateway"}, nil
	}
	group, err := probeGatewayStack(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if group != "/cloud-vm-llm/lambda/gateway" {
		t.Errorf("group = %q, want the function's own log group", group)
	}

	functionInfoFn = func(ctx context.Context, cfg aws.Config) (cloud.GatewayFunctionInfo, error) {
		return cloud.GatewayFunctionInfo{}, nil
	}
	if _, err := probeGatewayStack(context.Background()); err == nil {
		t.Fatal("a function that names no log group should be an error")
	}

	stackInfoFn = func(ctx context.Context, cfg aws.Config, stack string) (cloud.StackInfo, error) {
		return cloud.StackInfo{}, errors.New("stack is not deployed")
	}
	if _, err := probeGatewayStack(context.Background()); err == nil {
		t.Fatal("a stack that is not deployed should be an error")
	}
}

// The lambda lifecycle lines are hidden by default: the pane shows the
// gateway's own output, and the footer names the toggle and its state.
func TestDashGatewayLifecycleEventsHiddenByDefault(t *testing.T) {
	origProbe := probeGatewayStack
	probeGatewayStack = func(ctx context.Context) (string, error) {
		return "/cloud-vm-llm/lambda/gateway", nil
	}
	defer func() { probeGatewayStack = origProbe }()
	origFetch := fetchGatewayLogsFn
	fetchGatewayLogsFn = func(ctx context.Context, region, group string, limit int, start time.Time) (cloud.LogResult, error) {
		return cloud.LogResult{Events: []cloud.LogEvent{
			{Timestamp: time.Now(), Source: cloud.LogSourceGateway, Message: "INIT_START Runtime Version: provided:al2.v143 Runtime Version ARN: arn:aws:lambda:us-east-1::runtime:abc", ID: "1"},
			{Timestamp: time.Now().Add(time.Millisecond), Source: cloud.LogSourceGateway, Message: "START RequestId: abc Version: $LATEST", ID: "2"},
			{Timestamp: time.Now().Add(time.Millisecond), Source: cloud.LogSourceGateway, Message: "gateway serving request", ID: "3"},
			{Timestamp: time.Now().Add(time.Millisecond), Source: cloud.LogSourceGateway, Message: "REPORT RequestId: abc\tDuration: 1.46 ms\tMemory Size: 512 MB", ID: "4"},
		}}, nil
	}
	defer func() { fetchGatewayLogsFn = origFetch }()

	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		cursor:  0,
		width:   80, height: 24,
	}
	cmd := m.openGatewayDetail()
	msg := runOpenedLogRound(t, cmd)
	m2, _ := m.Update(msg)
	mm := m2.(*dashModel)
	view := mm.View()
	if !strings.Contains(view, "gateway serving request") {
		t.Errorf("the pane does not show the gateway's own line:\n%s", view)
	}
	if strings.Contains(view, "START RequestId") || strings.Contains(view, "REPORT RequestId") || strings.Contains(view, "INIT_START") {
		t.Errorf("the lifecycle lines are shown by default:\n%s", view)
	}
	if !strings.Contains(view, "e events off") {
		t.Errorf("the footer does not name the events toggle:\n%s", view)
	}
}

// Pressing e shows the lifecycle lines — the ones already fetched — and the
// footer names the state; pressing it again hides them. The toggle resets
// on every open.
func TestDashGatewayLifecycleEventsToggle(t *testing.T) {
	origProbe := probeGatewayStack
	probeGatewayStack = func(ctx context.Context) (string, error) {
		return "/cloud-vm-llm/lambda/gateway", nil
	}
	defer func() { probeGatewayStack = origProbe }()
	origFetch := fetchGatewayLogsFn
	fetchGatewayLogsFn = func(ctx context.Context, region, group string, limit int, start time.Time) (cloud.LogResult, error) {
		return cloud.LogResult{Events: []cloud.LogEvent{
			{Timestamp: time.Now(), Source: cloud.LogSourceGateway, Message: "START RequestId: abc Version: $LATEST", ID: "1"},
			{Timestamp: time.Now().Add(time.Millisecond), Source: cloud.LogSourceGateway, Message: "gateway serving request", ID: "2"},
			{Timestamp: time.Now().Add(time.Millisecond), Source: cloud.LogSourceGateway, Message: "END RequestId: abc", ID: "3"},
		}}, nil
	}
	defer func() { fetchGatewayLogsFn = origFetch }()

	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		cursor:  0,
		width:   80, height: 24,
	}
	cmd := m.openGatewayDetail()
	msg := runOpenedLogRound(t, cmd)
	m2, _ := m.Update(msg)
	mm := m2.(*dashModel)
	// Show the lifecycle lines.
	m3, _ := mm.Update(dashKey("e"))
	mm = m3.(*dashModel)
	view := mm.View()
	if !strings.Contains(view, "START RequestId") || !strings.Contains(view, "END RequestId") {
		t.Errorf("e did not show the lifecycle lines:\n%s", view)
	}
	if !strings.Contains(view, "e events on") {
		t.Errorf("the footer does not name the toggled state:\n%s", view)
	}
	// Hide them again.
	m4, _ := mm.Update(dashKey("e"))
	mm = m4.(*dashModel)
	view = mm.View()
	if strings.Contains(view, "START RequestId") {
		t.Errorf("e did not hide the lifecycle lines:\n%s", view)
	}
	if !strings.Contains(view, "e events off") {
		t.Errorf("the footer does not name the hidden state:\n%s", view)
	}
	// A fresh open hides them again — the toggle resets like the wrap state.
	mm.detail = false
	cmd = mm.openGatewayDetail()
	msg = runOpenedLogRound(t, cmd)
	m5, _ := mm.Update(msg)
	mm = m5.(*dashModel)
	if strings.Contains(mm.View(), "START RequestId") {
		t.Errorf("a fresh open did not hide the lifecycle lines:\n%s", mm.View())
	}
}

// The hidden lifecycle lines must not evict the gateway's own output: the
// retention window is worked out per stream, so the gateway's lines
// accumulate while the events are hidden even when the runtime writes far
// more lifecycle lines than the pane can hold — and the toggle still reveals
// the lifecycle lines the unfiltered buffer holds.
func TestDashGatewayHiddenEventsDoNotEvictGatewayLines(t *testing.T) {
	origProbe := probeGatewayStack
	probeGatewayStack = func(ctx context.Context) (string, error) {
		return "/cloud-vm-llm/lambda/gateway", nil
	}
	defer func() { probeGatewayStack = origProbe }()
	calls := 0
	origFetch := fetchGatewayLogsFn
	fetchGatewayLogsFn = func(ctx context.Context, region, group string, limit int, start time.Time) (cloud.LogResult, error) {
		calls++
		return cloud.LogResult{Events: []cloud.LogEvent{
			{Timestamp: time.Now(), Source: cloud.LogSourceGateway, Message: fmt.Sprintf("gateway line %d", calls), ID: fmt.Sprintf("app-%d", calls)},
			{Timestamp: time.Now(), Source: cloud.LogSourceGateway, Message: fmt.Sprintf("START RequestId: req-%d", calls), ID: fmt.Sprintf("start-%d", calls)},
			{Timestamp: time.Now(), Source: cloud.LogSourceGateway, Message: fmt.Sprintf("END RequestId: req-%d", calls), ID: fmt.Sprintf("end-%d", calls)},
			{Timestamp: time.Now(), Source: cloud.LogSourceGateway, Message: fmt.Sprintf("REPORT RequestId: req-%d\tDuration: 1 ms", calls), ID: fmt.Sprintf("report-%d", calls)},
		}}, nil
	}
	defer func() { fetchGatewayLogsFn = origFetch }()

	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		cursor:  0,
		width:   80, height: 10, // avail = 10 - 5 - 3 = 2: less than a round's lifecycle lines
	}
	cmd := m.openGatewayDetail()
	msg := runOpenedLogRound(t, cmd)
	m2, _ := m.Update(msg)
	mm := m2.(*dashModel)
	// The first round: three lifecycle lines against a two-line pane. The
	// gateway's own line must survive the round it arrived in.
	view := mm.View()
	if !strings.Contains(view, "gateway line 1") {
		t.Errorf("the hidden lifecycle lines evicted the gateway's own line:\n%s", view)
	}
	// A second round: the gateway's lines accumulate — the hidden lines do
	// not evict them, and both the pane can hold are shown.
	mm.detailLog.busy = false
	cmd2 := mm.startGatewayLogRound()
	msg2, ok := cmd2().(dashGatewayLogMsg)
	if !ok {
		t.Fatalf("second round answered %T, want dashGatewayLogMsg", msg2)
	}
	m3, _ := mm.Update(msg2)
	mm = m3.(*dashModel)
	view = mm.View()
	if !strings.Contains(view, "gateway line 1") || !strings.Contains(view, "gateway line 2") {
		t.Errorf("the gateway's lines did not accumulate while the events were hidden:\n%s", view)
	}
	// The toggle still reveals the lifecycle lines the unfiltered buffer
	// holds — the last two of the stream, which are the second round's
	// END and REPORT.
	m4, _ := mm.Update(dashKey("e"))
	mm = m4.(*dashModel)
	view = mm.View()
	if !strings.Contains(view, "END RequestId: req-2") || !strings.Contains(view, "REPORT RequestId: req-2") {
		t.Errorf("e did not show the lifecycle lines the buffer holds:\n%s", view)
	}
}

// A round whose every event is a lambda lifecycle line leaves the pane saying
// it is waiting — the gateway's own output has not arrived, even though the
// log itself is: the pane reads the filtered stream, and the waiting line
// stands in for the empty one rather than the pane blanking out.
func TestDashGatewayLifecycleOnlyRoundSaysWaiting(t *testing.T) {
	origProbe := probeGatewayStack
	probeGatewayStack = func(ctx context.Context) (string, error) {
		return "/cloud-vm-llm/lambda/gateway", nil
	}
	defer func() { probeGatewayStack = origProbe }()
	origFetch := fetchGatewayLogsFn
	fetchGatewayLogsFn = func(ctx context.Context, region, group string, limit int, start time.Time) (cloud.LogResult, error) {
		return cloud.LogResult{Events: []cloud.LogEvent{
			{Timestamp: time.Now(), Source: cloud.LogSourceGateway, Message: "START RequestId: abc Version: $LATEST", ID: "1"},
			{Timestamp: time.Now().Add(time.Millisecond), Source: cloud.LogSourceGateway, Message: "REPORT RequestId: abc\tDuration: 1.46 ms\tMemory Size: 512 MB", ID: "2"},
		}}, nil
	}
	defer func() { fetchGatewayLogsFn = origFetch }()

	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		cursor:  0,
		width:   80, height: 24,
	}
	cmd := m.openGatewayDetail()
	msg := runOpenedLogRound(t, cmd)
	m2, _ := m.Update(msg)
	mm := m2.(*dashModel)
	if !mm.gw.cloudDeployed {
		t.Fatal("the round did not fold: the probe's answer is missing")
	}
	if mm.gw.shownLog != "" {
		t.Errorf("a lifecycle-only round folded into the filtered stream: %q", mm.gw.shownLog)
	}
	view := mm.View()
	if !strings.Contains(view, "waiting for the log") {
		t.Errorf("the pane does not say it is waiting:\n%s", view)
	}
	if strings.Contains(view, "START RequestId") || strings.Contains(view, "REPORT RequestId") {
		t.Errorf("the lifecycle lines are shown despite the toggle being off:\n%s", view)
	}
}

// The filter keeps an app line that happens to start with a lifecycle word:
// each family is told apart from one by the fields the runtime writes with it —
// the request's id on the per-invocation lines, the measured field on the
// environment lines. The crash and timeout lines are not lifecycle lines and
// stay visible — they are the only signal that the function died.
func TestLambdaLifecycleLine(t *testing.T) {
	cases := []struct {
		line string
		want bool
	}{
		{"START RequestId: abc Version: $LATEST", true},
		{"END RequestId: abc", true},
		{"REPORT RequestId: abc\tDuration: 1.46 ms\tMemory Size: 512 MB", true},
		{"INIT_START Runtime Version: provided:al2.v143 Runtime Version ARN: arn:aws:lambda:us-east-1::runtime:abc", true},
		{"INIT_RUNTIME_DONE Status: success", true},
		{"INIT_REPORT Init Duration: 8.77 ms Phase: init Status: error Error Type: Runtime.ExitError", true},
		{"RESTORE_START Runtime Version: provided:al2023.v2 Runtime Version ARN: arn:aws:lambda:us-east-1::runtime:def", true},
		{"RESTORE_RUNTIME_DONE Status: success", true},
		{"RESTORE_REPORT Restore Duration: 1236.04 ms Status: timeout", true},
		{"START processing the request", false},
		{"INIT_START processing the request", false},
		{"RequestId: abc Error: Runtime exited without providing a reason", false},
		{"gateway serving request", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := lambdaLifecycleLine(tc.line); got != tc.want {
			t.Errorf("lambdaLifecycleLine(%q) = %v, want %v", tc.line, got, tc.want)
		}
	}
}

// The gateway's pane trims to the rows the pane can hold — the same bound
// the node pane applies — so a long session never grows an unbounded buffer.
// Both buffers carry the lines here: every line is the gateway's own, so
// the card's filtered stream is the pane's stream.
func TestDashGatewayLogTrimsToPane(t *testing.T) {
	lines := "l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10\n"
	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", cursor: cloud.NewFollowCursor(cloud.FollowOverlap), shownLog: lines},
		cursor:  0,
		width:   80, height: 10, // avail = 10 - 5 - 3 = 2
		detail:    true,
		detailLog: detailLogPane{content: lines},
	}
	view := m.View()
	if strings.Contains(view, "l1\n") || strings.Contains(view, "l2\n") || strings.Contains(view, "l8\n") {
		t.Errorf("view shows log lines older than the pane can hold:\n%s", view)
	}
	for _, line := range []string{"l9", "l10"} {
		if !strings.Contains(view, line) {
			t.Errorf("view is missing the most recent log line %q:\n%s", line, view)
		}
	}
}

// The card's round reads the health and the topology together and folds the
// node count into the card: the tile and the details screen both show it.
func TestDashGatewayNodeCount(t *testing.T) {
	origProbe := fetchGatewayTopology
	t.Cleanup(func() { fetchGatewayTopology = origProbe })
	fetchGatewayTopology = func(_ context.Context, _, _ string) ([]string, error) {
		return []string{"alpha-node", "beta-node", "gamma-node"}, nil
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()
	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: up.URL, token: "secret-token", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		width:   80, height: 40,
	}
	cmd := m.startGatewayProbeRound()
	if cmd == nil {
		t.Fatal("no probe round to run")
	}
	msg, ok := cmd().(dashGatewayProbeMsg)
	if !ok {
		t.Fatalf("probe round answered %T, want dashGatewayProbeMsg", msg)
	}
	if msg.nodes != 3 {
		t.Errorf("nodes = %d, want 3", msg.nodes)
	}
	if msg.nodeNote != "" {
		t.Errorf("nodeNote = %q, want empty", msg.nodeNote)
	}
	m2, _ := m.Update(msg)
	mm := m2.(*dashModel)
	if mm.gw.nodeCount != 3 {
		t.Errorf("card nodeCount = %d, want 3", mm.gw.nodeCount)
	}
	mm.width, mm.height = 80, 24
	if view := mm.View(); !strings.Contains(view, "nodes: 3") {
		t.Errorf("tile does not show the node count:\n%s", view)
	}
	mm.openGatewayDetail()
	if view := mm.View(); !strings.Contains(view, "nodes:    3") {
		t.Errorf("details screen does not show the node count:\n%s", view)
	}
}

// A topology that cannot be read leaves the count unavailable — the card shows
// the reachability and the reason, and the view keeps running.
func TestDashGatewayNodeCountUnavailable(t *testing.T) {
	origProbe := fetchGatewayTopology
	t.Cleanup(func() { fetchGatewayTopology = origProbe })
	fetchGatewayTopology = func(_ context.Context, url, _ string) ([]string, error) {
		return nil, fmt.Errorf("the gateway %s answered 502", url)
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()
	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: up.URL, token: "secret-token", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		width:   80, height: 40,
	}
	cmd := m.startGatewayProbeRound()
	msg := cmd().(dashGatewayProbeMsg)
	if msg.nodes != 0 {
		t.Errorf("nodes = %d, want 0 for a failed topology read", msg.nodes)
	}
	if msg.nodeNote == "" {
		t.Error("the message carries no reason for the unavailable count")
	}
	m2, _ := m.Update(msg)
	mm := m2.(*dashModel)
	if !mm.gw.up {
		t.Error("the reachability answer was lost: a healthy gateway read not-up")
	}
	if mm.gw.nodeNote == "" {
		t.Error("the card carries no reason for the unavailable count")
	}
	if mm.gw.nodeCount != 0 {
		t.Errorf("nodeCount = %d, want 0", mm.gw.nodeCount)
	}
	mm.width, mm.height = 80, 24
	if view := mm.View(); !strings.Contains(view, "nodes: unavailable") {
		t.Errorf("tile does not show the count as unavailable:\n%s", view)
	}
}

// The card refreshes on the cloud-node cadence, not on the board's tick: a
// card inside its deadline is not started, and a card past its deadline is.
func TestDashGatewayCadence(t *testing.T) {
	m := &dashModel{
		entries: []dashEntry{{name: "a", kind: fleet.KindDaemon, node: newFakeDashNode("stopped")}},
		results: []fleet.NodeResult{{Name: "a"}},
		actions: make([]dashAction, 1),
		gw:      &dashGateway{name: "gw", url: "http://127.0.0.1:9999", token: "tok", cursor: cloud.NewFollowCursor(cloud.FollowOverlap)},
		width:   80, height: 24,
	}
	// A cold card is due: the first round starts and spends the deadline.
	if cmd := m.startGatewayProbeRound(); cmd == nil {
		t.Fatal("a cold card did not start a probe round")
	}
	// Inside the deadline, the card is not started — even with the busy flag
	// cleared, the deadline is what gates the round.
	m.gwHealthBusy = false
	if cmd := m.startGatewayProbeRound(); cmd != nil {
		t.Error("the card started a round inside its deadline")
	}
	// Past the deadline, the card is due again.
	m.gwNextReadAt = time.Now().Add(-time.Second)
	if cmd := m.startGatewayProbeRound(); cmd == nil {
		t.Error("a card past its deadline did not start a probe round")
	}
}
