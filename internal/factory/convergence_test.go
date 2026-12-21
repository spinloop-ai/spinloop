package factory

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// workListWithLoop builds a work list over a real items file and an
// in-memory store, the dispatcher the recorder's: the loop's pieces under
// the test's hand, no run.
func workListWithLoop(t *testing.T, h *fakeHarness, rec *launchRecorder, content string) (*WorkList, string) {
	t.Helper()
	path := writeItems(t, content)
	store := newMemStore(t)
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	d.start = rec.start
	wl, err := NewWorkList(&fileBacklog{path: path}, store, d, "http://gateway:4000", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return wl, path
}

// TestConsumeAborts_TheMarkerStopsTheItemAndHoldsThePass is the run's take-up
// of an abort marker, pass by pass: the agent stopped, the record and the
// marker gone, the item out of the pass that took it up, in the next.
func TestConsumeAborts_TheMarkerStopsTheItemAndHoldsThePass(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	factory, end := holdingFactory()
	rec := &launchRecorder{factory: factory}
	wl, path := workListWithLoop(t, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))

	wl.pass(nil)
	if rec.launchCount() != 1 {
		t.Fatalf("the item is in flight before the ask: %d launches", rec.launchCount())
	}

	if err := RequestAbort(path, "a"); err != nil {
		t.Fatal(err)
	}
	suppressed := wl.consumeAborts()
	if !suppressed["a"] {
		t.Errorf("the pass that takes the marker up holds the item: %v", suppressed)
	}
	if ids, err := AbortsPending(path); err != nil || len(ids) != 0 {
		t.Errorf("the marker is taken up: %v (%v)", ids, err)
	}
	wl.mu.Lock()
	_, running := wl.inflight["a"]
	_, recorded := wl.records["a"]
	wl.mu.Unlock()
	if running || recorded {
		t.Errorf("the flight and the record are gone with the marker: running=%v recorded=%v", running, recorded)
	}
	wl.reap() // the stopped child's result stands nowhere: the slot is gone

	wl.pass(suppressed)
	if rec.launchCount() != 1 {
		t.Errorf("the pass that took the marker up does not re-admit: %d launches", rec.launchCount())
	}
	wl.pass(nil)
	if rec.launchCount() != 2 {
		t.Errorf("the next pass admits it again: %d launches", rec.launchCount())
	}
	end(1)
	// Join the ended agent's watcher before returning: its Wait copies the
	// log into the item's own directory before the done closes, and the
	// TempDir cleanup behind this test must not race that copy.
	wl.mu.Lock()
	fl := wl.inflight["a"]
	wl.mu.Unlock()
	if fl == nil {
		t.Fatal("the second pass does not hold the item in flight")
	}
	<-fl.done
}

// stubbornChild is a launched agent the polite signal does not end: Stop
// stands to reason, and only the hard end closes its wait.
type stubbornChild struct {
	release chan struct{}
	stopped bool
	killed  bool
}

func (c *stubbornChild) Wait() error {
	<-c.release
	return nil
}

func (c *stubbornChild) Stop() { c.stopped = true }

func (c *stubbornChild) Kill() {
	c.killed = true
	close(c.release)
}

// unconfirmedStopChild models a remote child whose wait can finish with an
// error before its stop is confirmed. WaitForStop is the optional confirmation
// contract used by the Fargate backend.
type unconfirmedStopChild struct {
	release   chan struct{}
	once      sync.Once
	mu        sync.Mutex
	confirmed bool
}

func (c *unconfirmedStopChild) Wait() error {
	<-c.release
	return errors.New("wait ended before stop confirmation")
}
func (c *unconfirmedStopChild) Stop() {
	c.once.Do(func() { close(c.release) })
}
func (c *unconfirmedStopChild) Kill() { c.Stop() }
func (c *unconfirmedStopChild) WaitForStop() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.confirmed {
		return errors.New("the remote task is still running")
	}
	return nil
}
func (c *unconfirmedStopChild) confirm() {
	c.mu.Lock()
	c.confirmed = true
	c.mu.Unlock()
}

