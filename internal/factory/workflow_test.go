package factory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- the workflow run's fixtures ------------------------------------------------

// twoStepWorkflows is the definition most of the workflow tests run on: a
// design step and an implementation step, neither naming tags.
func twoStepWorkflows() map[string][]WorkflowStep {
	return map[string][]WorkflowStep{
		"design-build": {
			{Name: "design", Instructions: "design the thing"},
			{Name: "implement", Instructions: "implement the design"},
		},
	}
}

// workflowWorkList builds a work list over a real items file and an
// in-memory store, with the workflow definitions the run holds: the loop's
// pieces under the test's hand, no run.
func workflowWorkList(t *testing.T, h *fakeHarness, rec *launchRecorder, content string, workflows map[string][]WorkflowStep) (*WorkList, string) {
	t.Helper()
	path := writeItems(t, content)
	store := newMemStore(t)
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	d.start = rec.start
	wl, err := NewWorkList(&fileBacklog{path: path}, store, d, "http://gateway:4000", workflows, nil)
	if err != nil {
		t.Fatal(err)
	}
	return wl, path
}

// stepRecorder is the start seam the workflow tests use: it records every
// launch's arguments and log path, and hands back children each holding on
// their own release — so ending one ends exactly one, in order.
type stepRecorder struct {
	mu       sync.Mutex
	launches []stepLaunch
	holds    []chan struct{}
	errs     map[int]error
}

// stepLaunch is one launch as recorded: its arguments, the directory its
// agent runs in, and the log path its output streams to.
type stepLaunch struct {
	args    []string
	dir     string
	logPath string
}

func (r *stepRecorder) start(bin string, args []string, dir, logPath string, env []string) (Child, error) {
	r.mu.Lock()
	n := len(r.launches)
	release := make(chan struct{})
	r.launches = append(r.launches, stepLaunch{args: args, dir: dir, logPath: logPath})
	r.holds = append(r.holds, release)
	err := r.errs[n]
	r.mu.Unlock()
	return newFakeChild(err, release), nil
}

func (r *stepRecorder) launchCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.launches)
}

func (r *stepRecorder) at(n int) stepLaunch {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.launches[n]
}

// end ends the child the recorder made nth.
func (r *stepRecorder) end(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	close(r.holds[n])
}

// fail marks the nth launch's agent to end with the error when it ends. It
// is set before the pass that launches the step, so the launch carries it.
func (r *stepRecorder) fail(n int, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.errs == nil {
		r.errs = map[int]error{}
	}
	r.errs[n] = err
}

// prompt is the launch's prompt — the opencode form's last argument.
func (l stepLaunch) prompt() string {
	return l.args[len(l.args)-1]
}

