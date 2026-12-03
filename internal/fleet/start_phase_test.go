package fleet

import (
	"strings"
	"testing"
	"time"

	"github.com/spinloop-ai/spinloop/internal/cloud"
)

// Every line a phase renders is computed from the phase and the time it is
// drawn at, so a phase that holds while the clock moves draws a different line
// each time. The clock here is fixed and moved by hand: nothing in a phase is
// read from the wall clock, so the same phase at two times is the whole test.
func TestRenderPhaseIsComputedAtDrawTime(t *testing.T) {
	base := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)

	// A capacity wait counts down towards the attempt it is waiting for.
	wait := StartPhase{Kind: PhaseWaitingCapacity, Since: base, RetryAt: base.Add(120 * time.Second), Detail: "no-capacity"}
	if got, want := RenderPhase(wait, base), "waiting for capacity — retrying in 2m 0s"; got != want {
		t.Errorf("RenderPhase(wait, base) = %q, want %q", got, want)
	}
	if got, want := RenderPhase(wait, base.Add(73*time.Second)), "waiting for capacity — retrying in 47s"; got != want {
		t.Errorf("the wait did not count down: %q, want %q", got, want)
	}
	// Past its due time, with the next attempt not yet reported.
	if got, want := RenderPhase(wait, base.Add(130*time.Second)), "waiting for capacity — retrying now"; got != want {
		t.Errorf("RenderPhase past the due time = %q, want %q", got, want)
	}
	// A refusal whose reply named no delay says what it is waiting for and
	// nothing about when, rather than a wrong number.
	noDue := StartPhase{Kind: PhaseWaitingCapacity, Since: base, Detail: "no-capacity"}
	if got, want := RenderPhase(noDue, base.Add(time.Minute)), "waiting for capacity"; got != want {
		t.Errorf("RenderPhase with no due time = %q, want %q", got, want)
	}

	// A boot counts up from when it began.
	boot := StartPhase{Kind: PhaseBooting, Since: base, Detail: "starting"}
	if got, want := RenderPhase(boot, base.Add(4*time.Minute+12*time.Second)), "booting (4m 12s)"; got != want {
		t.Errorf("RenderPhase(boot) = %q, want %q", got, want)
	}
	if got, want := RenderPhase(boot, base.Add(2*time.Hour)), "booting (2h 0m 0s)"; got != want {
		t.Errorf("the boot did not count up: %q, want %q", got, want)
	}
	// A boot with no start time counts nothing — the record carries none.
	if got, want := RenderPhase(StartPhase{Kind: PhaseBooting, Detail: "starting"}, base), "booting"; got != want {
		t.Errorf("RenderPhase(boot, no Since) = %q, want %q", got, want)
	}

	// An attempt in flight: the trigger is blocked on its own request, and the
	// line says the start is underway.
	if got, want := RenderPhase(StartPhase{Kind: PhaseAttempting, Since: base}, base), "waking the instance…"; got != want {
		t.Errorf("RenderPhase(attempting) = %q, want %q", got, want)
	}
}

// A seeding phase names the seed the control plane is fetching and counts
// down towards the next attempt, not up from a start that never happened.
func TestRenderPhaseSeeding(t *testing.T) {
	base := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	seeded := StartPhase{Kind: PhaseSeeding, SeedID: "llamacpp--org-model--Q4_K_M", RetryAt: base.Add(60 * time.Second)}
	if got, want := RenderPhase(seeded, base.Add(20*time.Second)), "seeding the weights (seed llamacpp--org-model--Q4_K_M) — retrying in 40s"; got != want {
		t.Errorf("RenderPhase(seeding, +20s) = %q, want %q", got, want)
	}
	// No seed id and no start time: the line names the phase alone.
	if got, want := RenderPhase(StartPhase{Kind: PhaseSeeding}, base), "seeding the weights"; got != want {
		t.Errorf("RenderPhase(seeding, nothing) = %q, want %q", got, want)
	}
	// A seeding phase that carries a start time and no seed id counts up, the
	// way an in-process wait does.
	countUp := StartPhase{Kind: PhaseSeeding, Since: base}
	if got, want := RenderPhase(countUp, base.Add(30*time.Second)), "seeding the weights (30s)"; got != want {
		t.Errorf("RenderPhase(seeding, count-up) = %q, want %q", got, want)
	}
}

