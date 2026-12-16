// The gateway card: the board's account of the fleet file's gateway section.
// The gateway is not a node — it has no engine, no control API, and no start,
// stop or keep — so it is carried alongside the node entries and drawn first,
// ahead of them, as a card of its own, read-only, with a details screen of
// its own.
// The card shows the address and the health of the gateway, polled from its
// own /health; the details screen shows the same facts and, for a
// cloud-deployed gateway, streams the function's own log group.

package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/fleet"
)

// gatewayHealthTimeout bounds one health poll: the card refreshes on the
// board's tick, and a wedged gateway must not hold the board.
const gatewayHealthTimeout = 5 * time.Second

// dashGateway is the board's account of the gateway section: the address and
// token, the health poll's answer, and the details screen's log-follow state.
// A card with no poll landed yet carries the zero value's facts: the address
// and a "waiting for first refresh" status.
type dashGateway struct {
	name  string // the label: the section's own name, else the address's host
	url   string
	token string // resolved from the fleet file, held in memory only

	// the health poll's answer: up, the reason it is not answering, and the
	// instant the poll landed. A zero At means the poll has not landed yet.
	// healthSkip is set when the token never resolved: the card carries the
	// reason, the poll never starts, and the card shows it as the answer.
	up         bool
	reason     string
	at         time.Time
	healthSkip bool

	// the topology read's answer: the count of nodes the gateway fronts and
	// the reason the count is unavailable. The count is read from the
	// gateway's /v1/fleet in the same round as the health poll, so it lands
	// and waits together with the reachability.
	nodeCount int
	nodeNote  string

	// the details screen's state: the probe of the deployed stack, the log
	// group, the reason the log cannot be streamed, and the toggle for the
	// lambda lifecycle lines. All of it resets on every open, except the
	// follow cursor, which the log rounds resume through.
	logFresh      bool // a fresh open — the next round starts the cursor over
	cursor        *cloud.FollowCursor
	probeDone     bool   // the probe has answered, one way or the other
	cloudDeployed bool   // the stack is deployed and the group is known
	logGroup      string // the function's log group, when cloud-deployed
	note          string // the reason the log cannot be streamed
	showEvents    bool   // whether the lambda lifecycle lines are shown; e toggles it

	// shownLog is the pane's content with the lambda lifecycle lines already
	// dropped, trimmed to the pane's capacity like the pane's own content.
	// The pane's content keeps the unfiltered stream for the events toggle;
	// this keeps the gateway's own output from being evicted by the hidden
	// lines the toggle suppresses — a round's lifecycle lines must not eat
	// the retention window the visible lines are measured against. Resets on
	// every open, like the rest of the details state.
	shownLog string
}

// gatewayCardFor builds the card from the resolved fleet file's gateway
// section, or nil when the file names none. The token is resolved once here,
// so a health poll never re-reads the .env — and never holds a value in the
// view's output. A token variable that is set nowhere is a standing reason on
// the card — the way a broken node is drawn — not a board-open failure: the
// card shows the reason, the health poll never starts, and the view keeps
// running.
func gatewayCardFor(cfg *fleet.Config) *dashGateway {
	gw, ok := cfg.GatewaySection()
	if !ok {
		return nil
	}
	card := &dashGateway{
		name:   gw.Label(),
		url:    strings.TrimSuffix(gw.URL, "/"),
		cursor: cloud.NewFollowCursor(cloud.FollowOverlap),
	}
	token, err := cfg.GatewayToken(gw.TokenEnv)
	if err != nil {
		card.reason = err.Error()
		card.at = time.Now()
		card.healthSkip = true
		return card
	}
	card.token = token
	return card
}

// dashGatewayProbeMsg is one completed probe of the gateway: the health
// poll's answer and the topology read's count, folded into a single round at
// the cloud-node cadence.
type dashGatewayProbeMsg struct {
	up       bool
	reason   string
	nodes    int
	nodeNote string
	at       time.Time
}

// fetchGatewayHealth is the seam the health round uses: one GET /health against
// the gateway's address with its bearer token. It is a variable so tests can
// substitute it. Up and a reason are returned together: an up gateway carries
// an empty reason, a failure carries the reason it cannot be reached.
var fetchGatewayHealth = func(ctx context.Context, url, token string) (bool, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(url, "/")+"/health", nil)
	if err != nil {
		return false, err.Error()
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: gatewayHealthTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return false, err.Error()
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode == http.StatusOK {
		return true, ""
	}
	return false, fmt.Sprintf("answered %s", resp.Status)
}