// awaitRecord reaps until the item's record reaches the state the test
// waits for, or the deadline passes: a step's end travels through the
// waiter's result, and the reap is the run's side of that hand-off.
func awaitRecord(t *testing.T, wl *WorkList, id string, cond func(ItemState) bool) ItemState {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		wl.reap()
		wl.mu.Lock()
		st, ok := wl.records[id]
		wl.mu.Unlock()
		if ok && cond(st) {
			return st
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("the item %q never reached the state the test waits for", id)
	return ItemState{}
}

// recordOf is one item's record, ok false where there is none.
func recordOf(wl *WorkList, id string) (ItemState, bool) {
	wl.mu.Lock()
	defer wl.mu.Unlock()
	st, ok := wl.records[id]
	return st, ok
}

// errFailedStep is the error a failed step's agent ends with.
var errFailedStep = errors.New("the agent ended in error")

// --- per-step admission ------------------------------------------------------------

// TestPass_AWorkflowItemRunsItsStepsInOrder is the workflow's whole shape at
// the pass: the first step's agent launches with the step's instructions at
// the step's log path, the record tracks the steps, and where the step ends
// the next is admitted in the same item's workspace — each step its own
// launch, its own instructions, and the last step ends the item done.
func TestPass_AWorkflowItemRunsItsStepsInOrder(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	dir := t.TempDir()
	wl, _ := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(itemSpec{id: "a", dir: dir, workflow: "design-build"}), twoStepWorkflows())

	wl.pass(nil)
	if rec.launchCount() != 1 {
		t.Fatalf("the first step is in flight: %d launches", rec.launchCount())
	}
	if got := rec.at(0).prompt(); got != "design the thing" {
		t.Errorf("the first step's agent is given the step's instructions, got %q", got)
	}
	if want := wl.store.StepLogPath("a", "design"); rec.at(0).logPath != want {
		t.Errorf("the step's output streams to the step's own log, want %q got %q", want, rec.at(0).logPath)
	}
	st, _ := recordOf(wl, "a")
	if st.State != StateRunning || st.Step != "design" {
		t.Errorf("the record says running at the first step, got %+v", st)
	}
	if len(st.Steps) != 2 || st.Steps[0].State != StepRunning || st.Steps[1].State != StepPending {
		t.Errorf("the record tracks the steps, got %+v", st.Steps)
	}

	// The first step ends: the record stays running at the next step, the
	// item no longer in flight, holding no slot.
	rec.end(0)
	st = awaitRecord(t, wl, "a", func(st ItemState) bool {
		return st.State == StateRunning && st.Step == "implement"
	})
	if st.Steps[0].State != StepDone || st.Steps[1].State != StepPending {
		t.Errorf("the first step stands done, the second pending, got %+v", st.Steps)
	}
	if _, inFlight := wl.inflight["a"]; inFlight {
		t.Error("between steps the item is not in flight")
	}

	// The next pass admits the second step: its own launch, its own
	// instructions, the same item's workspace.
	wl.pass(nil)
	if rec.launchCount() != 2 {
		t.Fatalf("the second step is admitted on a later pass: %d launches", rec.launchCount())
	}
	if got := rec.at(1).prompt(); got != "implement the design" {
		t.Errorf("the second step's agent is given its own instructions, got %q", got)
	}
	if want := wl.store.StepLogPath("a", "implement"); rec.at(1).logPath != want {
		t.Errorf("the second step streams to its own log, want %q got %q", want, rec.at(1).logPath)
	}

	// The last step ends the item: recorded done, every step standing done.
	rec.end(1)
	st = awaitRecord(t, wl, "a", func(st ItemState) bool { return st.State == StateDone })
	for i, s := range st.Steps {
		if s.State != StepDone {
			t.Errorf("step %d should stand done, got %+v", i, s)
		}
	}
	if st.Step != "" {
		t.Errorf("a done item carries no current step, got %q", st.Step)
	}
}

// TestPass_AStepPacesUnderItsOwnTags: a step declares its own tags — the
// item is paced, for that step, under those tags' limits, holding a
// same-tagged item out — and the step no longer names them once it ends.
// An item naming a workflow may carry its own instructions too: they are
// appended to the FIRST step — the step's own words lead, the item's
// brief follows — and steps after the first never see them.
func TestPass_AnItemsBriefIsAppendedToTheFirstStep(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	dir := t.TempDir()
	wl, _ := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(itemSpec{id: "a", dir: dir, workflow: "design-build",
			extra: []string{"  instructions: the parser drops unicode identifiers"}}), twoStepWorkflows())

	wl.pass(nil)
	p1 := rec.at(0).prompt()
	if !strings.HasPrefix(p1, "design the thing") {
		t.Errorf("the first step's own instructions lead, got %q", p1)
	}
	if !strings.Contains(p1, "\n\nthe parser drops unicode identifiers") {
		t.Errorf("the item's brief is appended as its own paragraph, got %q", p1)
	}

	rec.end(0)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.Step == "implement" })
	wl.pass(nil)
	if got := rec.at(1).prompt(); got != "implement the design" {
		t.Errorf("the second step carries its own instructions alone, got %q", got)
	}
	rec.end(1)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.State == StateDone })
}

func TestPass_AStepPacesUnderItsOwnTags(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	wl, _ := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(
			itemSpec{id: "wf", dir: t.TempDir(), workflow: "tagged"},
			itemSpec{id: "plain", dir: t.TempDir(), extra: []string{"  tags:", "    - gpu=a100"}},
		),
		map[string][]WorkflowStep{
			"tagged": {
				{Name: "gpu-step", Instructions: "do", Tags: []string{"gpu=a100"}},
				{Name: "anywhere", Instructions: "do more"},
			},
		})
	wl.limits = &Concurrency{Tags: map[string]int{"gpu=a100": 1}}

	// The gpu-step holds the tagged slot: the same-tagged item waits.
	wl.pass(nil)
	if rec.launchCount() != 1 {
		t.Fatalf("the gpu step takes the tagged slot and the same-tagged item waits: %d launches", rec.launchCount())
	}
	if got := rec.at(0).prompt(); got != "do" {
		t.Errorf("the workflow item's step is the one admitted, got %q", got)
	}

	// The gpu-step ends: between its steps the item is paced under
	// nothing, and its next step runs in the freed slot — the same pass
	// admits the waiting item at last.
	rec.end(0)
	awaitRecord(t, wl, "wf", func(st ItemState) bool { return st.Step == "anywhere" && st.Steps[0].State == StepDone })
	wl.pass(nil)
	if rec.launchCount() != 3 {
		t.Fatalf("the freed slot admits the next step and the waiting item: %d launches", rec.launchCount())
	}
	if got := rec.at(1).prompt(); got != "do more" {
		t.Errorf("the workflow's next step runs next, got %q", got)
	}
}