// TestConsumeAborts_TheGraceRunsOutAndTheHardEndComes is the take-up where
// the agent does not end on the polite signal: the grace, then the hard end,
// the record and the marker gone all the same.
func TestConsumeAborts_TheGraceRunsOutAndTheHardEndComes(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	child := &stubbornChild{release: make(chan struct{})}
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		return child, nil
	}}
	wl, path := workListWithLoop(t, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))

	wl.pass(nil)
	if err := RequestAbort(path, "a"); err != nil {
		t.Fatal(err)
	}

	grace := stopGrace
	stopGrace = 20 * time.Millisecond
	defer func() { stopGrace = grace }()

	suppressed := wl.consumeAborts()
	if !suppressed["a"] {
		t.Errorf("the marker is taken up: %v", suppressed)
	}
	if !child.stopped {
		t.Error("the polite signal goes first")
	}
	if !child.killed {
		t.Error("the grace runs out, and the hard end comes")
	}
	wl.reap()
}

// TestAPIAbort_APassMidStopDoesNotRelaunch is the API's abort, not the
// marker's: the old agent takes a moment past the polite signal to actually
// end, and a pass landing in that moment must not launch a second agent into
// the same item while the first is still on its way out.
func TestAPIAbort_APassMidStopDoesNotRelaunch(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	child := &stubbornChild{release: make(chan struct{})}
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		return child, nil
	}}
	wl, _ := workListWithLoop(t, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))

	wl.pass(nil)
	if rec.launchCount() != 1 {
		t.Fatalf("the item is in flight before the abort: %d launches", rec.launchCount())
	}

	done := make(chan error, 1)
	go func() { done <- wl.Abort("a") }()

	// Give Abort a moment to detach the item — inflight and its record both
	// gone — before the old agent has actually ended.
	deadline := time.Now().Add(time.Second)
	for {
		wl.mu.Lock()
		_, running := wl.inflight["a"]
		wl.mu.Unlock()
		if !running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the abort never detached the item")
		}
		time.Sleep(time.Millisecond)
	}

	wl.pass(nil)
	if rec.launchCount() != 1 {
		t.Errorf("a pass while the old agent is still stopping must not relaunch: %d launches", rec.launchCount())
	}

	close(child.release) // the old agent finally ends
	if err := <-done; err != nil {
		t.Fatalf("abort: %v", err)
	}

	wl.pass(nil)
	if rec.launchCount() != 2 {
		t.Errorf("once the old agent has ended, the next pass admits it again: %d launches", rec.launchCount())
	}
	// Join the relaunched agent's watcher before the test ends: its Wait
	// copies the log into the item's own directory, and the TempDir cleanup
	// behind this test must not race that copy. The flight's done closes
	// once the copy has landed, so waiting on it is waiting on the write —
	// and then the result can be reaped the way the run would take it.
	wl.mu.Lock()
	fl := wl.inflight["a"]
	wl.mu.Unlock()
	if fl == nil {
		t.Fatal("the relaunch does not hold the item in flight")
	}
	<-fl.done
	wl.reap()
}

func TestAPIAbortUnconfirmedStopKeepsFenceAndCanRetry(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	first := &unconfirmedStopChild{release: make(chan struct{})}
	launches := 0
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		launches++
		if launches == 1 {
			// Exercise the workspace decorator as well as the log-copy and
			// lifecycle decorators around the confirmation hook.
			return &workspaceChild{Child: first}, nil
		}
		release := make(chan struct{})
		close(release)
		return newFakeChild(nil, release), nil
	}}
	wl, _ := workListWithLoop(t, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))
	wl.pass(nil)
	if rec.launchCount() != 1 {
		t.Fatalf("the item is in flight before the abort: %d launches", rec.launchCount())
	}

	if err := wl.Abort("a"); err == nil || !strings.Contains(err.Error(), "has not stopped") {
		t.Fatalf("an unconfirmed stop was reported as a completed abort: %v", err)
	}
	wl.mu.Lock()
	_, fenced := wl.stopping["a"]
	wl.mu.Unlock()
	if !fenced {
		t.Fatal("an unconfirmed stop released the admission fence")
	}
	wl.pass(nil)
	if rec.launchCount() != 1 {
		t.Fatalf("a pass re-admitted the item behind the unconfirmed stop: %d launches", rec.launchCount())
	}

	first.confirm()
	if err := wl.Abort("a"); err != nil {
		t.Fatalf("retrying the confirmed abort failed: %v", err)
	}
	wl.pass(nil)
	if rec.launchCount() != 2 {
		t.Fatalf("the confirmed abort did not release the item for a later pass: %d launches", rec.launchCount())
	}
	wl.mu.Lock()
	fl := wl.inflight["a"]
	wl.mu.Unlock()
	if fl == nil {
		t.Fatal("the retry did not launch the replacement")
	}
	<-fl.done
	wl.reap()
}

