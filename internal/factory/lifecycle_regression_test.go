package factory

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type regressionMarkerLauncher struct {
	backlog Backlog
	child   Child
	err     error
	calls   int
}

func (l *regressionMarkerLauncher) Launch(item Item, _ string) (Child, string, error) {
	l.calls++
	if err := l.backlog.AskAbort(item.ID); err != nil {
		return nil, "", err
	}
	return l.child, "", l.err
}

func TestRegressionMarkerDuringOrdinaryLaunchDoesNotFailItem(t *testing.T) {
	dir := t.TempDir()
	item := Item{ID: "a", Instructions: "do", Dir: dir}
	path := writeItems(t, itemsFile(itemSpec{id: item.ID, instr: item.Instructions, dir: dir}))
	backlog := &fileBacklog{path: path}
	launcher := &regressionMarkerLauncher{backlog: backlog, err: errors.New("launch failed")}
	wl := &WorkList{
		backlog: backlog, store: newMemStore(t), dispatch: launcher,
		items: []Item{item}, records: map[string]ItemState{}, inflight: map[string]*flight{},
		stopping: map[string]*flight{}, results: make(chan result, 1), log: slog.New(slog.DiscardHandler),
	}
	wl.pass(nil)
	wl.mu.Lock()
	state := wl.records[item.ID].State
	wl.mu.Unlock()
	if state == StateFailed {
		t.Fatalf("marker race became a launch failure: %+v", wl.records[item.ID])
	}
	if launcher.calls != 1 {
		t.Fatalf("launch calls = %d", launcher.calls)
	}
	if ids, err := backlog.PendingAborts(); err != nil || len(ids) != 1 {
		t.Fatalf("marker was not retained: %v, %v", ids, err)
	}
}

type regressionMarkerAttemptLauncher struct {
	*fakeAttemptLauncher
	backlog Backlog
}

func (l *regressionMarkerAttemptLauncher) LaunchAttempt(item Item, logPath string, attempt Attempt) (Child, string, error) {
	l.launches++
	l.attempts = append(l.attempts, attempt)
	if err := l.backlog.AskAbort(item.ID); err != nil {
		return nil, "", err
	}
	return nil, "", errors.New("launch failed behind marker")
}