// TestPass_AStepWithoutItsOwnTagsPacesOnTheItems: a step that names no tags
// carries the item's — the item's tag limits pace the step, holding a
// same-tagged item out while the step runs.
func TestPass_AStepWithoutItsOwnTagsPacesOnTheItems(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	wl, _ := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(
			itemSpec{id: "wf", dir: t.TempDir(), workflow: "plain-steps", extra: []string{"  tags:", "    - gpu=a100"}},
			itemSpec{id: "other", dir: t.TempDir(), extra: []string{"  tags:", "    - gpu=a100"}},
		),
		map[string][]WorkflowStep{
			"plain-steps": {
				{Name: "first", Instructions: "do"},
				{Name: "second", Instructions: "do more"},
			},
		})
	wl.limits = &Concurrency{Tags: map[string]int{"gpu=a100": 1}}

	wl.pass(nil)
	if rec.launchCount() != 1 {
		t.Fatalf("the item's tags pace its untagged step, and the same-tagged item waits: %d launches", rec.launchCount())
	}
	if got := rec.at(0).prompt(); got != "do" {
		t.Errorf("the workflow item goes first, got %q", got)
	}

	// The step ends; between steps the item is paced under nothing — but
	// the next step picks the item's tags up again, and the waiting item
	// waits on.
	rec.end(0)
	awaitRecord(t, wl, "wf", func(st ItemState) bool { return st.Step == "second" })
	wl.pass(nil)
	if rec.launchCount() != 2 {
		t.Fatalf("the next step is paced on the item's tags, still holding the slot: %d launches", rec.launchCount())
	}
	if got := rec.at(1).prompt(); got != "do more" {
		t.Errorf("the workflow item runs its next step, got %q", got)
	}
}

// TestPass_AnUnknownWorkflowFailsTheItemAlone: an item gained mid-run naming
// an undefined workflow fails when it is admitted, naming the item and the
// name, and the other items still run.
func TestPass_AnUnknownWorkflowFailsTheItemAlone(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	wl, _ := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(
			itemSpec{id: "wf", dir: t.TempDir(), workflow: "missing"},
			itemSpec{id: "plain", dir: t.TempDir()},
		), twoStepWorkflows())

	wl.pass(nil)
	st, _ := recordOf(wl, "wf")
	if st.State != StateFailed {
		t.Fatalf("the item naming an undefined workflow fails alone, got %+v", st)
	}
	if !strings.Contains(st.Why, "missing") || !strings.Contains(st.Why, `"wf"`) {
		t.Errorf("the failure names the item and the name, got %q", st.Why)
	}
	if rec.launchCount() != 1 {
		t.Fatalf("the other items still run: %d launches", rec.launchCount())
	}
	if got := rec.at(0).prompt(); got != "do" {
		t.Errorf("the plain item runs as it always did, got %q", got)
	}
}

// TestPass_AWorkflowChangeUnderARecordFailsTheItem: the item's workflow
// field changed under its recorded steps — a different workflow — the item
// is failed on the next admission, naming the change, and no further step of
// the old workflow runs.
func TestPass_AWorkflowChangeUnderARecordFailsTheItem(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	workflows := twoStepWorkflows()
	workflows["other-build"] = []WorkflowStep{{Name: "other", Instructions: "do other"}}
	wl, path := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(itemSpec{id: "a", dir: t.TempDir(), workflow: "design-build"}), workflows)

	// Run the first step, so the record holds step progress.
	wl.pass(nil)
	rec.end(0)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.Steps[0].State == StepDone })

	// The file changes the item to name a different workflow.
	if err := os.WriteFile(path, []byte(itemsFile(itemSpec{
		id: "a", dir: t.TempDir(), workflow: "other-build",
	})), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := wl.refreshItems(); err != nil {
		t.Fatal(err)
	}
	wl.pass(nil)
	st, _ := recordOf(wl, "a")
	if st.State != StateFailed {
		t.Fatalf("the changed workflow fails the item on the next admission, got %+v", st)
	}
	if !strings.Contains(st.Why, "no longer matches") {
		t.Errorf("the failure names the change, got %q", st.Why)
	}
	if rec.launchCount() != 1 {
		t.Errorf("no further step of the old workflow runs: %d launches", rec.launchCount())
	}
}

