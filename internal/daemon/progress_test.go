//go:build !windows

package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/spinloop-ai/spinloop/internal/inference"
)

func TestPromptProgressFoldAndLapse(t *testing.T) {
	var p promptProgress

	// Nothing observed: neither a point nor a figure.
	if got := p.sampleTick(baseTime); got != nil {
		t.Errorf("a tick with no figure returned %v, want none", got)
	}
	if percent, eta := p.current(baseTime, time.Second); percent != nil || eta != nil {
		t.Errorf("a read with no figure returned %v/%v, want none", percent, eta)
	}

	// One observation: the next tick folds it once, and the read carries
	// the percent with no estimate — one observation has no rate behind it.
	p.observe(0.03, baseTime.Add(time.Second))
	if got := p.sampleTick(baseTime.Add(15 * time.Second)); got == nil || *got != 3 {
		t.Errorf("folded point = %v, want 3 percent", got)
	}
	if percent, eta := p.current(baseTime.Add(15*time.Second), 15*time.Second); percent == nil || *percent != 3 || eta != nil {
		t.Errorf("current = %v/%v, want 3 percent and no estimate", percent, eta)
	}

	// Two observations establish a rate of advance: 3 to 6 percent over 62
	// seconds, so the remaining 94 percent takes about 32 minutes.
	p.observe(0.06, baseTime.Add(63*time.Second))
	if percent, eta := p.current(baseTime.Add(63*time.Second), 15*time.Second); percent == nil || *percent != 6 || eta == nil || *eta < 1900 || *eta > 2000 {
		t.Errorf("current = %v/%v, want 6 percent and about 1943 seconds remaining", percent, eta)
	}

	// A falling fraction is a new prompt: the rate resets, and the read
	// carries the new fraction with no estimate until it advances.
	p.observe(0.01, baseTime.Add(70*time.Second))
	if percent, eta := p.current(baseTime.Add(70*time.Second), 15*time.Second); percent == nil || *percent != 1 || eta != nil {
		t.Errorf("after a fall current = %v/%v, want 1 percent and no estimate", percent, eta)
	}

	// The current figure stands for an interval's worth of quiet and lapses
	// past it — the same clock the fold runs on.
	p.observe(0.04, baseTime.Add(80*time.Second))
	if percent, _ := p.current(baseTime.Add(95*time.Second), 15*time.Second); percent == nil || *percent != 4 {
		t.Errorf("current = %v, want 4 percent", percent)
	}
	if percent, _ := p.current(baseTime.Add(110*time.Second), 15*time.Second); percent != nil {
		t.Errorf("an aged figure still reads %v, want none", percent)
	}

	// A completed prompt reports its hundred percent with an estimate of
	// nothing left.
	p.observe(1.0, baseTime.Add(90*time.Second))
	if percent, eta := p.current(baseTime.Add(90*time.Second), 15*time.Second); percent == nil || *percent != 100 || eta == nil || *eta != 0 {
		t.Errorf("at completion current = %v/%v, want 100 percent and no time left", percent, eta)
	}

	// A forgotten record answers nothing: one engine's prompt is not the
	// next engine's.
	p.observe(0.5, baseTime.Add(120*time.Second))
	p.forget()
	if got := p.sampleTick(baseTime.Add(135 * time.Second)); got != nil {
		t.Errorf("after forget a tick folded %v, want none", got)
	}
	if percent, eta := p.current(baseTime.Add(135*time.Second), time.Hour); percent != nil || eta != nil {
		t.Errorf("after forget the current figure reads %v/%v, want none", percent, eta)
	}
}

// TestPromptProgressEndToEnd runs a fake engine, feeds llama.cpp's
// prompt-processing lines through the capture hook, and reads the figure
// back through the sampler fold and the metrics reply — every seam in
// one wire, beside the generation speed's.
func TestPromptProgressEndToEnd(t *testing.T) {
	d := testDaemon(t, `trap 'exit 0' TERM
while true; do sleep 0.05; done`)
	d.Now = func() time.Time { return baseTime }

	if err := d.Push(inference.DeployConfig{Runner: "llamacpp", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	if err := d.StartEngine(); err != nil {
		t.Fatal(err)
	}
	defer d.Sup.Stop()
	waitForState(t, d.Sup, StateRunning)

	// The first line carries the progress; the second, a minute later,
	// establishes the rate of advance the estimate comes from.
	d.ObserveEngineLine("1.08.472.381 I slot print_timing: id  0 | task 1 | prompt processing, n_tokens =   2048, progress = 0.03, t =  41.95 s / 48.82 tokens per second")
	d.Now = func() time.Time { return baseTime.Add(62 * time.Second) }
	d.ObserveEngineLine("2.11.630.118 I slot print_timing: id  0 | task 1 | prompt processing, n_tokens =   4096, progress = 0.06, t = 103.90 s / 39.42 tokens per second")

	// The tick folds the newest figure into the history.
	d.systemSampleOnce(context.Background())
	hist := d.hist.snapshot()
	if len(hist) != 1 || hist[0].Prompt == nil || *hist[0].Prompt != 6 {
		t.Fatalf("history = %+v, want one sample at 6 percent", hist)
	}

	// The running metrics reply carries the progress and the estimate
	// while the figure is fresh.
	stats := d.Metrics(context.Background())
	if stats.PromptProgress == nil || *stats.PromptProgress != 6 {
		t.Fatalf("metrics prompt progress = %v, want 6", stats.PromptProgress)
	}
	if stats.PromptEtaSeconds == nil || *stats.PromptEtaSeconds < 1900 || *stats.PromptEtaSeconds > 2000 {
		t.Errorf("metrics prompt eta = %v, want about 1943 seconds", stats.PromptEtaSeconds)
	}

	// A tick's worth of quiet later — no new line — the current reading
	// has lapsed, while the point already taken stays in the window.
	d.Now = func() time.Time { return baseTime.Add(2 * time.Minute) }
	if got := d.Metrics(context.Background()).PromptProgress; got != nil {
		t.Errorf("a quiet minute still reads %v, want the figure lapsed", got)
	}

	// The stop keeps the history's point and drops the current figure.
	d.Sup.Stop()
	waitForState(t, d.Sup, StateStopped)
	stats = d.Metrics(context.Background())
	if stats.PromptProgress != nil || stats.PromptEtaSeconds != nil {
		t.Errorf("a stopped engine still reports %v/%v, want no current figure", stats.PromptProgress, stats.PromptEtaSeconds)
	}
	if hist := d.hist.snapshot(); len(hist) != 1 || hist[0].Prompt == nil || *hist[0].Prompt != 6 {
		t.Errorf("history after a stop = %+v, want the taken point retained", hist)
	}
}
