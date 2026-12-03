// A start's situation as data, and the one place it becomes text.
//
// A start that waits — for capacity, for a boot, for a seed —
// has one situation at a time, and it holds for minutes. A caller that appends
// a line per transition to a scrolling log reads correctly whichever way that
// is carried; a caller that draws the most recent line in a fixed place (the
// dashboard tile) draws whatever the last write left there, including a
// situation the start has moved on from. A StartPhase is replaced outright on
// each transition and carries times rather than rendered numbers, so what is
// drawn is computed from the phase and the current time on every repaint.

package fleet

import (
	"fmt"
	"time"

	"github.com/spinloop-ai/spinloop/internal/cloud"
)

// StartPhaseKind identifies what a start is currently doing. Exactly one value
// applies at a time.
type StartPhaseKind int

const (
	// PhaseAttempting: a request has been sent and no reply has come back.
	PhaseAttempting StartPhaseKind = iota
	// PhaseWaitingCapacity: the control plane refused the attempt for want of
	// capacity, and the next attempt is due at RetryAt.
	PhaseWaitingCapacity
	// PhaseBooting: the control plane reported the instance coming up.
	PhaseBooting
	// PhaseSeeding: the weights are still being fetched, so no instance has
	// been launched yet and there is no boot to time — the count-up answers
	// "how long has the fetch been going".
	PhaseSeeding
)

// StartPhase is a start's current situation. It carries no rendered text and no
// rendered number: Since and RetryAt are the inputs RenderPhase computes one
// from, so a phase that holds for minutes still draws a value that moves.
type StartPhase struct {
	Kind StartPhaseKind
	// Since is when this phase began. Zero for a phase the control plane
	// recorded — the record carries no start time — in which case a boot
	// counts no elapsed and a wait counts down from its nominal retry time.
	Since time.Time
	// RetryAt is when the next attempt is due; zero outside a wait, and zero
	// during a wait whose record named no delay.
	RetryAt time.Time
	// Detail is the control plane's state string, or a transport error.
	Detail string
	// SeedID is the seed id the record names while the weights seed.
	SeedID string
}

// The control-plane states the mapping reads by name. stateNoCapacity,
// stateQuotaExceeded and stateNoAmi are refused attempts — the states that
// mean the instance is not coming up at all. stateReady ends the start, and
// the caller reports its outcome rather than a phase.
const (
	stateNoCapacity    = "no-capacity"
	stateQuotaExceeded = "quota-exceeded"
	stateNoAmi         = "no-ami"
	stateReady         = "ready"
	stateSeeding       = "seeding"
)

// RenderPhase is the phase's line at time now. A wait counts down towards
// RetryAt and a boot counts up from Since, so nothing here is fixed when the
// phase is built. The dashboard tile and `spinloop cloud start` both draw
// their line from this, so the two cannot word one phase differently.
func RenderPhase(p StartPhase, now time.Time) string {
	switch p.Kind {
	case PhaseWaitingCapacity:
		line := "waiting for capacity"
		switch p.Detail {
		case stateQuotaExceeded:
			line = "quota exceeded"
		case stateNoAmi:
			line = "no AMI available"
		}
		return line + retryIn(p.RetryAt, now)
	case PhaseBooting:
		if p.Since.IsZero() {
			return "booting"
		}
		return "booting (" + formatPhaseDuration(now.Sub(p.Since)) + ")"
	case PhaseSeeding:
		if p.SeedID != "" {
			// The record names the seed and its nominal wait, not a start time —
			// the count-up this phase otherwise draws has nothing to count.
			return "seeding the weights (seed " + p.SeedID + ")" + retryIn(p.RetryAt, now)
		}
		if p.Since.IsZero() {
			return "seeding the weights"
		}
		return "seeding the weights (" + formatPhaseDuration(now.Sub(p.Since)) + ")"
	default:
		return "waking the instance…"
	}
}

// retryIn is the tail a waiting phase carries: the time left until the next
// attempt is due, "" where the phase records no due time, and "retrying now"
// once the due time has passed — the moment between the wait ending and the
// next attempt reporting itself.
func retryIn(retryAt, now time.Time) string {
	if retryAt.IsZero() {
		return ""
	}
	left := retryAt.Sub(now)
	if left < time.Second {
		return " — retrying now"
	}
	return " — retrying in " + formatPhaseDuration(left)
}

// formatPhaseDuration renders a duration in whole seconds, in the shape the
// fleet surfaces already print an uptime in.
func formatPhaseDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	secs := int(d / time.Second)
	h, m, s := secs/3600, (secs/60)%60, secs%60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh %dm %ds", h, m, s)
	case m > 0:
		return fmt.Sprintf("%dm %ds", m, s)
	default:
		return fmt.Sprintf("%ds", s)
	}
}

// LifecyclePhase builds the phase a lifecycle record carries — the situation
// the tile shows while a start is in flight. The record has no start time, so
// the phase carries no Since: a boot counts no elapsed. A wait — capacity,
// quota, AMI or a seed — counts down towards the record's nominal retry time,
// which is measured from the time the record was written — the deadline it
// was written against — rather than from now, so the countdown moves as the
// clock does and does not reset on every render. A stop is not a phase — it
// reports its own verb, as a local stop does — so nil is returned and the
// tile draws the verb alone.
func LifecyclePhase(l Lifecycle, now time.Time) *StartPhase {
	if l.Action == "stop" {
		return nil
	}
	p := &StartPhase{Detail: l.State, SeedID: l.SeedID}
	if l.RetryAfterSeconds > 0 {
		if !l.At.IsZero() {
			p.RetryAt = l.At.Add(time.Duration(l.RetryAfterSeconds) * time.Second)
		} else {
			p.RetryAt = now.Add(time.Duration(l.RetryAfterSeconds) * time.Second)
		}
	}
	switch l.State {
	case stateNoCapacity, stateQuotaExceeded, stateNoAmi:
		p.Kind = PhaseWaitingCapacity
	case stateSeeding:
		p.Kind = PhaseSeeding
	default:
		p.Kind = PhaseBooting
	}
	return p
}

// StartPhases adapts cloud.Start's onPhase callback onto a stream of phases: it
// returns the pair to hand cloud.Start, and calls report once per transition.
// The progress half is a no-op — the phases the callback reports are the whole
// of what the caller renders; raw lines are the CLI's own concern, carried by
// its own progress callback.
//
// It is here rather than in either caller because both `spinloop cloud start`
// and the dashboard drive cloud.Start and render the result.
func StartPhases(report func(StartPhase)) (progress func(string), onPhase func(cloud.Phase)) {
	t := &startPhases{report: report, now: time.Now}
	return t.progress, t.onPhase
}

// startPhases holds the report between the callbacks.
type startPhases struct {
	report func(StartPhase)
	now    func() time.Time
}

// progress is the no-op half of the pair — the phases carry everything.
func (t *startPhases) progress(string) {}

// onPhase maps one cloud.Phase onto a StartPhase and reports it.
func (t *startPhases) onPhase(p cloud.Phase) {
	if t.report == nil {
		return
	}
	if p.InFlight {
		t.report(StartPhase{Kind: PhaseAttempting, Since: t.now()})
		return
	}
	phase := LifecyclePhase(Lifecycle{
		Action:            "start",
		State:             p.State,
		At:                p.At,
		RetryAfterSeconds: p.RetryAfterSeconds,
		SeedID:            p.SeedID,
	}, t.now())
	if phase == nil {
		return
	}
	t.report(*phase)
}
