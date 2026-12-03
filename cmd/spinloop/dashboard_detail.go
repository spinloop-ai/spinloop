// The full-screen detail view: enter opens it on the tile under the cursor,
// replacing the grid with that tile's unclipped metrics, its tailed log,
// and a footer naming the keys the view answers to; escape closes it. The
// node's metrics section is dashNodeView's lines — the exact lines the tile
// draws, unclipped — so the two surfaces cannot disagree; the log section
// follows fleet.LogsCall the same way `fleet logs -f` follows one node.
// Everything else about the board — the grid's own refresh, and any
// action already in flight on another node — keeps running behind it; only
// the log poll is specific to the view being open.
//
// The node and the gateway detail views share one frame and one log pane
// (detailFrame and detailLogPane), so the two screens cannot drift apart —
// the same keys, the same trim, the same rendering. The gateway view differs
// only in what it shows: its status section is the gateway's address and
// reachability, and its log lines come from the function's own log group
// rather than a node's engine log.

package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/fleet"
)

// detailLogInterval is how often the detail view polls its log. A
// variable so a test need not wait on it.
var detailLogInterval = 3 * time.Second

// detailLogTickMsg fires on detailLogInterval while the detail view is open.
type detailLogTickMsg time.Time

// detailLogTickCmd schedules the next log poll. Like the grid's own tick, it
// is one-shot and rescheduled by its own handler — here, only while the
// detail view is still open, which is what stops the chain on close.
func detailLogTickCmd() tea.Cmd {
	return tea.Tick(detailLogInterval, func(time.Time) tea.Msg { return detailLogTickMsg{} })
}

// dashDetailLogMsg is one completed poll of the node in view's log. gen ties
// it to the view that started it: a reply from a view since closed, or
// reopened (on the same or a different node), carries the old generation and
// is discarded rather than painted.
type dashDetailLogMsg struct {
	gen    int
	result fleet.NodeResult
}

// detailLogPane is the log section of a detail view, shared by the node and
// the gateway screens: the tailed content, the note explaining an empty
// pane, the follow and wrap flags, and the gen discipline that keeps a
// reply from a closed or superseded view out. One pane serves whichever view
// is open, so the two panes cannot drift apart — the same keys, the same
// trim, the same rendering.
type detailLogPane struct {
	gen     int    // bumped on every open, so a reply from a closed or superseded view is discarded
	busy    bool   // a log round is in flight
	follow  bool   // whether the tick is allowed to start a round; f toggles it
	clip    bool   // whether long log lines are cut rather than wrapped; w toggles it, and the view opens wrapped, so the zero value is the default
	content string // the tailed content, trimmed to what the pane can show
	note    string // why the pane has no content — empty once it does
}

// reset restarts the pane for a fresh open: the generation bump supersedes a
// round in flight, the follow resumes, wrapping is on, and the buffer is
// empty.
func (p *detailLogPane) reset() {
	p.gen++
	p.busy = false
	p.follow = true
	p.clip = false
	p.content = ""
	p.note = ""
}

// lines is the pane's content as lines, most recent last — the standing note
// when there is nothing to show yet.
func (p *detailLogPane) lines() []string {
	return detailLogLines(p.content, p.note)
}

// add folds new content into the buffer, keeping the newest capacity lines.
func (p *detailLogPane) add(newContent string, capacity int) {
	p.content = lastLines(p.content+newContent, capacity)
}

// openNodeDetail opens the full-screen view on the node under the cursor and
// starts its log tail. The cursor does not move, so the node in view is
// entries[cursor] for as long as the view stays open.
func (m *dashModel) openNodeDetail() tea.Cmd {
	m.detail = true
	m.detailLog.reset()
	m.detailLogOffset = daemon.TailLog

	e := m.entries[m.nodeIndex()]
	if e.node == nil {
		// The entry never became a node — there is no log call to make, and
		// the standing outcome is the whole story for the life of the view.
		m.detailLog.note = fmt.Sprintf("%s: %s", e.standing.Outcome, e.standing.Detail())
		return nil
	}
	return tea.Batch(detailLogTickCmd(), m.startDetailLogRound())
}