// TestPass_APlainItemUnderASteppedRecordFailsNamingTheChange: the item drops
// its workflow while its record holds step progress — the change fails the
// item rather than silently reinterpreting the record.
func TestPass_APlainItemUnderASteppedRecordFailsNamingTheChange(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	wl, path := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(itemSpec{id: "a", dir: t.TempDir(), workflow: "design-build"}), twoStepWorkflows())

	wl.pass(nil)
	rec.end(0)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.Steps[0].State == StepDone })

	if err := os.WriteFile(path, []byte(itemsFile(itemSpec{
		id: "a", dir: t.TempDir(), instr: "do the thing",
	})), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := wl.refreshItems(); err != nil {
		t.Fatal(err)
	}
	wl.pass(nil)
	st, _ := recordOf(wl, "a")
	if st.State != StateFailed || !strings.Contains(st.Why, "no longer names a workflow") {
		t.Errorf("the dropped workflow fails the item naming the change, got %+v", st)
	}
}

// --- the limits ----------------------------------------------------------------------

// TestAdmits_AnInFlightStepCountsAgainstItsTagsOnly: a workflow item counts
// against the limits only while a step runs — against the fleet's total and
// the effective tags of its in-flight step — and between steps against
// nothing, another item admitted in its place.
func TestAdmits_AnInFlightStepCountsAgainstItsTagsOnly(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	wl, _ := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(
			itemSpec{id: "wf", dir: t.TempDir(), workflow: "tagged-step"},
			itemSpec{id: "plain", dir: t.TempDir(), extra: []string{"  tags:", "    - gpu=a100"}},
		),
		map[string][]WorkflowStep{
			"tagged-step": {
				{Name: "gpu-step", Instructions: "do", Tags: []string{"gpu=a100"}},
				{Name: "cpu-step", Instructions: "do more"},
			},
		})
	wl.limits = &Concurrency{Tags: map[string]int{"gpu=a100": 1}}

	// The workflow item's first step carries gpu=a100 and is in flight:
	// the limit on gpu=a100 is full against it, and the plain item waits.
	wl.pass(nil)
	if rec.launchCount() != 1 {
		t.Fatalf("the in-flight step launches: %d launches", rec.launchCount())
	}
	if rec.at(0).prompt() != "do" {
		t.Fatalf("the in-flight launch is the step carrying the tag, got %q", rec.at(0).prompt())
	}
	wl.pass(nil)
	if rec.launchCount() != 1 {
		t.Errorf("the tag limit holds against the in-flight step: %d launches", rec.launchCount())
	}

	// The step ends: between steps the item counts against nothing — its
	// next step names no tags — and the plain item is admitted in its
	// place on the same pass.
	rec.end(0)
	awaitRecord(t, wl, "wf", func(st ItemState) bool { return st.Steps[0].State == StepDone })
	wl.pass(nil)
	if rec.launchCount() != 3 {
		t.Fatalf("between steps the item counts against nothing: %d launches", rec.launchCount())
	}
	if got := rec.at(1).prompt(); got != "do more" {
		t.Errorf("the workflow item's next step is admitted, got %q", got)
	}
	if got := rec.at(2).prompt(); got != "do" {
		t.Errorf("the other item is admitted in its place, got %q", got)
	}
}

// TestAdmits_AStepWaitsForASlotTheWayAnyItemDoes: where the limits are
// full, a workflow item's step waits for a slot the way any backlog item
// waits, and runs when the slot frees.
func TestAdmits_AStepWaitsForASlotTheWayAnyItemDoes(t *testing.T) {
	one := 1
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	wl, _ := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(
			itemSpec{id: "b", dir: t.TempDir()},
			itemSpec{id: "a", dir: t.TempDir(), workflow: "design-build"},
		), twoStepWorkflows())
	wl.limits = &Concurrency{Total: &one}

	// The plain item holds the only slot; the workflow item waits.
	wl.pass(nil)
	if rec.launchCount() != 1 {
		t.Fatalf("the plain item holds the slot: %d launches", rec.launchCount())
	}
	wl.pass(nil)
	if rec.launchCount() != 1 {
		t.Errorf("the full limit holds the workflow item's step: %d launches", rec.launchCount())
	}

	// The slot frees: the workflow item's first step runs.
	rec.end(0)
	awaitRecord(t, wl, "b", func(st ItemState) bool { return st.State == StateDone })
	wl.pass(nil)
	if rec.launchCount() != 2 {
		t.Fatalf("the step runs when the slot frees: %d launches", rec.launchCount())
	}
	if got := rec.at(1).prompt(); got != "design the thing" {
		t.Errorf("the workflow item's step runs, got %q", got)
	}
}

