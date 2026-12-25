package factory

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/spinloop-ai/spinloop/internal/workspace"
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

type abortErrorBacklog struct {
	*fileBacklog
	pendingErr error
	takeErr    error
}

func (b *abortErrorBacklog) PendingAborts() ([]string, error) {
	if b.pendingErr != nil {
		return nil, b.pendingErr
	}
	return b.fileBacklog.PendingAborts()
}

func (b *abortErrorBacklog) TakeAbort(id string) error {
	if b.takeErr != nil {
		return b.takeErr
	}
	return b.fileBacklog.TakeAbort(id)
}

type fakeAttemptLauncher struct {
	store       *MemoryAttemptStore
	launches    int
	attempts    []Attempt
	launchItems []Item
	launchErr   error
}

func (f *fakeAttemptLauncher) Launch(Item, string) (Child, string, error) {
	return nil, "", errors.New("ordinary Launch must not be used for an asynchronous attempt")
}

func (f *fakeAttemptLauncher) LaunchAttempt(launchItem Item, _ string, attempt Attempt) (Child, string, error) {
	f.launches++
	f.attempts = append(f.attempts, attempt)
	f.launchItems = append(f.launchItems, launchItem)
	if f.launchErr != nil {
		return nil, "", f.launchErr
	}
	if _, err := f.store.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil {
		return nil, "", err
	}
	return newAgentcoreAttemptChild(attempt.AttemptRecord, f.store), attempt.SessionID, nil
}

func (f *fakeAttemptLauncher) WatchAttempt(_ Item, _ string, record AttemptRecord) (Child, string, error) {
	base := newAgentcoreAttemptChild(record, f.store)
	remote := &remoteAttemptChild{agentcoreAttemptChild: base}
	remote.stopRemote = func(ctx context.Context, current AttemptRecord) error {
		if err := f.store.AbortAttempt(ctx, current.ItemID, current.AttemptID, current.ClaimID); err != nil {
			return err
		}
		_, err := f.store.ConfirmAttemptStop(ctx, current.ItemID, current.AttemptID, current.ClaimID)
		return err
	}
	return remote, record.SessionID, nil
}

type missingCredentialAttemptStore struct {
	*MemoryAttemptStore
}

func (s *missingCredentialAttemptStore) BeginAttempt(ctx context.Context, req AttemptRequest) (Attempt, error) {
	attempt, err := s.MemoryAttemptStore.BeginAttempt(ctx, req)
	if err != nil {
		return Attempt{}, err
	}
	attempt.CredentialRef = ""
	s.mu.Lock()
	record := s.records[attempt.AttemptID]
	record.CredentialRef = ""
	s.records[attempt.AttemptID] = record
	s.mu.Unlock()
	return attempt, nil
}

type watchingFakeAttemptLauncher struct {
	*fakeAttemptLauncher
	watches int
}

func (f *watchingFakeAttemptLauncher) WatchAttempt(_ Item, _ string, record AttemptRecord) (Child, string, error) {
	f.watches++
	return newFakeChild(nil, nil), record.SessionID, nil
}

func TestWorkspaceDecoratorPreservesAttemptWatcher(t *testing.T) {
	inner := &watchingFakeAttemptLauncher{fakeAttemptLauncher: &fakeAttemptLauncher{store: NewMemoryAttemptStore()}}
	wrapped := WithWorkspace(inner, &workspace.LocalStore{}, "", true)
	watcher, ok := wrapped.(AttemptWatcher)
	if !ok {
		t.Fatal("the workspace decorator hid the inner AttemptWatcher capability")
	}
	record := AttemptRecord{AttemptID: "att_watch", ClaimID: "claim_watch", SessionID: "ses_watch"}
	child, session, err := watcher.WatchAttempt(Item{ID: "a", Dir: t.TempDir()}, filepath.Join(t.TempDir(), "attempt.log"), record)
	if err != nil {
		t.Fatal(err)
	}
	if session != record.SessionID || inner.watches != 1 {
		t.Fatalf("watch forwarding = session %q, calls %d", session, inner.watches)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}

	ordinary := WithWorkspace(ordinaryTestLauncher{}, &workspace.LocalStore{}, "", true)
	if _, ok := ordinary.(AttemptWatcher); ok {
		t.Fatal("an ordinary decorated backend was exposed as an AttemptWatcher")
	}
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

type permanentRecoveryAttemptStore struct {
	*MemoryAttemptStore
}

func (f *permanentRecoveryAttemptStore) RecoverAttempt(context.Context, AttemptRecord) (AttemptRecord, bool, error) {
	return AttemptRecord{}, false, &errConflict{msg: "final log identity does not match"}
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

func (f *failingFailAttemptStore) FailAttemptIfClaimed(context.Context, string, string, int64, error) error {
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

func TestWorkListLaunchAttemptReusesActiveSession(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: t.TempDir()}
	attempts := NewMemoryAttemptStore()
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: item, SessionID: "ses_replay_worklist",
	})
	if err != nil {
		t.Fatal(err)
	}
	launcher := &fakeAttemptLauncher{store: attempts}
	wl := &WorkList{
		dispatch: launcher, attempts: attempts, factoryAPIURL: "http://factory.test",
		records: map[string]ItemState{item.ID: {State: StateRunning, Session: attempt.SessionID, AttemptID: attempt.AttemptID, ClaimID: attempt.ClaimID}},
	}
	child, sessionID, returned, err := wl.launchAttempt(item, item, WorkflowStep{}, -1, filepath.Join(t.TempDir(), "replay.log"))
	if err != nil {
		t.Fatal(err)
	}
	if sessionID != attempt.SessionID || returned == nil || !returned.Reused || launcher.attempts[0].SessionID != attempt.SessionID {
		t.Fatalf("replay identity: session=%q returned=%+v launches=%+v", sessionID, returned, launcher.attempts)
	}
	completeTestAttempt(t, attempts, attempt, "done\n")
	_ = child.Wait()
}

