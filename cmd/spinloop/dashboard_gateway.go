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

	// the details screen's state: the log follow, the probe of the deployed
	// stack, and the rendered content. All of it resets on every open.
	logGen        int    // bumped on every open, so a reply from a closed view is discarded
	logBusy       bool   // a log round is in flight
	logFollow     bool   // whether the tick is allowed to start a round; f toggles it
	logClip       bool   // whether long log lines are cut; w toggles it
	logContent    string // the tailed lines, trimmed to what the pane can show
	logNote       string // why the pane has no content
	logFresh      bool   // a fresh open — the next round starts the cursor over
	cursor        *cloud.FollowCursor
	probeDone     bool   // the probe has answered, one way or the other
	cloudDeployed bool   // the stack is deployed and the group is known
	logGroup      string // the function's log group, when cloud-deployed
	note          string // the reason the log cannot be streamed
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

// dashGatewayHealthMsg is one completed health poll of the gateway.
type dashGatewayHealthMsg struct {
	up     bool
	reason string
	at     time.Time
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

// startGatewayHealthRound starts the health poll for the card. It is never
// started over a round still in flight, and it is never started for a board
// with no gateway.
func (m *dashModel) startGatewayHealthRound() tea.Cmd {
	if m.gw == nil || m.gwHealthBusy || m.gw.healthSkip {
		return nil
	}
	m.gwHealthBusy = true
	url, token := m.gw.url, m.gw.token
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), gatewayHealthTimeout)
		defer cancel()
		up, reason := fetchGatewayHealth(ctx, url, token)
		return dashGatewayHealthMsg{up: up, reason: reason, at: time.Now()}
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
// find the deployed gateway's log group — the same read `gateway show`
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
	if m.gw == nil || m.gw.logBusy {
		return nil
	}
	g := m.gw
	g.logBusy = true
	gen := g.logGen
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
	g.logGen++
	g.logBusy = false
	g.logFollow = true
	g.logClip = false
	g.logContent = ""
	g.logNote = ""
	g.logFresh = true
	g.probeDone = false
	g.cloudDeployed = false
	g.logGroup = ""
	g.note = ""
	m.detail = true
	return tea.Batch(detailLogTickCmd(), m.startGatewayLogRound())
}

// updateGatewayDetailKey answers the keys the gateway's details screen reads:
// escape to close, f to pause or resume the log follow, w to turn wrapping
// on and off. The start, stop, keep and abort keys drive nothing — the card
// offers no actions — and the quit key is the grid's only.
func (m *dashModel) updateGatewayDetailKey(msg tea.KeyMsg) tea.Cmd {
	g := m.gw
	switch msg.String() {
	case "esc":
		m.detail = false
	case "f":
		g.logFollow = !g.logFollow
	case "w":
		g.logClip = !g.logClip
	}
	return nil
}

// applyGatewayLog folds one completed log round into the screen: new content
// is appended and trimmed to what the pane can show, so a long session never
// grows an unbounded buffer, and a failed round leaves prior content in place
// rather than blanking it. The note explains an empty pane — waiting for the
// log, the probe that found no cloud gateway, or why the read failed.
func (m *dashModel) applyGatewayLog(msg dashGatewayLogMsg) {
	g := m.gw
	g.probeDone = true
	if msg.probeErr != nil {
		g.cloudDeployed = false
		g.logGroup = ""
		g.note = msg.probeErr.Error()
		if g.logContent == "" {
			g.logNote = g.note
		}
		return
	}
	g.cloudDeployed = true
	g.logGroup = msg.group
	g.note = ""
	if msg.err != nil {
		if g.logContent == "" {
			g.logNote = msg.err.Error()
		}
		return
	}
	if len(msg.events) == 0 {
		if g.logContent == "" {
			g.logNote = "waiting for the log…"
		}
		return
	}
	var b strings.Builder
	for _, e := range msg.events {
		b.WriteString(e.Message)
		b.WriteByte('\n')
	}
	g.logContent = lastLines(g.logContent+b.String(), m.gatewayLogCapacity())
	g.logNote = ""
}

// gatewayLogCapacity is how many lines of log the pane has room for, given
// the status section's current height — the same bound applied when trimming
// the accumulated content, so the buffer never holds more than the view can
// ever show.
func (m *dashModel) gatewayLogCapacity() int {
	_, avail := m.gatewaySectionHeights()
	return avail
}

// gatewaySectionHeights splits the frame's rows between the status section
// (the address and status lines) and the log section (whatever remains after
// the header, footer, and the three dividers around the three sections),
// floored at one row each.
func (m *dashModel) gatewaySectionHeights() (status, log int) {
	status = len(m.gatewayStatusLines())
	if status < 1 {
		status = 1
	}
	const fixedRows = 5 // header + divider + divider + divider + footer
	log = m.effHeight() - fixedRows - status
	if log < 1 {
		log = 1
	}
	return status, log
}

// gatewayStatusLines is the status section: the gateway's address and its
// reachability, the same facts the card shows.
func (m *dashModel) gatewayStatusLines() []string {
	g := m.gw
	return []string{
		"address:  " + g.url,
		"status:   " + gatewayStatusLine(g),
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

// gatewayDetailView draws the full-screen frame: header, the gateway's status
// unclipped to terminal width, a divider, the tailed log filling the
// remaining rows — wrapped, by default, the way a terminal wraps its own
// output — a divider, and the footer naming the view's keys.
func (m dashModel) gatewayDetailView() string {
	w := m.effWidth()
	g := m.gw
	metricsLines, avail := m.gatewaySectionHeights()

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
		} else if !g.logFollow {
			logState = "paused"
		}
		detail += "   log: " + logState
	}
	wrapState := "on"
	if g.logClip {
		wrapState = "off"
	}
	detail += "   wrap: " + wrapState
	header := dashTitleBar("fleet dashboard  ·  gateway: "+g.name, detail, w)
	divider := strings.Repeat("─", w)

	content := m.gatewayStatusLines()
	for len(content) < metricsLines {
		content = append(content, "")
	}
	logLines := detailLogLines(g.logContent, g.logNote)
	// For a gateway whose stack is not deployed, the pane says so in place of
	// the log — the limit line the spec requires, plus the probe's reason.
	if g.probeDone && !g.cloudDeployed {
		logLines = []string{"log streaming is only available for cloud-deployed gateways"}
		if g.note != "" {
			logLines = append(logLines, g.note)
		}
	}
	// The pane counts rows, not lines: a wrapped line contributes as many
	// rows as it needs, and the tail's newest rows sit at the bottom.
	logRows := dashLogRows(logLines, w, !g.logClip)
	if len(logRows) > avail {
		logRows = logRows[len(logRows)-avail:]
	}

	parts := make([]string, 0, len(content)+len(logRows)+4)
	parts = append(parts, header, divider)
	for _, line := range content {
		parts = append(parts, dashClip(line, w))
	}
	parts = append(parts, divider)
	parts = append(parts, logRows...)
	parts = append(parts, divider)
	parts = append(parts, m.footerLine(w, m.gatewayDetailKeys()))
	return strings.Join(parts, "\n")
}

// gatewayDetailKeys is the gateway details screen's key help: the keys the
// screen answers to, and none of the node keys — the card offers no actions.
func (m dashModel) gatewayDetailKeys() string {
	return strings.Join([]string{"esc back", "f follow", "w wrap"}, dashHintGap)
}