// --- finish, failure and retry --------------------------------------------------------

// TestFinish_AMidWorkflowFailureFailsTheItem: a step's agent ends in error —
// the item is failed, naming the step and the reason, the steps after it
// never run, and the failure is noted in the item's kept log the way any
// failure is noted.
func TestFinish_AMidWorkflowFailureFailsTheItem(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	wl, _ := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(itemSpec{id: "a", dir: t.TempDir(), workflow: "design-build"}), twoStepWorkflows())

	wl.pass(nil)
	rec.end(0)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.Steps[0].State == StepDone })

	// The second step's agent ends in error.
	rec.fail(1, errFailedStep)
	wl.pass(nil)
	if rec.launchCount() != 2 {
		t.Fatalf("the second step is in flight: %d launches", rec.launchCount())
	}
	rec.end(1)
	st := awaitRecord(t, wl, "a", func(st ItemState) bool { return st.State == StateFailed })
	if !strings.Contains(st.Why, "implement") || !strings.Contains(st.Why, errFailedStep.Error()) {
		t.Errorf("the failure names the step and the reason, got %q", st.Why)
	}
	if st.Steps[0].State != StepDone || st.Steps[1].State != StepFailed {
		t.Errorf("the record tracks where the item failed, got %+v", st.Steps)
	}
	if st.Step != "implement" {
		t.Errorf("the failed item shows the step it failed on, got %q", st.Step)
	}

	// The steps after it never run, and the failure is noted in the log.
	wl.pass(nil)
	if rec.launchCount() != 2 {
		t.Errorf("a failed item is not retried on its own: %d launches", rec.launchCount())
	}
	log := readNoteLog(t, wl.store.LogPath("a"))
	if !strings.Contains(log, "step \"implement\" failed: the agent ended in error") {
		t.Errorf("the failure is noted with the step and the reason, got %q", log)
	}
}

// TestRetry_AWorkflowItemResumesAtItsFailedStep: a retried workflow item
// returns to the backlog at its failed step — the failed step pending again,
// the steps before it standing done — and the next admission runs the failed
// step, the completed steps not run twice.
func TestRetry_AWorkflowItemResumesAtItsFailedStep(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	wl, _ := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(itemSpec{id: "a", dir: t.TempDir(), workflow: "design-build"}), twoStepWorkflows())

	wl.pass(nil)
	rec.end(0)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.Steps[0].State == StepDone })

	// Fail the second step.
	rec.fail(1, errFailedStep)
	wl.pass(nil)
	rec.end(1)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.State == StateFailed })

	// Retry: the failed step pending again, the first standing done.
	if err := wl.Retry("a"); err != nil {
		t.Fatal(err)
	}
	st, _ := recordOf(wl, "a")
	if st.State != StateBacklog || st.Step != "implement" {
		t.Errorf("the item is back in the backlog at its failed step, got %+v", st)
	}
	if st.Steps[0].State != StepDone || st.Steps[1].State != StepPending {
		t.Errorf("the completed step stands done, the failed one pending, got %+v", st.Steps)
	}

	// The next admission runs the failed step alone: three launches in
	// all, the third the failed step again.
	wl.pass(nil)
	if rec.launchCount() != 3 {
		t.Fatalf("the next admission runs the failed step: %d launches", rec.launchCount())
	}
	if got := rec.at(2).prompt(); got != "implement the design" {
		t.Errorf("the failed step runs again, got %q", got)
	}
	if want := wl.store.StepLogPath("a", "implement"); rec.at(2).logPath != want {
		t.Errorf("the re-run stands at the step's own log, want %q got %q", want, rec.at(2).logPath)
	}
}

// --- interrupt and abort keep the progress -----------------------------------------------