// startGatewayProbeRound starts the card's round — the health poll and the
// topology read together — when the card is due. It is never started over a
// round still in flight, never started for a board with no gateway, and never
// started before the card's deadline: the card refreshes on the same cadence
// as the control plane calls behind the node cards, not on the board's tick.
// Starting the round spends the deadline, the way a node's does.
func (m *dashModel) startGatewayProbeRound() tea.Cmd {
	if m.gw == nil || m.gwHealthBusy || m.gw.healthSkip {
		return nil
	}
	now := time.Now()
	if now.Before(m.gwNextReadAt) {
		return nil
	}
	m.gwHealthBusy = true
	m.gwNextReadAt = now.Add(dashboardCloudRefreshInterval)
	url, token := m.gw.url, m.gw.token
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), dashboardCloudRefreshInterval)
		defer cancel()
		up, reason := fetchGatewayHealth(ctx, url, token)
		msg := dashGatewayProbeMsg{up: up, reason: reason, at: time.Now()}
		names, err := fetchGatewayTopology(ctx, url, token)
		if err != nil {
			msg.nodeNote = err.Error()
		} else {
			msg.nodes = len(names)
		}
		return msg
	}
}

// dashGatewayLogMsg is one completed log round of the gateway's details screen.
// gen ties it to the open it was started from: a reply from a view since
// closed, or reopened, carries the old generation and is discarded.
type dashGatewayLogMsg struct {
	gen      int
	probeErr error  // the stack probe failed: the gateway is not cloud-deployed
	group    string // the function's log group, when the probe answered
	err      error  // the log read failed
	events   []cloud.LogEvent
}

// probeGatewayStack is the seam the first round of a details screen uses to
// find the deployed gateway's log group — the same read `gateway status`
// performs: the stack, then the function's own config, which names the group.
// It is a variable so tests can substitute it. A stack that is not deployed is
// the ordinary answer for a foreground gateway, and it is reported as such.
var probeGatewayStack = func(ctx context.Context) (string, error) {
	region := resolveRegion("")
	cfgAWS, err := cloud.LoadAWSConfig(ctx, region)
	if err != nil {
		return "", err
	}
	if _, err := stackInfoFn(ctx, cfgAWS, gatewayStackName); err != nil {
		return "", err
	}
	info, err := functionInfoFn(ctx, cfgAWS)
	if err != nil {
		return "", err
	}
	if info.LogGroup == "" {
		return "", fmt.Errorf("the gateway function names no log group")
	}
	return info.LogGroup, nil
}

// fetchGatewayLogsFn is the seam the log rounds use — the gateway's own log
// group, read through the same CloudWatch reader the engine and boot logs use.
var fetchGatewayLogsFn = cloud.FetchGatewayLogs

// startGatewayLogRound polls the gateway's log group through the same follow
// discipline the cloud node's own log follow uses: a fresh open re-reads the
// tail (the cursor resets), and every later poll resumes from the overlap
// behind the newest event. It never starts a second round over one still in
// flight, and it never probes the stack twice for one open.
func (m *dashModel) startGatewayLogRound() tea.Cmd {
	if m.gw == nil || m.detailLog.busy {
		return nil
	}
	g := m.gw
	m.detailLog.busy = true
	gen := m.detailLog.gen
	fresh := g.logFresh
	g.logFresh = false
	cursor := g.cursor
	doProbe := !g.probeDone
	group := g.logGroup
	return func() tea.Msg {
		if fresh {
			cursor.Reset()
		}
		if doProbe {
			g, err := probeGatewayStack(context.Background())
			if err != nil {
				return dashGatewayLogMsg{gen: gen, probeErr: err}
			}
			group = g
		}
		start := cursor.Start()
		res, err := fetchGatewayLogsFn(context.Background(), resolveRegion(""), group, cloud.GatewayLogTail, start)
		if err != nil {
			return dashGatewayLogMsg{gen: gen, group: group, err: err}
		}
		return dashGatewayLogMsg{gen: gen, group: group, events: cursor.Advance(res.Events)}
	}
}

