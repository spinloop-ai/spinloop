package factory

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

type ordinaryTestLauncher struct{}

func (ordinaryTestLauncher) Launch(Item, string) (Child, string, error) {
	return nil, "", nil
}

func TestWorkspaceDecoratorDoesNotMakeOrdinaryBackendsAsynchronous(t *testing.T) {
	wrapped := &workspaceLauncher{inner: ordinaryTestLauncher{}}
	if supportsAttemptLauncher(wrapped) {
		t.Fatal("an ordinary launcher was exposed as an asynchronous attempt launcher")
	}
}

type fakeAttemptLauncher struct {
	store     *MemoryAttemptStore
	launches  int
	attempts  []Attempt
	launchErr error
}

func (f *fakeAttemptLauncher) Launch(Item, string) (Child, string, error) {
	return nil, "", errors.New("ordinary Launch must not be used for an asynchronous attempt")
}

func (f *fakeAttemptLauncher) LaunchAttempt(_ Item, _ string, attempt Attempt) (Child, string, error) {
	f.launches++
	f.attempts = append(f.attempts, attempt)
	if f.launchErr != nil {
		return nil, "", f.launchErr
	}
	return newAgentcoreAttemptChild(attempt.AttemptRecord, f.store), attempt.SessionID, nil
}

func reapUntil(t *testing.T, wl *WorkList, id, state string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		wl.reap()
		wl.mu.Lock()
		current := wl.records[id].State
		wl.mu.Unlock()
		if current == state && (state != StateRunning || len(wl.inflight) == 0) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	wl.mu.Lock()
	defer wl.mu.Unlock()
	t.Fatalf("item %s did not reach %s: %+v", id, state, wl.records[id])
}

func completeTestAttempt(t *testing.T, store *MemoryAttemptStore, attempt Attempt, body string) {
	t.Helper()
	store.PutAttemptLog(attempt.AttemptID, attempt.LogKey, body)
	_, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{
		ClaimID: attempt.ClaimID, Status: "succeeded", Result: body, LogLocation: "s3://logs/" + attempt.AttemptID + ".log",
	})
	if err != nil {
		t.Fatal(err)
	}
}

type failingRecoveryAttemptStore struct {
	*MemoryAttemptStore
}

func (f *failingRecoveryAttemptStore) RecoverAttempt(context.Context, AttemptRecord) (AttemptRecord, bool, error) {
	return AttemptRecord{}, false, errors.New("injected transient recovery failure")
}

type failingAbortAttemptStore struct {
	*MemoryAttemptStore
}

func (f *failingAbortAttemptStore) AbortAttempt(context.Context, string, string, string) error {
	return errors.New("injected abort fence failure")
}

type failingFailAttemptStore struct {
	*MemoryAttemptStore
}

func (f *failingFailAttemptStore) FailAttempt(context.Context, string, string, error) error {
	return errors.New("injected completion fence failure")
}

type recoveredAttemptStore struct {
	*MemoryAttemptStore
	active AttemptRecord
	latest AttemptRecord
	body   string
}

func (s *recoveredAttemptStore) ActiveAttempts(context.Context) ([]AttemptRecord, error) {
	return []AttemptRecord{s.active}, nil
}

func (s *recoveredAttemptStore) GetAttempt(context.Context, string) (AttemptRecord, error) {
	return s.latest, nil
}

func (s *recoveredAttemptStore) RecoverAttempt(context.Context, AttemptRecord) (AttemptRecord, bool, error) {
	return s.latest, true, nil
}

func (s *recoveredAttemptStore) ReadAttemptLog(context.Context, AttemptRecord) (string, bool, error) {
	return s.body, true, nil
}

type selectiveAbortAttemptStore struct {
	*MemoryAttemptStore
	failItem string
}

func (s *selectiveAbortAttemptStore) AbortAttempt(ctx context.Context, itemID, attemptID, claimID string) error {
	if itemID == s.failItem {
		return errors.New("injected selective abort fence failure")
	}
	return s.MemoryAttemptStore.AbortAttempt(ctx, itemID, attemptID, claimID)
}