func TestWorkListClaimedRecoveryUsesPersistedWorkflowLaunch(t *testing.T) {
	item := Item{ID: "wf", Workflow: "design-build", Instructions: "brief", Dir: t.TempDir()}
	launchItem := item
	launchItem.Instructions = "design\n\nbrief"
	attempts := NewMemoryAttemptStore()
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: launchItem, Step: "design", StepIndex: 0, SessionID: "ses_workflow_recovery",
	})
	if err != nil {
		t.Fatal(err)
	}
	launcher := &fakeAttemptLauncher{store: attempts}
	wl := &WorkList{
		dispatch: launcher, attempts: attempts, store: newMemStore(t), items: []Item{item},
		records:  map[string]ItemState{item.ID: {State: StateRunning, Session: attempt.SessionID, AttemptID: attempt.AttemptID, ClaimID: attempt.ClaimID}},
		inflight: map[string]*flight{}, results: make(chan result, 1), log: slog.New(slog.DiscardHandler),
		workflows: map[string][]WorkflowStep{"design-build": {{Name: "design", Instructions: "design"}, {Name: "build", Instructions: "build"}}},
	}
	if err := wl.resumeClaimedAttempt(attempt.AttemptRecord); err != nil {
		t.Fatal(err)
	}
	if len(launcher.launchItems) != 1 || launcher.launchItems[0].Instructions != launchItem.Instructions {
		t.Fatalf("recovered launch item = %+v", launcher.launchItems)
	}
	completeTestAttempt(t, attempts, attempt, "recovered workflow transcript\n")
	wl.reap()
}