// openGatewayDetail opens the gateway card's details screen and starts its log
// follow — the same shape the node detail view has, with the gateway's own
// state machine beside it. The cursor does not move, so the card in view is
// always the gateway.
func (m *dashModel) openGatewayDetail() tea.Cmd {
	g := m.gw
	m.detail = true
	m.detailLog.reset()
	g.logFresh = true
	g.probeDone = false
	g.cloudDeployed = false
	g.logGroup = ""
	g.note = ""
	g.showEvents = false
	g.shownLog = ""
	return tea.Batch(detailLogTickCmd(), m.startGatewayLogRound())
}

// updateGatewayDetailKey answers the keys the gateway's details screen reads:
// escape to close, f to pause or resume the log follow, w to turn wrapping
// on and off, and e to show or hide the lambda START/END/REPORT lifecycle
// lines. The start, stop, keep and abort keys drive nothing — the card
// offers no actions — and the quit key is the grid's only.
func (m *dashModel) updateGatewayDetailKey(msg tea.KeyMsg) tea.Cmd {
	g := m.gw
	switch msg.String() {
	case "esc":
		m.detail = false
	case "f":
		m.detailLog.follow = !m.detailLog.follow
	case "w":
		m.detailLog.clip = !m.detailLog.clip
	case "e":
		g.showEvents = !g.showEvents
	}
	return nil
}

// applyGatewayLog folds one completed log round into the screen: new content
// is appended and trimmed to what the pane can show, so a long session never
// grows an unbounded buffer, and a failed round leaves prior content in place
// rather than blanking it. The content is folded into two buffers in the one
// pass: the pane's unfiltered stream, which the events toggle reads, and the
// card's own stream with the lambda lifecycle lines dropped, which the pane
// shows while the toggle is off — each trimmed to the pane's capacity, so
// the hidden lines never eat the retention window the visible lines are
// measured against. The note explains an empty pane — waiting for the log,
// the probe that found no cloud gateway, or why the read failed.
func (m *dashModel) applyGatewayLog(msg dashGatewayLogMsg) {
	g := m.gw
	g.probeDone = true
	if msg.probeErr != nil {
		g.cloudDeployed = false
		g.logGroup = ""
		g.note = msg.probeErr.Error()
		if m.detailLog.content == "" {
			m.detailLog.note = g.note
		}
		return
	}
	g.cloudDeployed = true
	g.logGroup = msg.group
	g.note = ""
	if msg.err != nil {
		if m.detailLog.content == "" {
			m.detailLog.note = msg.err.Error()
		}
		return
	}
	if len(msg.events) == 0 {
		if m.detailLog.content == "" {
			m.detailLog.note = "waiting for the log…"
		}
		return
	}
	var all, own strings.Builder
	for _, e := range msg.events {
		all.WriteString(e.Message)
		all.WriteByte('\n')
		if !lambdaLifecycleLine(e.Message) {
			own.WriteString(e.Message)
			own.WriteByte('\n')
		}
	}
	capacity := m.gatewayLogCapacity()
	m.detailLog.add(all.String(), capacity)
	g.shownLog = lastLines(g.shownLog+own.String(), capacity)
	m.detailLog.note = ""
}

// gatewayLogCapacity is how many lines of log the pane has room for, given
// the status section's current height — the same bound applied when trimming
// the accumulated content, so the buffer never holds more than the view can
// ever show.
func (m *dashModel) gatewayLogCapacity() int {
	_, avail := m.detailSectionHeights(len(m.gatewayStatusLines()))
	return avail
}

// lambdaLifecycleLine reports whether a log line is a Lambda lifecycle line —
// the START, END and REPORT lines the runtime writes for each invocation, or
// the INIT_START, INIT_RUNTIME_DONE, INIT_REPORT, RESTORE_START,
// RESTORE_RUNTIME_DONE and RESTORE_REPORT lines it writes when an execution
// environment initialises or restores — noise for a gateway whose pane is
// meant for the gateway's own output. Each family is told apart from an app
// line that happens to start with one of its words by the fields the runtime
// writes with it: the per-invocation lines carry the request's id, the
// environment lines name what they measured — the runtime version, a duration
// or a status.
func lambdaLifecycleLine(line string) bool {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return false
	}
	switch fields[0] {
	case "START", "END", "REPORT":
		// The per-invocation lines carry the request's id.
		return strings.Contains(line, "RequestId")
	case "INIT_START", "INIT_RUNTIME_DONE", "INIT_REPORT",
		"RESTORE_START", "RESTORE_RUNTIME_DONE", "RESTORE_REPORT":
		// The environment lines carry no request id; the runtime names what
		// it measured instead.
		return strings.Contains(line, "Runtime Version") ||
			strings.Contains(line, "Duration:") ||
			strings.Contains(line, "Status:")
	}
	return false
}