func TestMemoryAttemptStoreFencesAdmissionAndTerminalFailure(t *testing.T) {
	attempts := NewMemoryAttemptStore()
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	first, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "first"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "second"}); err == nil {
		t.Fatal("a second active attempt was admitted")
	}
	if _, err := attempts.CompleteAttempt(context.Background(), first.AttemptID, first.Credential, AttemptCompletion{
		ClaimID: first.ClaimID, Status: "done", Result: "finished",
	}); err != nil {
		t.Fatal(err)
	}
	if err := attempts.FailAttempt(context.Background(), first.AttemptID, first.ClaimID, errors.New("different terminal outcome")); err == nil {
		t.Fatal("a terminal attempt accepted a different failure")
	}
}

func TestWorkListRecoveryFailsUnconfirmedAttemptWithoutLaunch(t *testing.T) {
	dir := t.TempDir()
	attempts := NewMemoryAttemptStore()
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: Item{ID: "a", Instructions: "do", Dir: dir}, Launch: Item{ID: "a", Instructions: "do", Dir: dir},
	})
	if err != nil {
		t.Fatal(err)
	}
	store := newMemStore(t)
	store.seedRecord("a", ItemState{State: StateRunning, Session: attempt.SessionID, AttemptID: attempt.AttemptID, ClaimID: attempt.ClaimID})
	path := writeItems(t, itemsFile(itemSpec{id: "a", instr: "do", dir: dir}))
	launcher := &fakeAttemptLauncher{store: attempts}
	wl, err := NewWorkList(&fileBacklog{path: path}, store, launcher, "http://gateway", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer wl.Close()
	wl.WithAttemptStore(attempts)
	if err := wl.resumeAttempts(); err != nil {
		t.Fatal(err)
	}
	if launcher.launches != 0 {
		t.Fatal("recovery invoked an unconfirmed attempt")
	}
	wl.mu.Lock()
	state := wl.records["a"].State
	wl.mu.Unlock()
	if state != StateFailed {
		t.Fatalf("unconfirmed attempt state = %q, want failed", state)
	}
}