func TestWorkListRecoveryResumesClaimedAttemptOnce(t *testing.T) {
	dir := t.TempDir()
	attempts := NewMemoryAttemptStore()
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: Item{ID: "a", Instructions: "do", Dir: dir}, Launch: Item{ID: "a", Instructions: "do", Dir: dir}, SessionID: "ses_recovered_claim",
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
	if launcher.launches != 1 || launcher.attempts[0].SessionID != "ses_recovered_claim" {
		t.Fatalf("claimed recovery launches = %+v", launcher.attempts)
	}
	completeTestAttempt(t, attempts, attempt, "recovered transcript\n")
	reapUntil(t, wl, "a", StateDone)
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

func TestAttemptChildReportsAbortFenceFailure(t *testing.T) {
	attempts := &failingAbortAttemptStore{MemoryAttemptStore: NewMemoryAttemptStore()}
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	child := newAgentcoreAttemptChild(attempt.AttemptRecord, attempts)
	child.Stop()
	if err := child.Wait(); err == nil || !strings.Contains(err.Error(), "durable abort fence failed") {
		t.Fatalf("abort fence failure was hidden: %v", err)
	}
}

func TestAttemptChildStopsOnPermanentRecoveryConflict(t *testing.T) {
	attempts := &permanentRecoveryAttemptStore{MemoryAttemptStore: NewMemoryAttemptStore()}
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	attempt.ClaimExpiresAt = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	attempts.records[attempt.AttemptID] = attempt.AttemptRecord
	child := newAgentcoreAttemptChild(attempt.AttemptRecord, attempts)
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "identity") {
			t.Fatalf("permanent recovery conflict = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("permanent recovery conflict was retried forever")
	}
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

func TestWorkListLaunchAttemptDoesNotDoubleFencePreInvocationError(t *testing.T) {
	base := NewMemoryAttemptStore()
	attempts := &missingCredentialAttemptStore{MemoryAttemptStore: base}
	launcher, _ := testCustomAgentcoreLauncher(t)
	launcher.WithAttemptStore(attempts)
	item := Item{ID: "a", Instructions: "do", Dir: t.TempDir()}
	wl := &WorkList{
		dispatch: launcher, attempts: attempts, store: newMemStore(t), factoryAPIURL: "http://factory.test",
		records: map[string]ItemState{}, inflight: map[string]*flight{}, results: make(chan result, 1), log: slog.New(slog.DiscardHandler),
	}
	_, _, _, err := wl.launchAttempt(item, item, WorkflowStep{}, -1, filepath.Join(t.TempDir(), "attempt.log"))
	if err == nil {
		t.Fatal("a missing secret reference launched an attempt")
	}
	var fenceErr *attemptFenceError
	if errors.As(err, &fenceErr) {
		t.Fatalf("the same pre-invocation error was fenced twice: %v", err)
	}
	records, getErr := attempts.ActiveAttempts(context.Background())
	if getErr != nil || len(records) != 0 {
		t.Fatalf("pre-invocation attempt was not fenced: %+v, %v", records, getErr)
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

func TestWorkListRecoveredResultDoesNotOverwriteReplacement(t *testing.T) {
	fl := &flight{recovered: true, attempt: &Attempt{AttemptRecord: AttemptRecord{AttemptID: "att_old", ClaimID: "claim_old"}}}
	wl := &WorkList{
		inflight: map[string]*flight{"a": fl},
		records:  map[string]ItemState{"a": {State: StateRunning, AttemptID: "att_new", ClaimID: "claim_new"}},
		log:      slog.New(slog.DiscardHandler),
	}
	wl.finish(result{id: "a", flight: fl})
	if _, ok := wl.inflight["a"]; ok {
		t.Fatal("stale recovered flight remained in flight")
	}
	if got := wl.records["a"].AttemptID; got != "att_new" {
		t.Fatalf("replacement record was overwritten: %+v", wl.records["a"])
	}
}

func TestWorkListOrdinaryResultDoesNotOverwriteReplacement(t *testing.T) {
	fl := &flight{attempt: &Attempt{AttemptRecord: AttemptRecord{AttemptID: "att_old", ClaimID: "claim_old"}}}
	wl := &WorkList{
		inflight: map[string]*flight{"a": fl},
		records:  map[string]ItemState{"a": {State: StateRunning, AttemptID: "att_new", ClaimID: "claim_new"}},
		log:      slog.New(slog.DiscardHandler),
	}
	wl.finish(result{id: "a", flight: fl})
	if _, ok := wl.inflight["a"]; ok {
		t.Fatal("stale ordinary flight remained in flight")
	}
	if got := wl.records["a"].AttemptID; got != "att_new" {
		t.Fatalf("replacement record was overwritten: %+v", wl.records["a"])
	}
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

func TestWorkListShutdownPreservesTerminalFlightAndStopsActiveFlight(t *testing.T) {
	attempts := NewMemoryAttemptStore()
	doneItem := Item{ID: "done", Instructions: "do", Dir: "./done"}
	activeItem := Item{ID: "active", Instructions: "do", Dir: "./active"}
	doneAttempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: doneItem, Launch: doneItem})
	if err != nil {
		t.Fatal(err)
	}
	activeAttempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: activeItem, Launch: activeItem})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := attempts.CompleteAttempt(context.Background(), doneAttempt.AttemptID, doneAttempt.Credential, AttemptCompletion{
		ClaimID: doneAttempt.ClaimID, Status: "done", Result: "finished",
	}); err != nil {
		t.Fatal(err)
	}
	doneRelease := make(chan struct{})
	close(doneRelease)
	activeRelease := make(chan struct{})
	doneChild := newFakeChild(nil, doneRelease)
	activeChild := newFakeChild(nil, activeRelease)
	store := newMemStore(t)
	wl := &WorkList{
		attempts: attempts, store: store, items: []Item{doneItem, activeItem},
		records: map[string]ItemState{doneItem.ID: doneAttempt.State, activeItem.ID: activeAttempt.State},
		results: make(chan result), log: slog.New(slog.DiscardHandler),
	}
	doneFlight := &flight{item: doneItem, child: doneChild, done: make(chan struct{}), attempt: &doneAttempt}
	activeFlight := &flight{item: activeItem, child: activeChild, done: make(chan struct{}), attempt: &activeAttempt}
	wl.inflight = map[string]*flight{doneItem.ID: doneFlight, activeItem.ID: activeFlight}
	for id, fl := range wl.inflight {
		go func(id string, fl *flight) {
			err := fl.child.Wait()
			close(fl.done)
			wl.results <- result{id: id, flight: fl, err: err}
		}(id, fl)
	}
	if err := wl.shutdown(); err != nil {
		t.Fatal(err)
	}
	if doneChild.wasStopped() {
		t.Fatal("the terminal flight was stopped")
	}
	if !activeChild.wasStopped() {
		t.Fatal("the active flight was not stopped")
	}
	wl.mu.Lock()
	doneState := wl.records[doneItem.ID].State
	_, activeRecorded := wl.records[activeItem.ID]
	wl.mu.Unlock()
	if doneState != StateDone || activeRecorded {
		t.Fatalf("shutdown states: done=%q activeRecorded=%v", doneState, activeRecorded)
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

func TestWorkListAbortReadFailureSuppressesAdmission(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	wl := &WorkList{
		backlog: &abortErrorBacklog{pendingErr: errors.New("abort read failed")},
		items:   []Item{item}, records: map[string]ItemState{}, inflight: map[string]*flight{},
		log: slog.New(slog.DiscardHandler),
	}
	suppressed := wl.consumeAborts()
	if !suppressed[item.ID] {
		t.Fatal("an unreadable abort set allowed admission")
	}
}

func TestWorkListAbortConsumeFailureRetainsSuppression(t *testing.T) {
	dir := t.TempDir()
	item := Item{ID: "wf", Workflow: "design-build", Instructions: "brief", Dir: dir}
	path := writeItems(t, itemsFile(itemSpec{id: item.ID, dir: dir, workflow: item.Workflow}))
	if err := RequestAbort(path, item.ID); err != nil {
		t.Fatal(err)
	}
	state := ItemState{State: StateRunning, Steps: []StepState{{Name: "design", State: StepDone}, {Name: "build", State: StepPending}}}
	syncStep(&state)
	backlog := &abortErrorBacklog{fileBacklog: &fileBacklog{path: path}, takeErr: errors.New("abort consume failed")}
	wl := &WorkList{
		backlog: backlog, store: newMemStore(t), attempts: NewMemoryAttemptStore(), items: []Item{item},
		records: map[string]ItemState{item.ID: state}, inflight: map[string]*flight{}, stopping: map[string]*flight{},
		workflows: map[string][]WorkflowStep{item.Workflow: {{Name: "design"}, {Name: "build"}}},
		log:       slog.New(slog.DiscardHandler),
	}
	for pass := 0; pass < 2; pass++ {
		suppressed := wl.consumeAborts()
		if !suppressed[item.ID] {
			t.Fatalf("pass %d allowed admission after abort consume failure", pass)
		}
	}
}

func TestWorkListAbortMarkerBetweenWorkflowStepsReturnsToBacklog(t *testing.T) {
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
	wl.WithAttemptStore(attempts).WithFactoryAPIURL("http://factory.test")
	if err := RequestAbort(path, item.ID); err != nil {
		t.Fatal(err)
	}
	suppressed := wl.consumeAborts()
	if !suppressed[item.ID] {
		t.Fatal("the pass consuming a between-steps abort was not suppressed")
	}
	if pending, err := wl.backlog.PendingAborts(); err != nil || len(pending) != 0 {
		t.Fatalf("abort marker was not consumed: pending=%v err=%v", pending, err)
	}
	wl.mu.Lock()
	state := wl.records[item.ID]
	wl.mu.Unlock()
	if state.State != StateBacklog || state.Step != "build" || state.AttemptID != "" || state.ClaimID != "" {
		t.Fatalf("between-step abort state = %+v", state)
	}
	wl.pass(suppressed)
	if launcher.launches != 0 {
		t.Fatal("the abort-consuming pass admitted the next step")
	}
	wl.pass(nil)
	if launcher.launches != 1 || launcher.attempts[0].Step != "build" {
		t.Fatalf("next-step launches = %+v", launcher.attempts)
	}
	completeTestAttempt(t, attempts, launcher.attempts[0], "built\n")
	reapUntil(t, wl, item.ID, StateDone)
}

func TestWorkListPendingAbortDoesNotBecomeLaunchFailure(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, attempts := newAttemptTestStore(t, item, nil)
	if err := tbl.put(context.Background(), "ns", dynamoRowAbort+item.ID, map[string]types.AttributeValue{
		"id": sAttr(item.ID), "requestedAt": sAttr("2026-01-02T03:04:05Z"),
		"targetAttemptId": sAttr("att_other"), "claimId": sAttr("claim_other"),
	}); err != nil {
		t.Fatal(err)
	}
	launcher := &fakeAttemptLauncher{store: NewMemoryAttemptStore()}
	wl := &WorkList{
		backlog: &dynamoBacklog{w: &dynamoState{tbl: tbl, ns: "ns"}}, store: newMemStore(t),
		dispatch: launcher, attempts: attempts, items: []Item{item}, records: map[string]ItemState{},
		inflight: map[string]*flight{}, stopping: map[string]*flight{}, results: make(chan result, 1), log: slog.New(slog.DiscardHandler),
	}
	wl.pass(nil)
	wl.mu.Lock()
	state := wl.records[item.ID]
	wl.mu.Unlock()
	if state.State == StateFailed {
		t.Fatalf("a pending abort was converted into a launch failure: %+v", state)
	}
	if launcher.launches != 0 {
		t.Fatal("the launcher ran behind a pending abort")
	}
	markers, err := pendingAbortMarkers(wl.backlog)
	if err != nil || len(markers) != 1 {
		t.Fatalf("pending abort marker was consumed: %+v, %v", markers, err)
	}
}

func TestWorkListAbortMarkerRetainsActiveAttemptFence(t *testing.T) {
	dir := t.TempDir()
	item := Item{ID: "wf", Workflow: "design-build", Instructions: "brief", Dir: dir}
	attempts := NewMemoryAttemptStore()
	active, err := attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: item, Step: "design", StepIndex: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	state := ItemState{
		State: StateRunning, AttemptID: active.AttemptID, ClaimID: active.ClaimID,
		Steps: []StepState{{Name: "design", State: StepRunning}, {Name: "build", State: StepPending}},
	}
	syncStep(&state)
	store := newMemStore(t)
	store.seedRecord(item.ID, state)
	path := writeItems(t, itemsFile(itemSpec{id: item.ID, dir: dir, workflow: item.Workflow}))
	if err := RequestAbort(path, item.ID); err != nil {
		t.Fatal(err)
	}
	wl := &WorkList{
		backlog: &fileBacklog{path: path}, store: store, attempts: attempts,
		items: []Item{item}, records: map[string]ItemState{item.ID: state},
		inflight: map[string]*flight{}, stopping: map[string]*flight{},
		workflows: map[string][]WorkflowStep{item.Workflow: {
			{Name: "design", Instructions: "design"}, {Name: "build", Instructions: "build"},
		}},
		log: slog.New(slog.DiscardHandler),
	}
	suppressed := wl.consumeAborts()
	if !suppressed[item.ID] {
		t.Fatal("an active attempt did not suppress the abort-consuming pass")
	}
	if pending, err := wl.backlog.PendingAborts(); err != nil || len(pending) != 1 {
		t.Fatalf("active attempt abort marker was consumed: pending=%v err=%v", pending, err)
	}
	wl.mu.Lock()
	current := wl.records[item.ID]
	wl.mu.Unlock()
	if current.State != StateRunning || current.AttemptID != active.AttemptID || current.ClaimID != active.ClaimID {
		t.Fatalf("active attempt fence was changed: %+v", current)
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
	if won, err := recoveryAttempts.TryMarkAttemptInvoking(context.Background(), recoveryAttempt.AttemptID, recoveryAttempt.ClaimID); err != nil || !won {
		t.Fatalf("recovery invocation claim = %v, %v", won, err)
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

func TestWorkListCrashRecoveryRetriesAbortedRemoteStop(t *testing.T) {
	dir := t.TempDir()
	item := Item{ID: "a", Instructions: "do", Dir: dir}
	path := writeItems(t, itemsFile(itemSpec{id: item.ID, instr: item.Instructions, dir: dir}))
	backlog := &fileBacklog{path: path}
	launcher, _ := testCustomAgentcoreLauncher(t)
	_, attempts := newAttemptTestStore(t, item, nil)
	launcher.WithAttemptStore(attempts)
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: item, SessionID: "ses_crash_stop", FactoryAPIURL: "http://factory.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := attempts.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	// Simulate a crash after the durable abort transaction and marker write,
	// but before StopRuntimeSession or its confirmation was attempted.
	if err := attempts.AbortAttempt(context.Background(), item.ID, attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	if err := backlog.AskAbort(item.ID); err != nil {
		t.Fatal(err)
	}
	record, err := attempts.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || !attemptRemoteStopPending(record) {
		t.Fatalf("abort did not persist a pending remote stop: %+v, %v", record, err)
	}
	var stopCalls atomic.Int32
	launcher.stop = func(context.Context, agentcoreRuntimeStopInvocation) error {
		if stopCalls.Add(1) == 1 {
			return errors.New("stop refused")
		}
		return nil
	}
	launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		t.Fatal("recovery invoked the runtime again")
		return agentcoreRuntimeAcceptance{}, nil
	}
	recovered, err := NewWorkList(backlog, newMemStore(t), launcher, "http://gateway", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	recovered.WithAttemptStore(attempts)
	if err := recovered.resumeAttempts(); err != nil {
		t.Fatal(err)
	}
	recovered.mu.Lock()
	fl := recovered.stopping[item.ID]
	recovered.mu.Unlock()
	if fl == nil {
		t.Fatal("the aborted attempt was not reattached as a stopping flight")
	}
	waiter, ok := findStopConfirmingChild(fl.child)
	if !ok {
		t.Fatal("recovered aborted attempt has no stop-confirming child")
	}
	if err := waiter.WaitForStop(); err == nil || !strings.Contains(err.Error(), "stop refused") {
		t.Fatalf("first recovered stop = %v, want refusal", err)
	}
	select {
	case <-fl.done:
	case <-time.After(time.Second):
		t.Fatal("recovered watcher did not end after the first stop")
	}
	if ids, err := backlog.PendingAborts(); err != nil || len(ids) != 1 {
		t.Fatalf("failed stop consumed the abort marker: ids=%v err=%v", ids, err)
	}
	if suppressed := recovered.consumeAborts(); !suppressed[item.ID] {
		t.Fatal("the retry pass did not suppress admission")
	}
	if ids, err := backlog.PendingAborts(); err != nil || len(ids) != 0 {
		t.Fatalf("confirmed stop retained the abort marker: ids=%v err=%v", ids, err)
	}
	record, err = attempts.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || record.RemoteStopState != AttemptRemoteStopConfirmed {
		t.Fatalf("stop was not durably confirmed: %+v, %v", record, err)
	}
	if stopCalls.Load() < 2 {
		t.Fatalf("stop retries = %d, want at least 2", stopCalls.Load())
	}
	recovered.reap()
}

func TestWorkListRecoveryReattachesRemoteStopConfirmingChild(t *testing.T) {
	dir := t.TempDir()
	item := Item{ID: "a", Instructions: "do", Dir: dir}
	attemptsStore := newMemStore(t)
	attemptsStore.seedRecord(item.ID, ItemState{State: StateRunning})
	path := writeItems(t, itemsFile(itemSpec{id: item.ID, instr: item.Instructions, dir: dir}))
	launcher, attempts := testCustomAgentcoreLauncher(t)
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: item, SessionID: "ses_ambiguous_recovery", FactoryAPIURL: "http://factory.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := attempts.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	if err := attempts.MarkAttemptAccepted(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	attemptsStore.seedRecord(item.ID, attempt.State)
	launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		t.Fatal("ambiguous recovery invoked the runtime again")
		return agentcoreRuntimeAcceptance{}, nil
	}
	launcher.stop = func(context.Context, agentcoreRuntimeStopInvocation) error { return nil }
	// The workspace decorator does not forward WatchAttempt itself; recovery
	// must still find the inner AgentCore watcher.
	wrapped := &workspaceLauncher{inner: launcher}
	wl, err := NewWorkList(&fileBacklog{path: path}, attemptsStore, wrapped, "http://gateway", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer wl.Close()
	wl.WithAttemptStore(attempts)
	if err := wl.resumeAttempts(); err != nil {
		t.Fatal(err)
	}
	wl.mu.Lock()
	fl := wl.inflight[item.ID]
	wl.mu.Unlock()
	if fl == nil {
		t.Fatal("ambiguous invocation was not reattached")
	}
	if _, ok := findStopConfirmingChild(fl.child); !ok {
		t.Fatal("ambiguous recovery returned a plain watcher instead of a remote child")
	}
	if err := wl.Abort(item.ID); err != nil {
		t.Fatalf("stopping the recovered remote child: %v", err)
	}
	record, err := attempts.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || record.RemoteStopState != AttemptRemoteStopConfirmed {
		t.Fatalf("recovered child did not confirm its stop: %+v, %v", record, err)
	}
}

func TestWorkListDynamoWorkflowAbortRecoveryConfirmsBeforeMarkerConsumption(t *testing.T) {
	dir := t.TempDir()
	item := Item{ID: "wf", Workflow: "design-build", Instructions: "brief", Dir: dir}
	workflows := map[string][]WorkflowStep{"design-build": {
		{Name: "design", Instructions: "design"}, {Name: "build", Instructions: "build"},
	}}
	tbl, attempts := newAttemptTestStore(t, item, workflows)
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: item, Step: "design", StepIndex: 0, SessionID: "ses_dynamo_workflow_stop", FactoryAPIURL: "http://factory.test", Workflows: workflows,
	})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := attempts.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	if err := attempts.AbortAttempt(context.Background(), item.ID, attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	state := &dynamoState{tbl: tbl, ns: "ns"}
	store := &dynamoStore{w: state, attempts: attempts, scratch: t.TempDir()}
	backlog := &dynamoBacklog{w: state}
	if err := recoverStore(store); err != nil {
		t.Fatalf("opening shared state with a pending remote stop: %v", err)
	}
	launcher, _ := testCustomAgentcoreLauncher(t)
	launcher.WithAttemptStore(attempts)
	launcher.stop = func(context.Context, agentcoreRuntimeStopInvocation) error { return nil }
	launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		t.Fatal("workflow recovery invoked the runtime again")
		return agentcoreRuntimeAcceptance{}, nil
	}
	wl, err := NewWorkList(backlog, store, launcher, "http://gateway", workflows, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer wl.Close()
	wl.mu.Lock()
	fl := wl.stopping[item.ID]
	wl.mu.Unlock()
	if fl == nil {
		t.Fatal("workflow abort was not reattached for recovery")
	}
	waiter, ok := findStopConfirmingChild(fl.child)
	if !ok {
		t.Fatal("workflow recovery returned a plain watcher")
	}
	if err := waiter.WaitForStop(); err != nil {
		t.Fatalf("initial workflow stop: %v", err)
	}
	select {
	case <-fl.done:
	case <-time.After(time.Second):
		t.Fatal("workflow watcher did not end after stop confirmation")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		record, getErr := attempts.GetAttempt(context.Background(), attempt.AttemptID)
		if getErr != nil {
			t.Fatal(getErr)
		}
		if record.RemoteStopState == AttemptRemoteStopConfirmed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("workflow remote stop was not confirmed: %+v", record)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if suppressed := wl.consumeAborts(); !suppressed[item.ID] {
		t.Fatal("the confirmed workflow abort did not suppress admission")
	}
	if _, found, err := tbl.get(context.Background(), "ns", dynamoRowAbort+item.ID); err != nil || found {
		t.Fatalf("confirmed workflow abort marker remains: found=%v err=%v", found, err)
	}
	row, found, err := tbl.get(context.Background(), "ns", dynamoRowState+item.ID)
	if err != nil || !found {
		t.Fatalf("workflow state row was lost after confirmation: found=%v err=%v", found, err)
	}
	var current ItemState
	if err := json.Unmarshal([]byte(attrStr(row, "doc")), &current); err != nil {
		t.Fatal(err)
	}
	if current.State != StateBacklog || current.Session != "" {
		t.Fatalf("workflow state after confirmed abort = %+v", current)
	}
}

func TestWorkListShutdownDrainsOrdinaryStoppingFlight(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	child := newFakeChild(nil, make(chan struct{}))
	fl := &flight{item: item, child: child, done: make(chan struct{})}
	wl := &WorkList{
		store: newMemStore(t), records: map[string]ItemState{}, inflight: map[string]*flight{},
		stopping: map[string]*flight{item.ID: fl}, results: make(chan result, 1), log: slog.New(slog.DiscardHandler),
	}
	go func() {
		err := child.Wait()
		close(fl.done)
		wl.results <- result{id: item.ID, flight: fl, err: err}
	}()
	if err := wl.shutdown(); err != nil {
		t.Fatal(err)
	}
	if !child.wasStopped() {
		t.Fatal("ordinary stopping child was not stopped")
	}
	wl.mu.Lock()
	defer wl.mu.Unlock()
	if len(wl.stopping) != 0 || len(wl.inflight) != 0 {
		t.Fatalf("ordinary stopping flight was stranded: stopping=%d inflight=%d", len(wl.stopping), len(wl.inflight))
	}
}

func TestWorkListShutdownDrainsTerminalStoppingAttempt(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempts := NewMemoryAttemptStore()
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := attempts.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{ClaimID: attempt.ClaimID, Status: "done", Result: "finished"}); err != nil {
		t.Fatal(err)
	}
	child := newFakeChild(nil, make(chan struct{}))
	fl := &flight{item: item, child: child, done: make(chan struct{}), attempt: &attempt}
	store := newMemStore(t)
	store.seedRecord(item.ID, attempt.State)
	wl := &WorkList{
		store: store, attempts: attempts, records: map[string]ItemState{item.ID: attempt.State},
		inflight: map[string]*flight{}, stopping: map[string]*flight{item.ID: fl}, results: make(chan result, 1), log: slog.New(slog.DiscardHandler),
	}
	go func() {
		err := child.Wait()
		close(fl.done)
		wl.results <- result{id: item.ID, flight: fl, err: err}
	}()
	if err := wl.shutdown(); err != nil {
		t.Fatal(err)
	}
	wl.mu.Lock()
	defer wl.mu.Unlock()
	if len(wl.stopping) != 0 || len(wl.inflight) != 0 {
		t.Fatalf("terminal stopping attempt was stranded: stopping=%d inflight=%d", len(wl.stopping), len(wl.inflight))
	}
	if wl.records[item.ID].State != StateDone {
		t.Fatalf("terminal durable outcome was lost: %+v", wl.records[item.ID])
	}
}

func TestWorkListShutdownKeepsAbortedUnconfirmedAttemptFenced(t *testing.T) {
	dir := t.TempDir()
	item := Item{ID: "a", Instructions: "do", Dir: dir}
	path := writeItems(t, itemsFile(itemSpec{id: item.ID, instr: item.Instructions, dir: dir}))
	backlog := &fileBacklog{path: path}
	launcher, attempts := testCustomAgentcoreLauncher(t)
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: item, SessionID: "ses_shutdown_unconfirmed", FactoryAPIURL: "http://factory.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := attempts.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	if err := attempts.AbortAttempt(context.Background(), item.ID, attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	if err := backlog.AskAbort(item.ID); err != nil {
		t.Fatal(err)
	}
	child, _, err := launcher.WatchAttempt(item, filepath.Join(dir, "attempt.log"), attempt.AttemptRecord)
	if err != nil {
		t.Fatal(err)
	}
	var stopCalls atomic.Int32
	launcher.stop = func(context.Context, agentcoreRuntimeStopInvocation) error {
		if stopCalls.Add(1) == 1 {
			return errors.New("stop still running")
		}
		return nil
	}
	stateStore := newMemStore(t)
	stateStore.seedRecord(item.ID, attempt.State)
	fl := &flight{item: item, child: child, done: make(chan struct{}), attempt: &attempt}
	wl := &WorkList{
		backlog: backlog, store: stateStore, dispatch: launcher, attempts: attempts,
		items: []Item{item}, records: map[string]ItemState{item.ID: attempt.State},
		inflight: map[string]*flight{item.ID: fl}, stopping: map[string]*flight{},
		results: make(chan result), log: slog.New(slog.DiscardHandler),
	}
	go func() {
		err := child.Wait()
		close(fl.done)
		wl.results <- result{id: item.ID, flight: fl, err: err}
	}()
	if err := wl.shutdown(); err == nil || !strings.Contains(err.Error(), "stop still running") {
		t.Fatalf("shutdown ignored an unconfirmed remote stop: %v", err)
	}
	wl.mu.Lock()
	_, stillInflight := wl.inflight[item.ID]
	_, stillRecorded := wl.records[item.ID]
	wl.mu.Unlock()
	if !stillInflight || !stillRecorded {
		t.Fatal("failed shutdown released the attempt admission fence")
	}
	if ids, err := backlog.PendingAborts(); err != nil || len(ids) != 1 {
		t.Fatalf("failed shutdown consumed the marker: ids=%v err=%v", ids, err)
	}
	if err := wl.shutdown(); err != nil {
		t.Fatalf("retrying shutdown after stop confirmation: %v", err)
	}
	if ids, err := backlog.PendingAborts(); err != nil || len(ids) != 0 {
		t.Fatalf("confirmed shutdown retained the marker: ids=%v err=%v", ids, err)
	}
	record, err := attempts.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || record.RemoteStopState != AttemptRemoteStopConfirmed {
		t.Fatalf("shutdown did not confirm the stop: %+v, %v", record, err)
	}
}

func TestWorkListLiveExpiryUsesRemoteStopConfirmation(t *testing.T) {
	dir := t.TempDir()
	item := Item{ID: "a", Instructions: "do", Dir: dir}
	stateStore := newMemStore(t)
	path := writeItems(t, itemsFile(itemSpec{id: item.ID, instr: item.Instructions, dir: dir}))
	backlog := &fileBacklog{path: path}
	launcher, attempts := testCustomAgentcoreLauncher(t)
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: item, SessionID: "ses_live_expiry", FactoryAPIURL: "http://factory.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := attempts.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	if err := attempts.MarkAttemptAccepted(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	attempts.mu.Lock()
	expired := attempts.records[attempt.AttemptID]
	expired.ClaimExpiresAt = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	attempts.records[attempt.AttemptID] = expired
	attempts.mu.Unlock()
	stateStore.seedRecord(item.ID, expired.State)
	var stopCalls atomic.Int32
	launcher.stop = func(context.Context, agentcoreRuntimeStopInvocation) error {
		stopCalls.Add(1)
		return nil
	}
	child, _, err := launcher.WatchAttempt(item, filepath.Join(dir, "attempt.log"), expired)
	if err != nil {
		t.Fatal(err)
	}
	fl := &flight{item: item, child: child, done: make(chan struct{}), attempt: &attempt, recovered: true}
	wl := &WorkList{
		backlog: backlog, store: stateStore, dispatch: launcher, attempts: attempts,
		items: []Item{item}, records: map[string]ItemState{item.ID: expired.State},
		inflight: map[string]*flight{item.ID: fl}, stopping: map[string]*flight{},
		results: make(chan result, 1), log: slog.New(slog.DiscardHandler),
	}
	go func() {
		err := child.Wait()
		close(fl.done)
		wl.results <- result{id: item.ID, flight: fl, err: err}
	}()

	wl.reconcileExpiredAttemptStops()
	if pending, err := backlog.PendingAborts(); err != nil || len(pending) != 1 {
		t.Fatalf("live expiry did not retain an abort marker: pending=%v err=%v", pending, err)
	}
	wl.consumeAborts()
	record, err := attempts.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if record.RemoteStopState != AttemptRemoteStopConfirmed || record.Status != AttemptStatusAborted {
		t.Fatalf("live expiry stop was not confirmed: %+v", record)
	}
	if stopCalls.Load() == 0 {
		t.Fatal("live expiry did not call StopRuntimeSession")
	}
	if pending, err := backlog.PendingAborts(); err != nil || len(pending) != 0 {
		t.Fatalf("confirmed live-expiry abort marker was retained: pending=%v err=%v", pending, err)
	}
	wl.mu.Lock()
	_, stillStopping := wl.stopping[item.ID]
	wl.mu.Unlock()
	if stillStopping {
		t.Fatal("confirmed live-expiry stop retained its admission fence")
	}
}

func TestWorkListExpiryRecoveryStopsLiveRemoteInsteadOfFailing(t *testing.T) {
	dir := t.TempDir()
	item := Item{ID: "a", Instructions: "do", Dir: dir}
	stateStore := newMemStore(t)
	path := writeItems(t, itemsFile(itemSpec{id: item.ID, instr: item.Instructions, dir: dir}))
	launcher, attempts := testCustomAgentcoreLauncher(t)
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: item, SessionID: "ses_expired_live", FactoryAPIURL: "http://factory.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := attempts.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	attempts.mu.Lock()
	expired := attempts.records[attempt.AttemptID]
	expired.ClaimExpiresAt = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	attempts.records[attempt.AttemptID] = expired
	attempts.mu.Unlock()
	stateStore.seedRecord(item.ID, expired.State)
	var stopCalls atomic.Int32
	launcher.stop = func(context.Context, agentcoreRuntimeStopInvocation) error {
		stopCalls.Add(1)
		return nil
	}
	launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		t.Fatal("expiry recovery invoked the runtime again")
		return agentcoreRuntimeAcceptance{}, nil
	}
	wl, err := NewWorkList(&fileBacklog{path: path}, stateStore, launcher, "http://gateway", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer wl.Close()
	wl.WithAttemptStore(attempts)
	if err := wl.resumeAttempts(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		record, getErr := attempts.GetAttempt(context.Background(), attempt.AttemptID)
		if getErr != nil {
			t.Fatal(getErr)
		}
		if record.RemoteStopState == AttemptRemoteStopConfirmed {
			if record.Status == AttemptStatusFailed {
				t.Fatalf("expiry recovery failed the live remote claim: %+v", record)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("remote stop was not confirmed: %+v", record)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if stopCalls.Load() == 0 {
		t.Fatal("expiry recovery did not request a remote stop")
	}
	if err := wl.shutdown(); err != nil {
		t.Fatalf("shutting down the confirmed recovered stop: %v", err)
	}
}
