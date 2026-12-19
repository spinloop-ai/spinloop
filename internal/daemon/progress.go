package daemon

import (
	"sync"
	"time"

	"github.com/spinloop-ai/spinloop/internal/metrics"
)

// promptProgress is the daemon's record of how far through a prompt its
// engine reports itself to be: the progress fractions parsed out of the
// engine's captured output lines, and the last one the sampler folded
// into the history. It answers two questions with two clocks, exactly as
// engineSpeed does:
//
//   - the sampler tick asks what the interval saw: a figure arrived, the
//     tick gets a point; none arrived, the tick gets nothing — a point is
//     an observation, and holding the last figure onto a quiet tick would
//     draw a prompt that finished long ago as if it were still running;
//   - a metrics read asks what stands now: the last figure counts only
//     while it is no older than a sampling interval, so an engine that
//     has moved on to generation lets the current figure lapse rather
//     than standing as the progress of some earlier prompt.
//
// Beside the fraction, the tracker keeps the previous observation, so a
// read can estimate the time remaining from the rate at which the
// fraction has been advancing — the most recent pair, not a line's
// whole-task average, for the same reason the generation speed reads its
// three-second window. One observation has a progress and no estimate;
// a falling fraction is a new prompt, and the rate resets with it.
type promptProgress struct {
	mu           sync.Mutex
	value        float64 // fraction complete, 0–1
	observed     time.Time
	have         bool
	prevValue    float64
	prevObserved time.Time
	havePrev     bool
	lastTick     time.Time // sampler clock of the last tick that was asked
}

// observe records one parsed fraction against the daemon's clock.
func (p *promptProgress) observe(f float64, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.have && f < p.value {
		// A new prompt on the slot: the previous run's rate says nothing
		// about this one, so the run starts from this observation alone.
		p.havePrev = false
	} else if p.have {
		p.prevValue, p.prevObserved, p.havePrev = p.value, p.observed, true
	}
	p.value, p.observed, p.have = f, now, true
}

// sampleTick is the sampler's fold: the percent point for this tick, or
// nil when the interval since the last tick saw no figure. Every tick
// updates the baseline, whether or not it produced a point — the
// question the next tick asks is "since this one".
func (p *promptProgress) sampleTick(now time.Time) *float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	var point *float64
	if p.have && p.observed.After(p.lastTick) {
		v := p.value * 100
		point = &v
	}
	p.lastTick = now
	return point
}

// current is the figure a metrics read reports: the last one seen, as a
// percent, and the estimated seconds remaining, while a tick's worth of
// quiet has not aged it out. The estimate comes from the rate of advance
// between the two latest observations, and is absent until two
// observations establish one — a progress with no rate behind it is not
// an estimate to guess at.
func (p *promptProgress) current(now time.Time, staleAfter time.Duration) (percent, etaSeconds *float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.have || now.Sub(p.observed) > staleAfter {
		return nil, nil
	}
	v := p.value * 100
	percent = &v
	if p.value >= 1 {
		zero := 0.0
		return percent, &zero
	}
	if p.havePrev && p.value > p.prevValue {
		if dt := p.observed.Sub(p.prevObserved).Seconds(); dt > 0 {
			if rate := (p.value - p.prevValue) / dt; rate > 0 {
				e := (1 - p.value) / rate
				etaSeconds = &e
			}
		}
	}
	return percent, etaSeconds
}

// forget drops the record, so one engine's prompt progress is not
// reported against the next — beside the counter baseline's drop and
// the history's clear, for exactly their reason.
func (p *promptProgress) forget() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.value, p.observed, p.have = 0, time.Time{}, false
	p.prevValue, p.prevObserved, p.havePrev = 0, time.Time{}, false
	p.lastTick = time.Time{}
}

// observeProgress is the prompt-progress half of the supervisor's
// output hook: the one place engine bytes become a progress figure. It
// is wired beside ObserveEngineLine, so the same captured lines feed
// both records.
func (d *Daemon) observeProgress(line string) {
	if f, ok := metrics.ParsePromptProgress(line); ok {
		d.progress.observe(f, d.now())
	}
}