func TestWorkListRecoveryWatchesAmbiguousInvocationWithoutDuplicateLaunch(t *testing.T) {
	dir := t.TempDir()
	attempts := NewMemoryAttemptStore()
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: Item{ID: "a", Instructions: "do", Dir: dir}, Launch: Item{ID: "a", Instructions: "do", Dir: dir},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := attempts.MarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	store := newMemStore(t)
	store.seedRecord("a", ItemState{State: StateRunning, Session: attempt.SessionID, AttemptID: attempt.AttemptID, ClaimID: attempt.ClaimID})
	path := writeItems(t, itemsFile(itemSpec{id: "a", instr: "do", dir: dir}))
	launcher := &fakeAttemptLauncher{store: attempts}
	wl, err := NewWorkList(&fileBacklog{path: path}, store, launcher, "http://gateway", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer wl.Close()
	wl.WithAttemptStore(attempts)
	if err := wl.resumeAttempts(); err != nil {
		t.Fatal(err)
	}
	if launcher.launches != 0 {
		t.Fatal("recovery invoked an ambiguous attempt again")
	}
	wl.mu.Lock()
	_, watching := wl.inflight["a"]
	state := wl.records["a"].State
	wl.mu.Unlock()
	if !watching || state != StateRunning {
		t.Fatalf("ambiguous invocation was not left under watch: watching=%v state=%q", watching, state)
	}
	completeTestAttempt(t, attempts, attempt, "recovered transcript\n")
	reapUntil(t, wl, "a", StateDone)
}

func TestAttemptChildRetriesTransientRecoveryFailure(t *testing.T) {
	attempts := &failingRecoveryAttemptStore{MemoryAttemptStore: NewMemoryAttemptStore()}
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	attempt.ClaimExpiresAt = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	attempts.records[attempt.AttemptID] = attempt.AttemptRecord
	child := newAgentcoreAttemptChild(attempt.AttemptRecord, attempts)
	time.Sleep(3 * attemptPollInterval)
	record, err := attempts.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || record.Status != AttemptStatusActive {
		t.Fatalf("transient recovery failure terminated the attempt: %+v, %v", record, err)
	}
	child.Stop()
	_ = child.Wait()
}

func TestWorkListDetachKeepsFlightWhenAbortFenceFails(t *testing.T) {
	attempts := &failingAbortAttemptStore{MemoryAttemptStore: NewMemoryAttemptStore()}
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	fl := &flight{item: item, attempt: &attempt}
	wl := &WorkList{
		attempts: attempts, inflight: map[string]*flight{"a": fl},
		records: map[string]ItemState{"a": attempt.State},
	}
	if _, _, err := wl.detachLocked("a"); err == nil {
		t.Fatal("abort fence failure was ignored")
	}
	if wl.inflight["a"] != fl || wl.records["a"].State != StateRunning {
		t.Fatalf("failed fence detached the flight: %+v", wl.inflight)
	}
}

func TestWorkListWatchesAttemptWhenLaunchFencingFails(t *testing.T) {
	path := writeItems(t, itemsFile(itemSpec{id: "a", instr: "do", dir: t.TempDir()}))
	store := newMemStore(t)
	attempts := &failingFailAttemptStore{MemoryAttemptStore: NewMemoryAttemptStore()}
	launcher := &fakeAttemptLauncher{store: attempts.MemoryAttemptStore, launchErr: errors.New("injected invocation failure")}
	wl, err := NewWorkList(&fileBacklog{path: path}, store, launcher, "http://gateway", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer wl.Close()
	wl.WithAttemptStore(attempts).WithFactoryAPIURL("http://factory.test")
	wl.pass(nil)
	if launcher.launches != 1 || len(launcher.attempts) != 1 {
		t.Fatalf("launches=%d attempts=%d", launcher.launches, len(launcher.attempts))
	}
	wl.mu.Lock()
	_, watching := wl.inflight["a"]
	state := wl.records["a"].State
	wl.mu.Unlock()
	if !watching || state != StateRunning {
		t.Fatalf("failed launch fence did not retain a watch: watching=%v state=%q", watching, state)
	}
	attempt := launcher.attempts[0]
	if _, err := attempts.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{
		ClaimID: attempt.ClaimID, Status: "done", Result: "finished",
	}); err != nil {
		t.Fatal(err)
	}
	reapUntil(t, wl, "a", StateDone)
}

func TestWorkListDropFlightIgnoresStaleResult(t *testing.T) {
	oldFlight := &flight{}
	currentFlight := &flight{}
	wl := &WorkList{inflight: map[string]*flight{"a": currentFlight}}
	wl.dropFlight(result{id: "a", flight: oldFlight})
	if wl.inflight["a"] != currentFlight {
		t.Fatal("a stale result dropped the replacement flight")
	}
	wl.dropFlight(result{id: "a", flight: currentFlight})
	if _, ok := wl.inflight["a"]; ok {
		t.Fatal("the current flight result was not dropped")
	}
}

func TestWorkListShutdownFencesAllFlightsBeforeStopping(t *testing.T) {
	attempts := NewMemoryAttemptStore()
	firstItem := Item{ID: "a", Instructions: "do", Dir: "./a"}
	secondItem := Item{ID: "b", Instructions: "do", Dir: "./b"}
	first, err := attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: firstItem, Launch: firstItem,
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: secondItem, Launch: secondItem,
	})
	if err != nil {
		t.Fatal(err)
	}
	store := &selectiveAbortAttemptStore{MemoryAttemptStore: attempts, failItem: "b"}
	firstChild := newFakeChild(nil, make(chan struct{}))
	secondChild := newFakeChild(nil, make(chan struct{}))
	wl := &WorkList{
		attempts: store,
		inflight: map[string]*flight{
			"a": {item: firstItem, child: firstChild, attempt: &first},
			"b": {item: secondItem, child: secondChild, attempt: &second},
		},
		records: map[string]ItemState{"a": first.State, "b": second.State},
	}
	if err := wl.shutdown(); err == nil {
		t.Fatal("shutdown ignored a failed abort fence")
	}
	firstChild.mu.Lock()
	firstStopped := firstChild.stopped
	firstChild.mu.Unlock()
	secondChild.mu.Lock()
	secondStopped := secondChild.stopped
	secondChild.mu.Unlock()
	if firstStopped || secondStopped {
		t.Fatalf("a flight was stopped before all fences succeeded: first=%v second=%v", firstStopped, secondStopped)
	}
}