// TestShutdown_AWorkflowItemKeepsItsProgress: a clean interrupt puts the
// workflow item back in the backlog at its in-flight step — the step before
// it standing done, the interrupted step pending to run again.
func TestShutdown_AWorkflowItemKeepsItsProgress(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	wl, _ := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(itemSpec{id: "a", dir: t.TempDir(), workflow: "design-build"}), twoStepWorkflows())

	wl.pass(nil)
	rec.end(0)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.Steps[0].State == StepDone })
	wl.pass(nil) // the second step in flight
	if rec.launchCount() != 2 {
		t.Fatalf("the second step is in flight: %d launches", rec.launchCount())
	}

	if err := wl.shutdown(); err != nil {
		t.Fatal(err)
	}
	st, _ := recordOf(wl, "a")
	if st.State != StateBacklog {
		t.Fatalf("the item is back in the backlog, got %+v", st)
	}
	if st.Steps[0].State != StepDone || st.Steps[1].State != StepPending {
		t.Errorf("the completed step stands done, the interrupted one pending, got %+v", st.Steps)
	}
	if st.Step != "implement" {
		t.Errorf("the item is back at the step it was on, got %q", st.Step)
	}
}

// TestAbort_AWorkflowItemKeepsItsProgress: the API's abort puts the workflow
// item back in the backlog at its in-flight step, the record standing with
// its step progress — a plain item's record is removed as it always was.
func TestAbort_AWorkflowItemKeepsItsProgress(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	wl, _ := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(itemSpec{id: "a", dir: t.TempDir(), workflow: "design-build"}), twoStepWorkflows())

	wl.pass(nil)
	rec.end(0)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.Steps[0].State == StepDone })
	wl.pass(nil) // the second step in flight

	if err := wl.Abort("a"); err != nil {
		t.Fatal(err)
	}
	st, _ := recordOf(wl, "a")
	if st.State != StateBacklog || st.Step != "implement" {
		t.Errorf("the item is back in the backlog at its step, got %+v", st)
	}
	if st.Steps[0].State != StepDone || st.Steps[1].State != StepPending {
		t.Errorf("the completed step stands done, the in-flight one pending, got %+v", st.Steps)
	}
}

// --- the logs ----------------------------------------------------------------------------