// updateDetailKey answers the keys the detail view reads: the same
// start/stop/abort the grid applies to the node under the cursor — which is
// the node in view, since the cursor never moves while the view is open —
// escape to close it, f to pause or resume the log tail, and w to turn log
// wrapping on and off. Quit lives on the grid only: leaving the dashboard
// from inside the detail view means escaping back to it first, the same as
// any other nested screen. Navigation and the manual refresh are the grid's
// own keys and are not read here either.
func (m *dashModel) updateDetailKey(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "esc":
		m.detail = false
	case "f":
		// The polling chain is already running (or already stopped, for a
		// standing node) for the life of the view; flipping the flag is all
		// a resume needs — the next tick picks it straight back up.
		m.detailLog.follow = !m.detailLog.follow
	case "w":
		m.detailLog.clip = !m.detailLog.clip
	case "s":
		if len(m.entries) > 0 && m.actions[m.nodeIndex()].verb == "" && !m.lifecycleInFlight(m.nodeIndex()) {
			return m.beginAction("start")
		}
	case "k":
		// Open the duration prompt on the node in view, the same way the grid
		// does — kept in the model, so it is checked before this view's own
		// keys once it is open.
		if m.keepOffered() {
			m.keepPrompt = true
			m.keepBuf = "4h"
			m.keepErr = ""
		}
	case "a":
		if len(m.entries) > 0 {
			return m.abortAction()
		}
	case "x":
		if len(m.entries) > 0 && m.actions[m.nodeIndex()].verb == "" && !m.lifecycleInFlight(m.nodeIndex()) {
			m.confirm = true
		}
	}
	return nil
}

// startDetailLogRound polls the node in view's log through the same
// fleet.LogsCall/FanOutNodes seam the grid's metrics rounds use, over the
// single node in view. It never starts a second round over one still in
// flight.
func (m *dashModel) startDetailLogRound() tea.Cmd {
	if m.detailLog.busy {
		return nil
	}
	e := m.entries[m.nodeIndex()]
	if e.node == nil {
		return nil
	}
	m.detailLog.busy = true
	gen := m.detailLog.gen
	node, offset := e.node, m.detailLogOffset
	limit := 0
	if offset == daemon.TailLog {
		limit = dashDetailLogTailBytes
	}
	return func() tea.Msg {
		// LogsCall keys its offset map by the node's own Name(), not the
		// fleet entry's — the same seam fleet.FanOut itself resumes through.
		offsets := map[string]int64{node.Name(): offset}
		results := fleet.FanOutNodes(context.Background(), fleet.LogsCall(offsets, limit), []fleet.Node{node})
		return dashDetailLogMsg{gen: gen, result: results[0]}
	}
}

// dashDetailLogTailBytes bounds the first read of a freshly opened view, the
// same way fleet logs turns its line limit into a byte budget for the tail.
const dashDetailLogTailBytes = 200 * bytesPerLineGuess

// applyDetailLog folds one completed log round into the view: new content is
// appended and trimmed to what the pane can show, so a long session never
// grows an unbounded buffer, and a failed round leaves prior content in place
// rather than blanking it. The note explains an empty pane — no log
// yet, nothing new to add, or why the round failed — and clears once there
// is content to show instead.
func (m *dashModel) applyDetailLog(r fleet.NodeResult) {
	if r.OK() {
		m.detailLogOffset = r.Logs.NextOffset
		if r.Logs.Content != "" {
			m.detailLog.add(r.Logs.Content, m.detailLogCapacity())
		}
	}
	if m.detailLog.content == "" {
		m.detailLog.note = fleetLogsNote(r)
	} else {
		m.detailLog.note = ""
	}
}