func TestWorkListAsyncAttemptCompletesAndReadsRuntimeLog(t *testing.T) {
	path := writeItems(t, itemsFile(itemSpec{id: "a", instr: "do", dir: t.TempDir()}))
	store := newMemStore(t)
	attempts := NewMemoryAttemptStore()
	launcher := &fakeAttemptLauncher{store: attempts}
	wl, err := NewWorkList(&fileBacklog{path: path}, store, launcher, "http://gateway", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer wl.Close()
	wl.WithAttemptStore(attempts).WithFactoryAPIURL("http://factory.test")
	wl.pass(nil)
	if launcher.launches != 1 || len(attempts.records) != 1 {
		t.Fatalf("launches=%d attempts=%d", launcher.launches, len(attempts.records))
	}
	attempt := launcher.attempts[0]
	completeTestAttempt(t, attempts, attempt, "runtime transcript\n")
	reapUntil(t, wl, "a", StateDone)
	log, ok, err := wl.Log("a")
	if err != nil || !ok || !strings.Contains(log, "runtime transcript") {
		t.Fatalf("work-list log = %q, ok=%v, err=%v", log, ok, err)
	}
}

func TestWorkListAbortBetweenWorkflowStepsReturnsToBacklog(t *testing.T) {
	dir := t.TempDir()
	item := Item{ID: "wf", Workflow: "design-build", Instructions: "brief", Dir: dir}
	attempts := NewMemoryAttemptStore()
	previous, err := attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: item, Step: "design", StepIndex: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := attempts.CompleteAttempt(context.Background(), previous.AttemptID, previous.Credential, AttemptCompletion{
		ClaimID: previous.ClaimID, Status: "done", Result: "designed",
	}); err != nil {
		t.Fatal(err)
	}
	store := newMemStore(t)
	store.seedRecord(item.ID, ItemState{
		State: StateRunning, AttemptID: previous.AttemptID, ClaimID: previous.ClaimID,
		Steps: []StepState{
			{Name: "design", State: StepDone},
			{Name: "build", State: StepPending},
		},
	})
	path := writeItems(t, itemsFile(itemSpec{id: item.ID, dir: dir, workflow: item.Workflow}))
	launcher := &fakeAttemptLauncher{store: attempts}
	wl, err := NewWorkList(&fileBacklog{path: path}, store, launcher, "http://gateway", map[string][]WorkflowStep{
		item.Workflow: {{Name: "design", Instructions: "design"}, {Name: "build", Instructions: "build"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer wl.Close()
	wl.WithAttemptStore(attempts)
	if err := wl.Abort(item.ID); err != nil {
		t.Fatalf("aborting between workflow steps: %v", err)
	}
	wl.mu.Lock()
	state := wl.records[item.ID]
	wl.mu.Unlock()
	if state.State != StateBacklog || state.Step != "build" || state.Steps[0].State != StepDone || state.Steps[1].State != StepPending {
		t.Fatalf("between-step abort state = %+v", state)
	}
}

func TestWorkListRecoveredWorkflowStepIsAssembledOnce(t *testing.T) {
	dir := t.TempDir()
	item := Item{ID: "wf", Workflow: "design-build", Instructions: "brief", Dir: dir}
	base := NewMemoryAttemptStore()
	active, err := base.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: item, Step: "design", StepIndex: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	latest := active.AttemptRecord
	latest.Status = AttemptStatusDone
	latest.State = ItemState{
		State: StateRunning, AttemptID: active.AttemptID, ClaimID: active.ClaimID,
		Steps: []StepState{{Name: "design", State: StepDone}, {Name: "build", State: StepPending}},
	}
	syncStep(&latest.State)
	attempts := &recoveredAttemptStore{
		MemoryAttemptStore: base, active: active.AttemptRecord, latest: latest, body: "recovered design output\n",
	}
	store := newMemStore(t)
	store.seedRecord(item.ID, active.State)
	path := writeItems(t, itemsFile(itemSpec{id: item.ID, dir: dir, workflow: item.Workflow}))
	launcher := &fakeAttemptLauncher{store: base}
	wl, err := NewWorkList(&fileBacklog{path: path}, store, launcher, "http://gateway", map[string][]WorkflowStep{
		item.Workflow: {{Name: "design", Instructions: "design"}, {Name: "build", Instructions: "build"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer wl.Close()
	wl.WithAttemptStore(attempts)
	if err := wl.resumeAttempts(); err != nil {
		t.Fatal(err)
	}
	log, ok, err := wl.Log(item.ID)
	if err != nil || !ok || strings.Count(log, attempts.body) != 1 {
		t.Fatalf("recovered canonical log = %q, ok=%v, err=%v", log, ok, err)
	}
	itemCopy, err := os.ReadFile(ItemLogFile(dir))
	if err != nil || strings.Count(string(itemCopy), attempts.body) != 1 {
		t.Fatalf("recovered item copy = %q, err=%v", itemCopy, err)
	}
	wl.mu.Lock()
	state := wl.records[item.ID]
	wl.mu.Unlock()
	if state.State != StateRunning || state.Step != "build" || state.Steps[0].State != StepDone || state.Steps[1].State != StepPending {
		t.Fatalf("recovered workflow state = %+v", state)
	}
}

func TestWorkListAsyncWorkflowAdvancesAndRecoversWithoutDuplicateLaunch(t *testing.T) {
	dir := t.TempDir()
	path := writeItems(t, itemsFile(itemSpec{id: "wf", dir: dir, workflow: "design-build"}))
	store := newMemStore(t)
	attempts := NewMemoryAttemptStore()
	launcher := &fakeAttemptLauncher{store: attempts}
	workflows := map[string][]WorkflowStep{"design-build": {
		{Name: "design", Instructions: "design"},
		{Name: "build", Instructions: "build"},
	}}
	wl, err := NewWorkList(&fileBacklog{path: path}, store, launcher, "http://gateway", workflows, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer wl.Close()
	wl.WithAttemptStore(attempts).WithFactoryAPIURL("http://factory.test")
	wl.pass(nil)
	if launcher.launches != 1 || launcher.attempts[0].Step != "design" {
		t.Fatalf("first launch = %+v", launcher.attempts)
	}
	completeTestAttempt(t, attempts, launcher.attempts[0], "design transcript\n")
	reapUntil(t, wl, "wf", StateRunning)
	wl.mu.Lock()
	between := cloneItemState(wl.records["wf"])
	wl.mu.Unlock()
	if between.Steps[0].State != StepDone || between.Steps[1].State != StepPending {
		t.Fatalf("between steps = %+v", between)
	}
	wl.pass(nil)
	if launcher.launches != 2 || launcher.attempts[1].Step != "build" {
		t.Fatalf("second launch = %+v", launcher.attempts)
	}
	completeTestAttempt(t, attempts, launcher.attempts[1], "build transcript\n")
	reapUntil(t, wl, "wf", StateDone)
	log, _, err := wl.Log("wf")
	if err != nil || !strings.Contains(log, "design transcript") || !strings.Contains(log, "build transcript") {
		t.Fatalf("workflow log = %q, err=%v", log, err)
	}

	// A new WorkList rejoin the still-active claim without calling Launch or
	// LaunchAttempt. Complete it and verify that the same flight finishes.
	recoveryAttempts := NewMemoryAttemptStore()
	recoveryAttempt, err := recoveryAttempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: Item{ID: "a", Instructions: "do", Dir: dir}, Launch: Item{ID: "a", Instructions: "do", Dir: dir},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := recoveryAttempts.MarkAttemptAccepted(context.Background(), recoveryAttempt.AttemptID, recoveryAttempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	recoveryStore := newMemStore(t)
	recoveryStore.seedRecord("a", ItemState{State: StateRunning, Session: recoveryAttempt.SessionID, AttemptID: recoveryAttempt.AttemptID, ClaimID: recoveryAttempt.ClaimID})
	recoveryPath := writeItems(t, itemsFile(itemSpec{id: "a", instr: "do", dir: dir}))
	recoveryLauncher := &fakeAttemptLauncher{store: recoveryAttempts}
	recovered, err := NewWorkList(&fileBacklog{path: recoveryPath}, recoveryStore, recoveryLauncher, "http://gateway", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	recovered.WithAttemptStore(recoveryAttempts)
	if err := recovered.resumeAttempts(); err != nil {
		t.Fatal(err)
	}
	if recoveryLauncher.launches != 0 {
		t.Fatal("recovery started a duplicate agent")
	}
	completeTestAttempt(t, recoveryAttempts, recoveryAttempt, "recovered transcript\n")
	reapUntil(t, recovered, "a", StateDone)
}