// The refused states that mean the instance is not coming up — a vCPU quota
// exhausted, an AMI missing — are waits like a capacity refusal, and render
// their own message rather than "booting" or "waiting for capacity".
func TestLifecyclePhase_QuotaAndAmi(t *testing.T) {
	now := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)

	quota := LifecyclePhase(Lifecycle{Action: "start", State: "quota-exceeded", RetryAfterSeconds: 60}, now)
	if quota == nil || quota.Kind != PhaseWaitingCapacity {
		t.Fatalf("LifecyclePhase(quota-exceeded) = %+v, want a waiting phase", quota)
	}
	if line := RenderPhase(*quota, now.Add(10*time.Second)); line != "quota exceeded — retrying in 50s" {
		t.Errorf("rendered quota wait = %q", line)
	}

	noAmi := LifecyclePhase(Lifecycle{Action: "start", State: "no-ami", RetryAfterSeconds: 300}, now)
	if noAmi == nil || noAmi.Kind != PhaseWaitingCapacity {
		t.Fatalf("LifecyclePhase(no-ami) = %+v, want a waiting phase", noAmi)
	}
	if line := RenderPhase(*noAmi, now); line != "no AMI available — retrying in 5m 0s" {
		t.Errorf("rendered no-ami wait = %q", line)
	}
}

// LifecyclePhase is the one place a lifecycle record becomes a phase: the
// record names no start time, so a boot counts no elapsed and a wait counts
// down towards the record's nominal retry time. A stop is not a phase — it
// reports its own verb, as a local stop does — so it is nil.
func TestLifecyclePhase(t *testing.T) {
	now := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)

	if got := LifecyclePhase(Lifecycle{Action: "stop", State: "stopping"}, now); got != nil {
		t.Errorf("LifecyclePhase(stop) = %+v, want nil — a stop carries its own verb", got)
	}

	wait := LifecyclePhase(Lifecycle{Action: "start", State: "no-capacity", RetryAfterSeconds: 120}, now)
	if wait == nil || wait.Kind != PhaseWaitingCapacity {
		t.Fatalf("LifecyclePhase(no-capacity) = %+v, want a waiting phase", wait)
	}
	if wait.RetryAt != now.Add(120*time.Second) {
		t.Errorf("RetryAt = %s, want now + 120s", wait.RetryAt)
	}
	if line := RenderPhase(*wait, now.Add(73*time.Second)); line != "waiting for capacity — retrying in 47s" {
		t.Errorf("rendered wait = %q", line)
	}

	seed := LifecyclePhase(Lifecycle{Action: "start", State: "seeding", RetryAfterSeconds: 60, SeedID: "llamacpp--org-model--Q4_K_M"}, now)
	if seed == nil || seed.Kind != PhaseSeeding || seed.SeedID != "llamacpp--org-model--Q4_K_M" {
		t.Fatalf("LifecyclePhase(seeding) = %+v, want a seeding phase naming the seed", seed)
	}

	boot := LifecyclePhase(Lifecycle{Action: "start", State: "starting"}, now)
	if boot == nil || boot.Kind != PhaseBooting {
		t.Fatalf("LifecyclePhase(starting) = %+v, want a boot", boot)
	}
	if !boot.Since.IsZero() {
		t.Errorf("boot Since = %s, want zero — the record carries no start time", boot.Since)
	}
	if boot.RetryAt != (time.Time{}) {
		t.Errorf("boot RetryAt = %s, want zero — a boot has no wait", boot.RetryAt)
	}

	// A wait whose record named no retry time carries no due time.
	quiet := LifecyclePhase(Lifecycle{Action: "start", State: "starting"}, now)
	if quiet.RetryAt != (time.Time{}) {
		t.Errorf("RetryAt = %s, want zero", quiet.RetryAt)
	}
}