func TestRegressionMarkerDuringAttemptLaunchRetainsDurableFence(t *testing.T) {
	dir := t.TempDir()
	item := Item{ID: "a", Instructions: "do", Dir: dir}
	path := writeItems(t, itemsFile(itemSpec{id: item.ID, instr: item.Instructions, dir: dir}))
	backlog := &fileBacklog{path: path}
	attempts := NewMemoryAttemptStore()
	launcher := &regressionMarkerAttemptLauncher{fakeAttemptLauncher: &fakeAttemptLauncher{store: attempts}, backlog: backlog}
	wl, err := NewWorkList(backlog, newMemStore(t), launcher, "http://gateway", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer wl.Close()
	wl.WithAttemptStore(attempts).WithFactoryAPIURL("http://factory.test")
	wl.pass(nil)
	wl.mu.Lock()
	state := wl.records[item.ID].State
	wl.mu.Unlock()
	if state == StateFailed {
		t.Fatalf("attempt marker race became StateFailed: %+v", wl.records[item.ID])
	}
	if ids, err := backlog.PendingAborts(); err != nil || len(ids) != 1 {
		t.Fatalf("attempt marker was not retained: %v, %v", ids, err)
	}
}

func TestRegressionLegacyMarkerAdoptedThroughWorkList(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a", Model: "org/m"}
	tbl, attempts := newAttemptTestStore(t, item, nil)
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	const requested = "2026-01-02T03:04:05Z"
	if err := tbl.put(context.Background(), "ns", dynamoRowAbort+item.ID, map[string]types.AttributeValue{
		"id": sAttr(item.ID), "requestedAt": sAttr(requested),
	}); err != nil {
		t.Fatal(err)
	}
	backlog := &dynamoBacklog{w: &dynamoState{tbl: tbl, ns: "ns"}}
	child := newFakeChild(nil, make(chan struct{}))
	done := make(chan struct{})
	close(done)
	fl := &flight{item: item, child: child, done: done, attempt: &attempt}
	wl := &WorkList{
		backlog: backlog, store: newMemStore(t), attempts: attempts,
		items: []Item{item}, records: map[string]ItemState{item.ID: attempt.State},
		inflight: map[string]*flight{item.ID: fl}, stopping: map[string]*flight{},
		log: slog.New(slog.DiscardHandler),
	}
	wl.consumeAborts()
	record, err := attempts.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || record.Status != AttemptStatusAborted {
		t.Fatalf("legacy marker blocked attempt fencing: %+v, %v", record, err)
	}
	if _, found, err := tbl.get(context.Background(), "ns", dynamoRowAbort+item.ID); err != nil || found {
		t.Fatalf("adopted marker was not consumed: found=%v err=%v", found, err)
	}
}

func TestRegressionMemoryPendingStopViewsAreDisjoint(t *testing.T) {
	attempts := NewMemoryAttemptStore()
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := attempts.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	if err := attempts.AbortAttempt(context.Background(), item.ID, attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	active, err := attempts.ActiveAttempts(context.Background())
	if err != nil || len(active) != 0 {
		t.Fatalf("pending stop appeared in active view: %+v, %v", active, err)
	}
	pending, err := attempts.PendingAttemptStops(context.Background())
	if err != nil || len(pending) != 1 || pending[0].AttemptID != attempt.AttemptID {
		t.Fatalf("pending stop view = %+v, %v", pending, err)
	}
}

type regressionUnsupportedWatcher struct {
	*fakeAttemptLauncher
	child *fakeChild
}

func (w *regressionUnsupportedWatcher) WatchAttempt(Item, string, AttemptRecord) (Child, string, error) {
	return w.child, "", nil
}

func TestRegressionRecoveredRecordAndUnsupportedWatcher(t *testing.T) {
	attempts := NewMemoryAttemptStore()
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_recovered"})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := attempts.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	record, err := attempts.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	watcherChild := newFakeChild(nil, make(chan struct{}))
	launcher := &regressionUnsupportedWatcher{fakeAttemptLauncher: &fakeAttemptLauncher{store: attempts}, child: watcherChild}
	store := newMemStore(t)
	wl := &WorkList{
		dispatch: launcher, attempts: attempts, store: store,
		records: map[string]ItemState{item.ID: {State: StateRunning}}, inflight: map[string]*flight{},
		stopping: map[string]*flight{}, results: nil, log: slog.New(slog.DiscardHandler),
	}
	wl.recoverLaunchFenceLocked(item, WorkflowStep{}, record)
	wl.mu.Lock()
	fl := wl.inflight[item.ID]
	if fl == nil {
		fl = wl.stopping[item.ID]
	}
	state := wl.records[item.ID]
	wl.mu.Unlock()
	if fl == nil || fl.stopErr == nil {
		t.Fatalf("unsupported remote watcher was not explicitly fenced: %+v", fl)
	}
	if _, ok := findStopConfirmingChild(fl.child); ok {
		t.Fatal("a plain watcher was fabricated as a remote stop-confirming child")
	}
	if !watcherChild.wasStopped() {
		t.Fatal("the unsupported watcher was left running")
	}
	if state.AttemptID != record.AttemptID || state.ClaimID != record.ClaimID || state.Session != record.SessionID || state.State != StateRunning {
		t.Fatalf("recovered record was not synchronized: %+v", state)
	}
}

type regressionGetErrorStore struct {
	*MemoryAttemptStore
}

func (s *regressionGetErrorStore) GetAttempt(context.Context, string) (AttemptRecord, error) {
	return AttemptRecord{}, errors.New("injected durable read failure")
}

func TestRegressionFinishReadFailureDoesNotWriteTerminalState(t *testing.T) {
	base := NewMemoryAttemptStore()
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := base.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item})
	if err != nil {
		t.Fatal(err)
	}
	attempts := &regressionGetErrorStore{MemoryAttemptStore: base}
	fl := &flight{item: item, attempt: &attempt, done: make(chan struct{})}
	wl := &WorkList{
		attempts: attempts, store: newMemStore(t), records: map[string]ItemState{item.ID: attempt.State},
		inflight: map[string]*flight{item.ID: fl}, stopping: map[string]*flight{},
		log: slog.New(slog.DiscardHandler),
	}
	wl.finish(result{id: item.ID, flight: fl, err: errors.New("child failed")})
	wl.mu.Lock()
	state := wl.records[item.ID].State
	_, active := wl.inflight[item.ID]
	_, stopping := wl.stopping[item.ID]
	wl.mu.Unlock()
	if state == StateFailed || !active && !stopping {
		t.Fatalf("finish failed open on durable read error: state=%q active=%v stopping=%v", state, active, stopping)
	}
}

type regressionStopChild struct {
	done    chan struct{}
	stopErr error
	once    sync.Once
	stopped bool
	mu      sync.Mutex
}

func (c *regressionStopChild) Wait() error {
	<-c.done
	return c.stopErr
}
func (c *regressionStopChild) Stop() {
	c.once.Do(func() {
		c.mu.Lock()
		c.stopped = true
		c.mu.Unlock()
		close(c.done)
	})
}
func (c *regressionStopChild) Kill()              { c.Stop() }
func (c *regressionStopChild) WaitForStop() error { return c.stopErr }