// TestLog_AWorkflowItemReadsInStepOrder: the item's kept log carries every
// step's output in step order, the run's notes in the order they were made,
// and while a step runs, its output as it arrives. No output yet is empty,
// not a fault.
func TestLog_AWorkflowItemReadsInStepOrder(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	wl, _ := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(itemSpec{id: "a", dir: t.TempDir(), workflow: "design-build"}), twoStepWorkflows())

	// Nothing has run: the log is empty, not a fault.
	text, ok, err := wl.Log("a")
	if err != nil || ok || text != "" {
		t.Errorf("no output yet is empty, not a fault: %q %v %v", text, ok, err)
	}

	// The first step runs: the log is the launch note, and the step's
	// output as it arrives.
	wl.pass(nil)
	if err := os.WriteFile(rec.at(0).logPath, []byte("the design's output\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	text, ok, err = wl.Log("a")
	if err != nil || !ok {
		t.Fatalf("the log reads: %q %v %v", text, ok, err)
	}
	if !strings.Contains(text, `step "design" running against org/m`) {
		t.Errorf("the launch is noted with its step, got %q", text)
	}
	if !strings.Contains(text, "the design's output") {
		t.Errorf("the in-flight step's output is live in the log, got %q", text)
	}

	// The step ends: its output moves into the canonical log under the
	// note that marked it, and the step's end is noted after it.
	rec.end(0)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.Steps[0].State == StepDone })
	text, _, _ = wl.Log("a")
	output := strings.Index(text, "the design's output")
	end := strings.Index(text, `step "design" done`)
	if output == -1 || end == -1 || output > end {
		t.Errorf("the step's output stands under the note that marked it, before its end, got %q", text)
	}

	// The second step runs: its output stands after the first's.
	wl.pass(nil)
	if err := os.WriteFile(rec.at(1).logPath, []byte("the implementation's output\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	text, _, _ = wl.Log("a")
	impl := strings.Index(text, "the implementation's output")
	if output == -1 || impl == -1 || output > impl {
		t.Errorf("the log reads in step order, got %q", text)
	}
}

// TestRemove_AWorkflowItemLeavesNothingBesideTheFile: the item's record, its
// canonical log and its step log directory all go with it.
func TestRemove_AWorkflowItemLeavesNothingBesideTheFile(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	wl, _ := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(itemSpec{id: "a", dir: t.TempDir(), workflow: "design-build"}), twoStepWorkflows())

	wl.pass(nil)
	stepLog := wl.store.StepLogPath("a", "design")
	if err := os.WriteFile(stepLog, []byte("the design's output\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec.end(0)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.Steps[0].State == StepDone })

	if !isExistingFile(stepLog) {
		t.Fatal("the step's log should stand before the remove")
	}
	if err := wl.Remove("a"); err != nil {
		t.Fatal(err)
	}
	if isExistingFile(wl.store.LogPath("a")) {
		t.Error("the canonical log goes with the item")
	}
	if isExistingFile(stepLog) {
		t.Error("the step log goes with the item")
	}
	if _, err := os.Stat(filepath.Dir(stepLog)); !os.IsNotExist(err) {
		t.Error("the item's step log directory goes with the item")
	}
}

// awaitLaunches waits until the recorder has made at least n launches, the
// run's side of the test waiting on a launch rather than driving it by hand.
func awaitLaunches(t *testing.T, rec *stepRecorder, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for rec.launchCount() < n && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if rec.launchCount() < n {
		t.Fatalf("the run never reached %d launches, got %d", n, rec.launchCount())
	}
}

// --- the run end to end ----------------------------------------------------------------

// TestLoop_ATwoStepWorkflowRunsInOrderAndResumesAfterAnInterrupt is the
// workflow's shape end to end, over the real loop: a two-step item's steps
// run in the item's workspace in order, the record tracks them, the item's
// kept log reads in step order, and an interrupt mid-workflow resumes at the
// unfinished step — the completed step not run twice.
func TestLoop_ATwoStepWorkflowRunsInOrderAndResumesAfterAnInterrupt(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	dir := t.TempDir()
	rec := &stepRecorder{}
	path := writeItems(t, itemsFile(itemSpec{id: "a", dir: dir, workflow: "design-build"}))

	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	d.start = rec.start
	cfg := Config{
		Gateway:    "http://gateway:4000",
		ItemsPath:  path,
		Health:     health,
		Dispatcher: d,
		Tick:       2 * time.Millisecond,
		Workflows:  twoStepWorkflows(),
	}

	// The first run: the first step runs and ends, the second step is in
	// flight when the interrupt arrives.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()

	awaitLaunches(t, rec, 1)
	if got := rec.at(0).prompt(); got != "design the thing" {
		cancel()
		t.Fatalf("the first step runs first, got %q", got)
	}
	if err := os.WriteFile(rec.at(0).logPath, []byte("the design's output\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec.end(0)

	awaitLaunches(t, rec, 2)
	if got := rec.at(1).prompt(); got != "implement the design" {
		cancel()
		t.Fatalf("the second step runs next, got %q", got)
	}
	// Both steps run in the item's own workspace, the same one.
	wantWorkspace := ItemWorkspaceDir(dir)
	if rec.at(0).dir != wantWorkspace || rec.at(1).dir != wantWorkspace {
		t.Errorf("both steps run in the item's workspace %q, got %q and %q",
			wantWorkspace, rec.at(0).dir, rec.at(1).dir)
	}
	if err := os.WriteFile(rec.at(1).logPath, []byte("the implementation's output\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// The interrupt lands while the second step runs.
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("a clean interrupt ends the run without an error, got %v", err)
	}

	// The record: back in the backlog at the unfinished step, the
	// completed step standing done.
	sf := readState(t, path)
	st := sf.Items["a"]
	if st.State != StateBacklog {
		t.Fatalf("the item is back in the backlog, got %+v", st)
	}
	if st.Steps[0].State != StepDone || st.Steps[1].State != StepPending {
		t.Errorf("the completed step stands done, the interrupted one pending, got %+v", st.Steps)
	}
	if st.Step != "implement" {
		t.Errorf("the item is back at the step it was on, got %q", st.Step)
	}

	// The item's kept log reads in step order: the first step's output,
	// then the notes and the second step's launch — the interrupted step's
	// half-finished output not in it.
	log := readNoteLog(t, LogPathFor(path, "a"))
	design := strings.Index(log, "the design's output")
	implement := strings.Index(log, "step \"implement\" running")
	if design == -1 || implement == -1 || design > implement {
		t.Errorf("the log reads in step order, got %q", log)
	}

	// The next start resumes at the unfinished step: the second step runs,
	// the first's completed work not run twice.
	rec2 := &stepRecorder{}
	d2 := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	d2.start = rec2.start
	cfg2 := Config{
		Gateway:    "http://gateway:4000",
		ItemsPath:  path,
		Health:     health,
		Dispatcher: d2,
		Tick:       2 * time.Millisecond,
		Workflows:  twoStepWorkflows(),
	}
	loopDone := make(chan error, 1)
	go func() {
		loopDone <- loopRun(t, cfg2, func(sf stateFile) bool {
			return sf.Items["a"].State == StateDone
		})
	}()
	awaitLaunches(t, rec2, 1)
	if err := os.WriteFile(rec2.at(0).logPath, []byte("the implementation's output\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec2.end(0)
	if err := <-loopDone; err != nil {
		t.Fatalf("the next start should finish the item: %v", err)
	}
	if rec2.launchCount() != 1 {
		t.Fatalf("the next start runs the unfinished step alone, got %d launches", rec2.launchCount())
	}
	if got := rec2.at(0).prompt(); got != "implement the design" {
		t.Errorf("the resumed run runs the unfinished step, got %q", got)
	}

	// The finished item's log carries both steps' output in order.
	log = readNoteLog(t, LogPathFor(path, "a"))
	design = strings.Index(log, "the design's output")
	implementOut := strings.Index(log, "the implementation's output")
	if design == -1 || implementOut == -1 || design > implementOut {
		t.Errorf("the finished log reads in step order, got %q", log)
	}
}

// TestFinish_AWorkflowItemUpdatesItsOwnDirectoryCopy: after each step ends,
// the item's own directory copy of its log carries the finished steps'
// output — the run's notes and the step's output assembled, not the bare
// step file the child's own end copied there first.
func TestFinish_AWorkflowItemUpdatesItsOwnDirectoryCopy(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	dir := t.TempDir()
	wl, _ := workflowWorkList(t, h, &launchRecorder{factory: rec.start},
		itemsFile(itemSpec{id: "a", dir: dir, workflow: "design-build"}), twoStepWorkflows())

	copyPath := ItemLogFile(dir)

	// The first step ends: the copy carries its output and the notes that
	// marked the launch and the end.
	wl.pass(nil)
	if err := os.WriteFile(rec.at(0).logPath, []byte("the design's output\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec.end(0)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.Steps[0].State == StepDone })
	text := readNoteLog(t, copyPath)
	if !strings.Contains(text, "the design's output") {
		t.Errorf("the item's copy carries the finished step's output, got %q", text)
	}
	if !strings.Contains(text, `step "design" done`) {
		t.Errorf("the item's copy carries the run's notes, got %q", text)
	}

	// The second step ends: the copy carries both steps' output.
	wl.pass(nil)
	if err := os.WriteFile(rec.at(1).logPath, []byte("the implementation's output\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec.end(1)
	awaitRecord(t, wl, "a", func(st ItemState) bool { return st.State == StateDone })
	text = readNoteLog(t, copyPath)
	design := strings.Index(text, "the design's output")
	implement := strings.Index(text, "the implementation's output")
	if design == -1 || implement == -1 || design > implement {
		t.Errorf("the item's copy reads in step order, got %q", text)
	}
}

// TestPass_ARecordWithEveryStepDoneIsRecordedDone: the defensive branch —
// a record whose steps all stand done but which is still recorded running
// (a crash between the last step's end and the record's write) is recorded
// done where the pass finds it, not run again.
func TestPass_ARecordWithEveryStepDoneIsRecordedDone(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &stepRecorder{}
	path := writeItems(t, itemsFile(itemSpec{id: "a", dir: t.TempDir(), workflow: "design-build"}))
	store := newMemStore(t)
	store.seedRecord("a", ItemState{
		State: StateRunning,
		Steps: []StepState{
			{Name: "design", State: StepDone},
			{Name: "implement", State: StepDone},
		},
	})
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	d.start = rec.start
	wl, err := NewWorkList(&fileBacklog{path: path}, store, d, "http://gateway:4000", twoStepWorkflows(), nil)
	if err != nil {
		t.Fatal(err)
	}

	wl.pass(nil)
	if rec.launchCount() != 0 {
		t.Errorf("the earned work is not run again: %d launches", rec.launchCount())
	}
	st, _ := recordOf(wl, "a")
	if st.State != StateDone {
		t.Errorf("the done the steps earned is recorded, got %+v", st)
	}
	if st.EndedAt == "" {
		t.Error("the recorded end carries its time")
	}
}