// A record that carries its time written anchors the countdown to that time,
// not to now: the wait counts down from the deadline the record was written
// against, so it moves as the clock does and does not reset on every render.
func TestLifecyclePhaseCountsDownFromTheRecordTime(t *testing.T) {
	now := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	written := now.Add(-73 * time.Second)

	wait := LifecyclePhase(Lifecycle{Action: "start", State: "no-capacity", At: written, RetryAfterSeconds: 120}, now)
	if wait == nil || wait.Kind != PhaseWaitingCapacity {
		t.Fatalf("LifecyclePhase(no-capacity) = %+v, want a waiting phase", wait)
	}
	if wait.RetryAt != written.Add(120*time.Second) {
		t.Errorf("RetryAt = %s, want the record's time + 120s", wait.RetryAt)
	}
	if line := RenderPhase(*wait, now); line != "waiting for capacity — retrying in 47s" {
		t.Errorf("rendered wait = %q", line)
	}
	// The same record rendered later counts further down.
	later := now.Add(30 * time.Second)
	if line := RenderPhase(*wait, later); line != "waiting for capacity — retrying in 17s" {
		t.Errorf("rendered wait = %q", line)
	}
}

// StartPhases is the adapter cloud.Start's callback is handed: an in-flight
// attempt reports the attempt, and the record's account of the environment
// reports the phase the record carries.
func TestStartPhasesMapsCloudPhases(t *testing.T) {
	var got []StartPhase
	_, onPhase := StartPhases(func(p StartPhase) { got = append(got, p) })

	onPhase(cloud.Phase{InFlight: true})
	if len(got) != 1 || got[0].Kind != PhaseAttempting {
		t.Fatalf("phases = %+v, want one attempting phase", got)
	}
	if got[0].Since.IsZero() {
		t.Error("the attempt carries no start time")
	}

	onPhase(cloud.Phase{State: "no-capacity", RetryAfterSeconds: 120})
	if len(got) != 2 || got[1].Kind != PhaseWaitingCapacity {
		t.Fatalf("phases = %+v, want a waiting phase for the capacity refusal", got)
	}
	if !got[1].RetryAt.After(got[1].Since) {
		t.Errorf("the wait's due time (%s) does not follow its start (%s)", got[1].RetryAt, got[1].Since)
	}

	onPhase(cloud.Phase{State: "seeding", SeedID: "llamacpp--org-model--Q4_K_M", RetryAfterSeconds: 60})
	if len(got) != 3 || got[2].Kind != PhaseSeeding || got[2].SeedID != "llamacpp--org-model--Q4_K_M" {
		t.Fatalf("phases = %+v, want a seeding phase naming the seed", got)
	}

	onPhase(cloud.Phase{State: "starting"})
	if len(got) != 4 || got[3].Kind != PhaseBooting {
		t.Fatalf("phases = %+v, want a boot", got)
	}
}

// A dropped connection is not a phase the callback reports — it is the raw
// progress line the CLI prints, carried by its own progress half. The phases
// the callback reports are the whole of what a caller renders from the
// stream.
func TestStartPhasesProgressHalfIsSilent(t *testing.T) {
	var got []StartPhase
	progress, _ := StartPhases(func(p StartPhase) { got = append(got, p) })
	progress("connection dropped; the start continues — watching it")
	if len(got) != 0 {
		t.Errorf("progress printed %d phases, want none — the phases carry the rendering", len(got))
	}
}

// The progress line is what a caller that renders only text — the CLI — prints
// while the control plane carries the start. It is the record's own line, so
// the two surfaces cannot word one situation differently.
func TestStartPhasesProgressLine(t *testing.T) {
	var lines []string
	progress, onPhase := StartPhases(func(p StartPhase) { lines = append(lines, RenderPhase(p, time.Now())) })
	onPhase(cloud.Phase{State: "starting"})
	progress("connection dropped; the start continues — watching it")
	if len(lines) != 1 || !strings.Contains(lines[0], "booting") {
		t.Errorf("lines = %v, want one line naming the boot", lines)
	}
}