func TestRegressionShutdownDrainsSafeFlightAfterRemoteError(t *testing.T) {
	oldGrace := stopGrace
	stopGrace = 20 * time.Millisecond
	defer func() { stopGrace = oldGrace }()
	attempts := NewMemoryAttemptStore()
	remoteItem := Item{ID: "remote", Instructions: "do", Dir: "./remote"}
	ordinaryItem := Item{ID: "ordinary", Instructions: "do", Dir: "./ordinary"}
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: remoteItem, Launch: remoteItem})
	if err != nil {
		t.Fatal(err)
	}
	if won, err := attempts.TryMarkAttemptInvoking(context.Background(), attempt.AttemptID, attempt.ClaimID); err != nil || !won {
		t.Fatalf("invocation claim = %v, %v", won, err)
	}
	if err := attempts.AbortAttempt(context.Background(), remoteItem.ID, attempt.AttemptID, attempt.ClaimID); err != nil {
		t.Fatal(err)
	}
	remoteChild := &regressionStopChild{done: make(chan struct{}), stopErr: errors.New("remote stop failed")}
	remoteFlight := &flight{item: remoteItem, child: remoteChild, attempt: &attempt}
	ordinaryChild := newFakeChild(nil, make(chan struct{}))
	ordinaryFlight := &flight{item: ordinaryItem, child: ordinaryChild, done: make(chan struct{})}
	results := make(chan result, 1)
	wl := &WorkList{
		attempts: attempts, store: newMemStore(t), records: map[string]ItemState{remoteItem.ID: attempt.State},
		inflight: map[string]*flight{remoteItem.ID: remoteFlight, ordinaryItem.ID: ordinaryFlight},
		stopping: map[string]*flight{}, results: results, log: slog.New(slog.DiscardHandler),
	}
	go func() {
		err := ordinaryChild.Wait()
		close(ordinaryFlight.done)
		results <- result{id: ordinaryItem.ID, flight: ordinaryFlight, err: err}
	}()
	start := time.Now()
	err = wl.shutdown()
	if err == nil || !strings.Contains(err.Error(), "remote stop failed") {
		t.Fatalf("shutdown hid remote stop error: %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("shutdown was not bounded: %v", time.Since(start))
	}
	wl.mu.Lock()
	_, ordinaryActive := wl.inflight[ordinaryItem.ID]
	_, remoteActive := wl.inflight[remoteItem.ID]
	wl.mu.Unlock()
	if ordinaryActive || !remoteActive {
		t.Fatalf("shutdown drained the wrong flights: ordinary=%v remote=%v", ordinaryActive, remoteActive)
	}
}

func TestRegressionShutdownDrainsOrdinaryConfirmingChild(t *testing.T) {
	item := Item{ID: "ordinary", Instructions: "do", Dir: "./ordinary"}
	child := &regressionStopChild{done: make(chan struct{})}
	fl := &flight{item: item, child: child}
	wl := &WorkList{
		store: newMemStore(t), records: map[string]ItemState{item.ID: {State: StateRunning}},
		inflight: map[string]*flight{item.ID: fl}, stopping: map[string]*flight{},
		log: slog.New(slog.DiscardHandler),
	}
	if err := wl.shutdown(); err != nil {
		t.Fatalf("ordinary confirming child was blocked: %v", err)
	}
	wl.mu.Lock()
	_, active := wl.inflight[item.ID]
	wl.mu.Unlock()
	if active || !child.stopped {
		t.Fatalf("ordinary confirming child was not drained: active=%v stopped=%v", active, child.stopped)
	}
}

func TestRegressionPendingIntentOnRemovedRowIsConfirmed(t *testing.T) {
	attempts := NewMemoryAttemptStore()
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	attempt, err := attempts.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_removed"})
	if err != nil {
		t.Fatal(err)
	}
	attempts.mu.Lock()
	record := attempts.records[attempt.AttemptID]
	record.Status = AttemptStatusRemoved
	record.RemoteStopState = AttemptRemoteStopPending
	attempts.records[attempt.AttemptID] = record
	attempts.mu.Unlock()
	launcher := &agentcoreLauncher{attempts: attempts, arn: "arn:test", region: "us-east-1"}
	stopCalls := 0
	launcher.stop = func(context.Context, agentcoreRuntimeStopInvocation) error {
		stopCalls++
		return nil
	}
	if err := launcher.stopAttempt(context.Background(), attempt.AttemptRecord, record); err != nil {
		t.Fatalf("pending intent on removed row was ignored: %v", err)
	}
	latest, err := attempts.GetAttempt(context.Background(), attempt.AttemptID)
	if err != nil || latest.RemoteStopState != AttemptRemoteStopConfirmed || stopCalls != 1 {
		t.Fatalf("removed row was not confirmed: %+v, calls=%d, err=%v", latest, stopCalls, err)
	}
}
