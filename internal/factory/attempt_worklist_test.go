package factory

import (
	"context"
	"errors"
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
	store    *MemoryAttemptStore
	launches int
	attempts []Attempt
}

func (f *fakeAttemptLauncher) Launch(Item, string) (Child, string, error) {
	return nil, "", errors.New("ordinary Launch must not be used for an asynchronous attempt")
}

func (f *fakeAttemptLauncher) LaunchAttempt(_ Item, _ string, attempt Attempt) (Child, string, error) {
	f.launches++
	f.attempts = append(f.attempts, attempt)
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