func TestConsumeAbortsUnconfirmedStopRetainsMarkerAndFence(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	first := &unconfirmedStopChild{release: make(chan struct{})}
	launches := 0
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		launches++
		if launches == 1 {
			return first, nil
		}
		release := make(chan struct{})
		close(release)
		return newFakeChild(nil, release), nil
	}}
	wl, path := workListWithLoop(t, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))
	wl.pass(nil)
	if err := RequestAbort(path, "a"); err != nil {
		t.Fatal(err)
	}

	if suppressed := wl.consumeAborts(); !suppressed["a"] {
		t.Fatal("the pass taking up an unconfirmed abort was not suppressed")
	}
	if ids, err := AbortsPending(path); err != nil || len(ids) != 1 {
		t.Fatalf("an unconfirmed stop consumed its marker: ids=%v err=%v", ids, err)
	}
	wl.mu.Lock()
	_, fenced := wl.stopping["a"]
	wl.mu.Unlock()
	if !fenced {
		t.Fatal("an unconfirmed marker abort released the admission fence")
	}
	wl.pass(nil)
	if rec.launchCount() != 1 {
		t.Fatalf("a pass re-admitted behind an unconfirmed marker abort: %d launches", rec.launchCount())
	}

	first.confirm()
	wl.consumeAborts()
	if ids, err := AbortsPending(path); err != nil || len(ids) != 0 {
		t.Fatalf("the confirmed marker was not consumed: ids=%v err=%v", ids, err)
	}
	wl.mu.Lock()
	_, fenced = wl.stopping["a"]
	wl.mu.Unlock()
	if fenced {
		t.Fatal("the confirmed marker abort retained its fence")
	}
	wl.pass(nil)
	if rec.launchCount() != 2 {
		t.Fatalf("the confirmed marker did not release the item: %d launches", rec.launchCount())
	}
	wl.mu.Lock()
	fl := wl.inflight["a"]
	wl.mu.Unlock()
	if fl == nil {
		t.Fatal("the marker retry did not launch the replacement")
	}
	<-fl.done
	wl.reap()
}

// TestPrune_AnInFlightItemTheFileLetGoKeepsItsRecord: the file lets go of an
// item that is running, the agent runs to its end, and the record goes with
// it out of the state once it is no longer in flight.
func TestPrune_AnInFlightItemTheFileLetGoKeepsItsRecord(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	factory, end := holdingFactory()
	rec := &launchRecorder{factory: factory}
	wl, path := workListWithLoop(t, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))

	wl.pass(nil)
	if rec.launchCount() != 1 {
		t.Fatalf("the item is in flight before the file lets go: %d launches", rec.launchCount())
	}

	if err := os.WriteFile(path, []byte(itemsFile(itemSpec{id: "b", dir: t.TempDir()})), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := wl.refreshItems(); err != nil {
		t.Fatal(err)
	}
	wl.pass(nil)
	wl.mu.Lock()
	st, recorded := wl.records["a"]
	wl.mu.Unlock()
	if !recorded || st.State != StateRunning {
		t.Errorf("the in-flight item's record stands until it ends: %+v (recorded %v)", st, recorded)
	}

	end(0)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		wl.reap()
		wl.mu.Lock()
		st, recorded = wl.records["a"]
		wl.mu.Unlock()
		if recorded && st.State == StateDone {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !recorded || st.State != StateDone {
		t.Errorf("the item ran to its end, recorded done: %+v (recorded %v)", st, recorded)
	}

	wl.pass(nil)
	wl.mu.Lock()
	_, recorded = wl.records["a"]
	wl.mu.Unlock()
	if recorded {
		t.Error("out of flight and out of the file, the record goes")
	}
}

// TestConsumeAborts_AMarkerForAnItemNotInFlight is taken up alone: the ask is
// consumed, and nothing else changes.
func TestConsumeAborts_AMarkerForAnItemNotInFlight(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		t.Fatal("nothing is launched")
		return nil, nil
	}}
	wl, path := workListWithLoop(t, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))

	wl.mu.Lock()
	wl.records["a"] = ItemState{State: StateDone, EndedAt: "2026-09-14T00:00:00Z"}
	wl.mu.Unlock()

	if err := RequestAbort(path, "a"); err != nil {
		t.Fatal(err)
	}
	suppressed := wl.consumeAborts()
	if suppressed["a"] {
		t.Errorf("a marker for an item not in flight takes up nothing to hold: %v", suppressed)
	}
	if ids, err := AbortsPending(path); err != nil || len(ids) != 0 {
		t.Errorf("the marker is taken up: %v (%v)", ids, err)
	}
	wl.mu.Lock()
	st, recorded := wl.records["a"]
	wl.mu.Unlock()
	if !recorded || st.State != StateDone {
		t.Errorf("nothing else changes: %+v (recorded %v)", st, recorded)
	}
}