// detailLogCapacity is how many lines of log the pane has room for, given
// the metrics section's current height — the same bound applied when
// trimming the accumulated content, so the buffer never holds more than the
// view can ever show.
func (m *dashModel) detailLogCapacity() int {
	_, avail := m.detailSectionHeights(len(m.detailNodeLines()))
	return avail
}

// detailSectionHeights splits the frame's rows between the metrics section
// (metrics rows, floored at one) and the log section (whatever remains after
// the header, footer, and the three dividers around the three sections),
// floored at one row each. Shared by the node and the gateway detail views.
func (m dashModel) detailSectionHeights(metrics int) (metricsRows, logRows int) {
	if metrics < 1 {
		metrics = 1
	}
	const fixedRows = 5 // header + divider + divider + divider + footer
	logRows = m.effHeight() - fixedRows - metrics
	if logRows < 1 {
		logRows = 1
	}
	return metrics, logRows
}

// detailFrame renders the shared full-screen frame — the title bar, the
// metrics section, the tailed log filling the remaining rows, and the footer
// naming the keys the view answers to — the shape both the node and the
// gateway detail views share. The log section counts rows, not lines: a
// wrapped line contributes as many rows as it needs, and the tail's newest
// rows sit at the bottom.
func (m dashModel) detailFrame(title, detail string, metrics, logLines []string, keys string, clip bool) string {
	w := m.effWidth()
	metricsRows, avail := m.detailSectionHeights(len(metrics))
	content := append([]string{}, metrics...)
	for len(content) < metricsRows {
		content = append(content, "")
	}
	logRows := dashLogRows(logLines, w, !clip)
	if len(logRows) > avail {
		logRows = logRows[len(logRows)-avail:]
	}
	divider := strings.Repeat("─", w)
	header := dashTitleBar(title, detail, w)

	parts := make([]string, 0, len(content)+len(logRows)+4)
	parts = append(parts, header, divider)
	for _, line := range content {
		parts = append(parts, dashClip(line, w))
	}
	parts = append(parts, divider)
	parts = append(parts, logRows...)
	parts = append(parts, divider)
	parts = append(parts, m.footerLine(w, keys))
	return strings.Join(parts, "\n")
}

// detailNodeLines is the metrics section: the same lines the node's tile draws,
// for the node the view is open on, in the board's current format at the full
// view's width.
func (m *dashModel) detailNodeLines() []string {
	i := m.nodeIndex()
	e := m.entries[i]
	lines, _ := dashNodeView(e.name, m.results[i], m.actions[i],
		dashNow(), dashStaleAfter(e.kind), m.gauge, barLineW)
	return lines
}

// detailLogLines is the log section's content: the tailed lines, most recent
// last, or the standing note when there is nothing to show yet.
func detailLogLines(content, note string) []string {
	if content == "" {
		if note == "" {
			note = "waiting for the log…"
		}
		return []string{note}
	}
	return strings.Split(strings.TrimRight(content, "\n"), "\n")
}

// detailView draws the full-screen frame: header, the node's metrics
// unclipped to terminal width, a divider, the tailed log filling the
// remaining rows — wrapped, by default, the way a terminal wraps its own
// output — a divider, and the footer naming the view's keys.
func (m dashModel) detailView() string {
	e := m.entries[m.nodeIndex()]
	metrics := m.detailNodeLines()

	detail := m.fleetPath
	if e.node != nil {
		// A standing node never polls at all, follow flag or not, so its
		// header says nothing about a log state that can never change.
		logState := "following"
		if !m.detailLog.follow {
			logState = "paused"
		}
		detail += "   log: " + logState
	}
	// Wrapping is a rendering fact, not a polling one: it holds the pane
	// together for a standing node's note as much as for a live tail.
	wrapState := "on"
	if m.detailLog.clip {
		wrapState = "off"
	}
	detail += "   wrap: " + wrapState
	return m.detailFrame("fleet dashboard  ·  node: "+e.name, detail, metrics, m.detailLog.lines(), m.detailKeys(), m.detailLog.clip)
}