// gatewayStatusLines is the status section: the gateway's address, its
// reachability and the node count, the same facts the card shows.
func (m *dashModel) gatewayStatusLines() []string {
	g := m.gw
	return []string{
		"address:  " + g.url,
		"status:   " + gatewayStatusLine(g),
		"nodes:    " + gatewayNodesLine(g),
	}
}

// gatewayStatusLine is the card's and the details screen's reachability line:
// up, or the reason it cannot be reached, or the waiting line before the
// first poll lands.
func gatewayStatusLine(g *dashGateway) string {
	if g.at.IsZero() {
		return "waiting for first refresh…"
	}
	if g.up {
		return "up"
	}
	return "not answering — " + g.reason
}

// gatewayNodesLine is the card's and the details screen's node-count line:
// the count of nodes the gateway fronts, the reason the count is unavailable,
// or the waiting line before the first round lands.
func gatewayNodesLine(g *dashGateway) string {
	if g.healthSkip {
		return "unavailable"
	}
	if g.at.IsZero() {
		return "waiting for first refresh…"
	}
	if g.nodeNote != "" {
		return "unavailable — " + g.nodeNote
	}
	return fmt.Sprintf("%d", g.nodeCount)
}

// gatewayDetailView draws the full-screen frame: header, the gateway's status
// unclipped to terminal width, a divider, the tailed log filling the
// remaining rows — wrapped, by default, the way a terminal wraps its own
// output — a divider, and the footer naming the view's keys.
func (m dashModel) gatewayDetailView() string {
	g := m.gw
	metrics := m.gatewayStatusLines()

	detail := m.fleetPath
	// The log state is shown only for a gateway whose stack was probed and
	// found: for the foreground gateways that are the common case, the pane
	// carries the streaming limit instead, and the state would say nothing.
	// While the probe is still in flight the state is unknowable, so it is
	// omitted rather than shown wrong.
	if g.probeDone {
		logState := "following"
		if !g.cloudDeployed {
			logState = "unavailable"
		} else if !m.detailLog.follow {
			logState = "paused"
		}
		detail += "   log: " + logState
	}
	// Wrapping is a rendering fact, not a polling one: it holds the pane
	// together for a static pane as much as a live tail.
	wrapState := "on"
	if m.detailLog.clip {
		wrapState = "off"
	}
	detail += "   wrap: " + wrapState
	logLines := m.detailLog.lines()
	// For a gateway whose stack is not deployed, the pane says so in place of
	// the log — the limit line the spec requires, plus the probe's reason.
	if g.probeDone && !g.cloudDeployed {
		logLines = []string{"log streaming is only available for cloud-deployed gateways"}
		if g.note != "" {
			logLines = append(logLines, g.note)
		}
	} else if !g.showEvents {
		// The lambda lifecycle lines are noise for a gateway whose pane is
		// meant for the gateway's own output — hidden by default, toggled
		// with e. The pane then reads the card's own stream: the lifecycle
		// lines were dropped as the round was folded in, so the hidden
		// lines never evict the visible ones from the retention window.
		// The unfiltered buffer still holds them, so showing them again
		// shows the lines already fetched.
		logLines = detailLogLines(g.shownLog, m.detailLog.note)
	}
	return m.detailFrame("fleet dashboard  ·  gateway: "+g.name, detail, metrics, logLines, m.gatewayDetailKeys(), m.detailLog.clip)
}

// gatewayDetailKeys is the gateway details screen's key help: the keys the
// screen answers to, and none of the node keys — the card offers no actions.
// The events key names its state, the way the wrap state is named in the
// title bar — the events toggle is the screen's own addition, so the hint
// carries it rather than the header, which the log and wrap states already
// fill.
func (m dashModel) gatewayDetailKeys() string {
	events := "off"
	if m.gw.showEvents {
		events = "on"
	}
	return strings.Join([]string{"esc back", "f follow", "w wrap", "e events " + events}, dashHintGap)
}