// TestLoop_ANewPassTakesUpTheMarker works the whole hand-off: the item
// running, the command's marker beside the file, the run's pass taking it up,
// and the item back in the backlog where the next pass admits it.
func TestLoop_ANewPassTakesUpTheMarker(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	factory, _ := holdingFactory()
	rec := &launchRecorder{factory: factory}
	cfg, path := testConfig(t, &fakeHealth{}, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if rec.launchCount() >= 1 && readState(t, path).Items["a"].State == StateRunning {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if readState(t, path).Items["a"].State != StateRunning {
		cancel()
		t.Fatalf("the item is running before the ask (loop %v)", <-done)
	}
	if err := RequestAbort(path, "a"); err != nil {
		t.Fatal(err)
	}

	for time.Now().Before(deadline) {
		if rec.launchCount() >= 2 && readState(t, path).Items["a"].State == StateRunning {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if rec.launchCount() < 2 {
		cancel()
		t.Fatalf("the aborted item is admitted again on a later pass, got %d launches", rec.launchCount())
	}
	// The first agent was stopped, not run to its end: its record is gone,
	// the second launch is the item's re-admission, running in the state.
	if st := readState(t, path).Items["a"]; st.State != StateRunning {
		t.Errorf("the re-admitted item is running, got %+v", st)
	}
	if ids, err := AbortsPending(path); err != nil || len(ids) != 0 {
		t.Errorf("the marker is taken up: %v (%v)", ids, err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("the loop should end on the cancel, not an error: %v", err)
	}
}

// TestLoop_ARemovedItemsRecordIsDropped is the file letting go of an item:
// the record of an item that is out of the file and out of flight goes, and
// the id that went out can come back in and be worked.
func TestLoop_ARemovedItemsRecordIsDropped(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		return newFakeChild(nil, nil), nil
	}}
	cfg, path := testConfig(t, &fakeHealth{}, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))

	err := loopRun(t, cfg, func(sf stateFile) bool {
		return sf.Items["a"].State == StateDone
	})
	if err != nil {
		t.Fatalf("the loop should end on the cancel, not an error: %v", err)
	}

	// The item out of the file: a run working it drops the record of it.
	if err := os.WriteFile(path, []byte(itemsFile(itemSpec{id: "b", dir: t.TempDir()})), 0o600); err != nil {
		t.Fatal(err)
	}
	err = loopRun(t, cfg, func(sf stateFile) bool {
		_, ok := sf.Items["a"]
		return !ok
	})
	if err != nil {
		t.Fatalf("the loop should end on the cancel, not an error: %v", err)
	}
	sf := readState(t, path)
	if _, ok := sf.Items["a"]; ok {
		t.Errorf("the record of the item the file let go stands in the state: %+v", sf.Items["a"])
	}

	// The id back in the file: no record to stand in its way, it is worked.
	if err := os.WriteFile(path, []byte(itemsFile(
		itemSpec{id: "b", dir: t.TempDir()},
		itemSpec{id: "a", dir: t.TempDir()},
	)), 0o600); err != nil {
		t.Fatal(err)
	}
	err = loopRun(t, cfg, func(sf stateFile) bool {
		return sf.Items["a"].State == StateDone
	})
	if err != nil {
		t.Fatalf("the loop should end on the cancel, not an error: %v", err)
	}
	if st := readState(t, path).Items["a"]; st.State != StateDone {
		t.Errorf("the id that went out comes back in and is worked, got %+v", st)
	}
}
