package factory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/spinloop-ai/spinloop/internal/workflowrepo"
)

// flight is one in-flight item: the item, its child, and the done channel
// the child's wait closes when the agent ends. A workflow item's flight
// also carries the step it runs: the definition of the step the launch
// carries — its prompt the launch's prompt, its name the record's
// step and its log's name. Zero where the item names no workflow.
type flight struct {
	item      Item
	child     Child
	done      chan struct{}
	stepDef   WorkflowStep
	attempt   *Attempt
	recovered bool
	// stopErr is an explicit unsupported-stop or recovery fence. A plain
	// durable watcher may be retained for observation, but it must never be
	// treated as proof that a remote session stopped.
	stopErr error
	// completed retains a result consumed while a shutdown fence is still
	// blocked, so a retry can reconcile it directly instead of awaiting it twice.
	completed *result
}

// WorkList is the work the factory is working: the backlog's items, in
// order, the run's record for each, the children the run has launched,
// and the store the records and the logs live in — under one lock, so
// the run's pass and the work list API's operations are functions on the
// same state and cannot race each other over it. The backlog and the
// store are the state's seams: the run works the same list whether it
// stands beside the items file or in one namespace of a table.
type WorkList struct {
	mu      sync.Mutex
	abortMu sync.Mutex

	backlog       Backlog
	store         Store
	dispatch      Launcher
	attempts      AttemptStore
	factoryAPIURL string
	gateway       string
	log           *slog.Logger

	// The degraded state has its own lock, so the API's /health never waits
	// on the work-list mutex — which a launch or a store write holds. Set by
	// the run loop (the startup check included), read by finish and
	// finishStepLocked to attribute an agent's error to the outage.
	gatewayMu        sync.Mutex
	gatewayDownSince time.Time
	gatewayDownErr   error

	// workflows are the definitions read from workflows.yaml at startup and
	// held for the run: an item naming a workflow runs the steps these
	// define, in their order. An edit to the definitions file takes effect
	// on a restart. Nil where no workflows.yaml stands where the run looks.
	workflows        map[string][]WorkflowStep
	workflowResolver WorkflowResolver
	contextResolver  ContextResolver
	contexts         map[string]*ContextManifest
	defaultWorkflow  string

	// workflowInputs retains the definition identity that produced recorded
	// step progress. It is deliberately separate from StepState's public
	// lifecycle shape. Process-local stores may retain legacy name-only
	// records; durable stores require a snapshot or an explicit migration error.
	workflowInputs              map[string]workflowDefinitionSnapshot
	workflowInputsDirty         bool
	workflowInputsDeleted       map[string]bool
	workflowInputsAtomicDeleted map[string]bool

	// baseDir is factory.yaml's own baseDir — see dispatchConfig's field of
	// the same name. Remove's own cleanup needs it to resolve an item's
	// directory the same way a launch already does.
	baseDir string

	// models is the run's model rules — factory.yaml's default and what
	// the backend can speak per item. Every intake of items resolves
	// through them, so the launch plan, the board and the logs all say
	// the one name the run will actually use.
	models ModelRules

	// written is each item's model as authored: a resolved default must
	// never leak into the items file, so the file's rewrites speak the
	// authored word — and an item authored model-less keeps following
	// whatever default a later run sets.
	written map[string]string

	items    []Item
	records  map[string]ItemState
	inflight map[string]*flight
	results  chan result

	// limits is the pace the run works its backlog at — the run's own
	// config's, resolved with the command's flag. Set when the run starts;
	// nil means no declared limit.
	limits *Concurrency

	// stopping holds the detached flight of an item the API's Abort or the
	// abort-marker path is waiting on. Detaching drops the item from inflight
	// and records immediately (finish must not overwrite the abort's outcome
	// once the old agent's wait resolves), while stopping keeps the id out of
	// admission until the old agent has actually ended. The flight is retained
	// so a later abort request can retry an unconfirmed remote stop.
	stopping map[string]*flight
}

// NewWorkList reads the work a run works from: the backlog's items, the
// record the store keeps, factory.yaml's workflow definitions. The
// store's lease or lock is the one it took opening.
func NewWorkList(backlog Backlog, store Store, dispatch Launcher, gateway string, workflows map[string][]WorkflowStep, log *slog.Logger, resolvers ...ContextResolver) (*WorkList, error) {
	var contextResolver ContextResolver
	if len(resolvers) > 0 {
		contextResolver = resolvers[0]
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	items, err := backlog.Load()
	if err != nil {
		return nil, err
	}
	records, err := store.Load()
	if err != nil {
		return nil, err
	}
	defaultWorkflow := ""
	if b, ok := backlog.(interface{ DefaultWorkflow() string }); ok {
		defaultWorkflow = b.DefaultWorkflow()
	}
	workflows, workflowResolver, err := resolveWorkflowReferencesWithDefault(items, workflows, defaultWorkflow, nil)
	if err != nil {
		return nil, err
	}
	workflowIDs := make([]string, 0, len(items))
	for _, item := range items {
		workflowIDs = append(workflowIDs, item.ID)
	}
	workflowInputs, err := loadWorkflowInputsForStore(store, workflowIDs...)
	if err != nil {
		return nil, err
	}
	wl := &WorkList{
		backlog:                     backlog,
		store:                       store,
		dispatch:                    dispatch,
		gateway:                     gateway,
		log:                         log,
		workflows:                   workflows,
		workflowResolver:            workflowResolver,
		contextResolver:             contextResolver,
		contexts:                    map[string]*ContextManifest{},
		defaultWorkflow:             defaultWorkflow,
		workflowInputs:              cloneWorkflowInputs(workflowInputs),
		workflowInputsDeleted:       map[string]bool{},
		workflowInputsAtomicDeleted: map[string]bool{},
		items:                       items,
		written:                     authoredModels(items),
		records:                     records,
		inflight:                    map[string]*flight{},
		results:                     make(chan result),
		stopping:                    map[string]*flight{},
	}
	if err := wl.validateWorkflowInputsForRecovery(); err != nil {
		return nil, err
	}
	if provider, ok := store.(AttemptStoreProvider); ok && provider.AttemptStore() != nil {
		wl.attempts = provider.AttemptStore()
		if configurable, ok := wl.attempts.(interface {
			WithWorkflows(map[string][]WorkflowStep) *DynamoAttemptStore
		}); ok {
			configurable.WithWorkflows(workflows)
		}
		if configurable, ok := wl.attempts.(interface {
			WithContextResolver(ContextResolver) *DynamoAttemptStore
		}); ok {
			configurable.WithContextResolver(contextResolver)
		}
	}
	if err := wl.resumeAttempts(); err != nil {
		return nil, err
	}
	return wl, nil
}

// validateWorkflowInputsForRecovery prevents an active durable attempt from
// being reattached after its workflow input changed. Between-step records are
// checked at admission, where the item can be failed without stopping other
// backlog work.
func (w *WorkList) validateWorkflowInputsForRecovery() error {
	if !workflowInputsDurable(w.store) {
		return nil
	}
	for id, state := range w.records {
		if state.State != StateRunning || state.AttemptID == "" || len(state.Steps) == 0 {
			continue
		}
		item, found := w.itemByIDLocked(id)
		if !found || item.Workflow == "" {
			continue
		}
		defs, defined := w.workflows[item.Workflow]
		if !defined {
			continue
		}
		snapshot, hasSnapshot := w.workflowInputs[id]
		if dynamo, ok := w.store.(*dynamoStore); ok {
			ds := NewDynamoDurableState(dynamo.w.tbl, dynamo.w.ns, nil, DurableStateOptions{Workflows: w.workflows})
			recovered, err := ds.intentWorkflowSnapshot(context.Background(), id, state.AttemptID)
			if err != nil {
				return err
			}
			if recovered != nil {
				if hasSnapshot && !sameWorkflowDefinitionSnapshot(snapshot, *recovered) {
					return fmt.Errorf("item %q has conflicting durable workflow definition snapshots", id)
				}
				snapshot = cloneWorkflowDefinitionSnapshot(*recovered)
				hasSnapshot = true
			}
		}
		if !hasSnapshot {
			return legacyWorkflowSnapshotError(id)
		}
		if !snapshot.matches(item.Workflow, defs) {
			return fmt.Errorf("item %q's workflow %q definition changed under its recorded step progress (step name, kind, or input)", id, item.Workflow)
		}
	}
	return nil
}

// WithBaseDir sets factory.yaml's own baseDir — see dispatchConfig's
// baseDir field. Unset (empty) means unchanged behavior.
func (w *WorkList) WithBaseDir(dir string) *WorkList {
	w.baseDir = dir
	return w
}

// WithContextResolver supplies the operator's context.yaml registry for
// workflow context selection. A nil resolver leaves no-context launches
// unchanged and makes context-enabled launches fail explicitly.
func (w *WorkList) WithContextResolver(resolver ContextResolver) *WorkList {
	w.contextResolver = resolver
	w.contexts = map[string]*ContextManifest{}
	if configurable, ok := w.attempts.(interface {
		WithContextResolver(ContextResolver) *DynamoAttemptStore
	}); ok {
		configurable.WithContextResolver(resolver)
	}
	return w
}

// WithDefaultWorkflow sets factory.yaml's workflow.default and resolves its
// definition without adding it to any authored item. An empty value restores
// the no-default behaviour.
func (w *WorkList) WithDefaultWorkflow(defaultWorkflow string) (*WorkList, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	resolved, resolver, err := resolveWorkflowReferencesWithDefault(nil, w.workflows, defaultWorkflow, w.workflowResolver)
	if err != nil {
		return nil, err
	}
	w.workflows = resolved
	w.workflowResolver = resolver
	w.defaultWorkflow = defaultWorkflow
	return w, nil
}

// WithModelRules sets the run's model rules — factory.yaml's default and
// what the backend can speak per item — and resolves the backlog read so
// far through them: from here every view the run holds speaks the one
// name the launch will use, warnings aside are said out loud, and an item
// neither it nor the file can name is refused before it is worked.
func (w *WorkList) WithModelRules(r ModelRules) (*WorkList, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.models = r
	if err := w.resolveItems(w.items); err != nil {
		return nil, err
	}
	return w, nil
}

// resolveItems applies the run's rules to each item in turn, stamping
// the effective model into the run's view and telling the log whenever
// the answer did not come from the item's own words. The slice is the
// run's own fresh read; no lock it does not already have.
func (w *WorkList) resolveItems(items []Item) error {
	for i := range items {
		warn, err := w.models.resolve(&items[i])
		if err != nil {
			return err
		}
		if warn != "" {
			w.log.Warn(warn)
		}
	}
	return nil
}

// authoredModels records each item's model as the file wrote it, the
// words the file's rewrites will speak again.
func authoredModels(items []Item) map[string]string {
	m := make(map[string]string, len(items))
	for _, it := range items {
		m[it.ID] = it.Model
	}
	return m
}

// fileItemOf is the item's file form with its authored model — the run's
// resolved default never leaks into the file, which stays the authored
// backlog a changed default can still take effect on.
func (w *WorkList) fileItemOf(it Item) fileItem {
	f := fileItemFromItem(it)
	if raw, ok := w.written[it.ID]; ok {
		f.Model = raw
	}
	return f
}

// Close releases the store's hold on the items file.
func (w *WorkList) Close() { w.store.Close() }

// run is the loop: the gateway's health check, the items file's re-read,
// the admission under the run's own declared limits, the reap of the
// finished, and the save — until the context ends. A gateway that stops
// answering, at startup or on a pass, degrades the run instead of ending
// it: admission pauses with a warning naming the gateway, the running
// agents are left alone, and admission resumes by itself when the gateway
// answers — unless the run's patience is outlasted, which ends the run the
// clean way, its agents stopped and their items back in the backlog. The
// clean interrupt stops the agents and re-queues their items.
func (w *WorkList) run(ctx context.Context, cfg Config) error {
	tick := cfg.Tick
	if tick <= 0 {
		tick = tickInterval
	}
	w.mu.Lock()
	w.limits = cfg.Concurrency
	w.mu.Unlock()

	// The startup check joins the same degraded contract as the passes: a
	// gateway that does not answer yet is a warning and a wait, not an
	// exit — the banner and the API stand, and nothing is admitted.
	if err := cfg.Health.Healthy(ctx); err != nil {
		if ctx.Err() != nil {
			// The interrupt arrived before the first pass: nothing is in
			// flight, so the clean end is to end.
			return nil
		}
		w.degrade(err)
	}

	for {
		// An expired ambiguous remote claim must not wait for a factory restart.
		// Feed it through the durable abort path before the health-checked reap
		// below, which preserves the outage attribution of main's run loop.
		w.reconcileExpiredAttemptStops()

		suppressed := w.consumeAborts()

		// Hold the lease for another pass before the health check, which
		// can be slow: a lease lost is a second factory that now sees this
		// work as its own backlog to work: one of the two must stop, and
		// it is the one that lost — it ends the way a clean interrupt
		// does, and the error says so.
		if err := w.store.Renew(); err != nil {
			w.shutdown()
			return err
		}

		// The health check precedes the reap: an agent that ends in error
		// is attributed against the gateway's state at the top of the
		// pass, so a failure that arrives with the outage is the outage's,
		// not the item's.
		healthy := true
		if err := cfg.Health.Healthy(ctx); err != nil {
			if ctx.Err() != nil {
				// The check failed because the interrupt cancelled it, not
				// because the gateway went away: take the clean end.
				return w.shutdown()
			}
			// The gateway the run dispatches to is gone: degrade — admit
			// nothing new, leave the running agents alone.
			w.degrade(err)
			healthy = false
		}

		// Patience is enforced on every pass while degraded, on the way
		// out as well as the way in: a recovery that arrives after the
		// bound does not rescue the run.
		if cfg.GatewayPatience > 0 {
			if since, down, cause := w.gatewayState(); down {
				if elapsed := time.Since(since); elapsed > cfg.GatewayPatience {
					w.shutdown()
					return fmt.Errorf("the gateway %s has not answered for %s: %v",
						w.gateway, elapsed, cause)
				}
			}
		}

		// Reap before recovering: an error reaped in the pass that first
		// sees the gateway answer still belongs to the outage it died in.
		// shutdown reaps as well, so no pass ever ends the run with a
		// finished child's result still waiting.
		w.reap()

		if healthy {
			w.recover()
		}

		if err := w.refreshItems(); err != nil {
			// The run is ending: stop the agents it launched rather than
			// leaving them — and their result waiters — behind.
			w.shutdown()
			return err
		}

		if healthy {
			w.pass(suppressed)
		}

		w.save()

		select {
		case <-ctx.Done():
			return w.shutdown()
		case <-time.After(tick):
		}
	}
}

// degrade marks the run degraded: the gateway stopped answering. The first
// failure of an outage sets gatewayDownSince and logs the warning; later
// failures of the same outage change nothing. Returns the outage's start.
func (w *WorkList) degrade(err error) time.Time {
	w.gatewayMu.Lock()
	if !w.gatewayDownSince.IsZero() {
		since := w.gatewayDownSince
		w.gatewayMu.Unlock()
		return since
	}
	w.gatewayDownSince = time.Now()
	w.gatewayDownErr = err
	since := w.gatewayDownSince
	w.gatewayMu.Unlock()
	w.log.Warn("gateway stopped answering, pausing new admissions",
		slog.String("gateway", w.gateway),
		slog.String("error", err.Error()))
	return since
}

// recover marks the run healthy again after a degraded outage: admission
// resumes, and the log says how long the gateway was silent.
func (w *WorkList) recover() {
	w.gatewayMu.Lock()
	if w.gatewayDownSince.IsZero() {
		w.gatewayMu.Unlock()
		return
	}
	since := w.gatewayDownSince
	w.gatewayDownSince = time.Time{}
	w.gatewayDownErr = nil
	w.gatewayMu.Unlock()
	w.log.Info("gateway answered again, resuming admissions",
		slog.String("gateway", w.gateway),
		slog.Duration("silentFor", time.Since(since)))
}

// gatewayState reports the degraded state under its own lock: since when
// the gateway stopped answering, whether it is down, and the check error
// that opened the outage.
func (w *WorkList) gatewayState() (since time.Time, down bool, cause error) {
	w.gatewayMu.Lock()
	defer w.gatewayMu.Unlock()
	return w.gatewayDownSince, !w.gatewayDownSince.IsZero(), w.gatewayDownErr
}

// GatewayState reports the run's degraded state for the work list API's
// /health: whether the gateway is down, and since when. It takes the
// gateway lock only, so a launch or a store write holding the work-list
// mutex cannot make the liveness probe hang.
func (w *WorkList) GatewayState() (bool, time.Time) {
	since, down, _ := w.gatewayState()
	return down, since
}

// gatewayDown reports whether the run is degraded right now, for finish and
// finishStepLocked's outage attribution. The caller holds the work-list
// lock; the gateway lock is always taken after it, never before.
func (w *WorkList) gatewayDown() bool {
	w.gatewayMu.Lock()
	defer w.gatewayMu.Unlock()
	return !w.gatewayDownSince.IsZero()
}

// refreshItems re-reads the backlog where it has changed: a new item
// enters the backlog, and an item dropped from it keeps its recorded end.
// The read and the view replacement share the work-list mutex with Add,
// Remove and the other API mutations. Otherwise a refresh can read an older
// file and overwrite a concurrent add with a stale item list.
func (w *WorkList) refreshItems() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	changed, err := w.backlog.Changed()
	if err != nil {
		return err
	}
	if !changed {
		return nil
	}
	items, err := w.backlog.Load()
	if err != nil {
		return err
	}
	// Capture the file's authored values before resolving the run's view. The
	// resolved copy may inherit a default, but the file must remain model-less
	// when it was authored that way so a later default can still take effect.
	authored := authoredModels(items)
	// The re-read resolves through the run's rules before the view
	// changes: the backlog may author no model, and an item the run cannot
	// name is refused the re-read rather than admitted to fail later.
	if err := w.resolveItems(items); err != nil {
		return err
	}
	w.items = items
	w.written = authored
	return nil
}

// stopFlightAndWait asks for a stop and waits for the flight's waiter. A
// stop-confirming backend gets a second, explicit confirmation step: its
// Wait may return a stop error before ECS has actually reached STOPPED.
func (w *WorkList) stopFlightAndWait(fl *flight) error {
	if fl != nil && fl.stopErr != nil {
		// An explicit recovery/unsupported-stop fence is never silently
		// discarded. A durable confirmation can still make it safe to join the
		// local watcher on the path below.
		if fl.attempt == nil || w.attempts == nil {
			return fl.stopErr
		}
	}
	if fl != nil && fl.attempt != nil && w.attempts != nil {
		ctx, cancel := attemptOperationContext(context.Background())
		record, err := w.attempts.GetAttempt(ctx, fl.attempt.AttemptID)
		cancel()
		if err != nil {
			return fmt.Errorf("reading the attempt stop fence: %v", err)
		}
		if record.ItemID != fl.item.ID || record.AttemptID != fl.attempt.AttemptID || record.ClaimID != fl.attempt.ClaimID {
			return errors.New("the attempt identity changed before remote stop confirmation")
		}
		if fl.stopErr != nil && (attemptRemoteStopPending(record) || !attemptTerminal(record)) {
			return fl.stopErr
		}
		_, confirming := findStopConfirmingChild(fl.child)
		if attemptRemoteStopPending(record) && !confirming {
			return errors.New("an ambiguous remote attempt has no stop-confirming child")
		}
		if confirming && record.Status == AttemptStatusAborted && !attemptRemoteStopPending(record) {
			// Confirmation is durable. Do not issue another AWS stop just to
			// consume a marker that was left by a crash after confirmation;
			// only join the local watcher/log copy before releasing it.
			if fl.done == nil {
				return nil
			}
			select {
			case <-fl.done:
				return nil
			case <-time.After(stopGrace):
				return errors.New("confirmed remote stop watcher did not end")
			}
		}
	}
	return stopFlightAndWait(fl)
}

// stopAndJoinFlight ends a local child and joins its waiter. Remote children
// additionally use WaitForStop when their durable stop is still pending; this
// helper is for the local side of that lifecycle.
func stopAndJoinFlight(fl *flight) {
	if fl == nil || fl.child == nil {
		return
	}
	fl.child.Stop()
	if fl.done == nil {
		return
	}
	select {
	case <-fl.done:
	case <-time.After(stopGrace):
		fl.child.Kill()
		<-fl.done
	}
}

func stopFlightAndWait(fl *flight) error {
	if fl == nil || fl.child == nil {
		return errors.New("the flight has no child to stop")
	}
	if fl.stopErr != nil && fl.attempt == nil {
		return fl.stopErr
	}
	fl.child.Stop()
	if waiter, ok := findStopConfirmingChild(fl.child); ok {
		select {
		case <-fl.done:
		case <-time.After(stopGrace):
			fl.child.Kill()
			return errors.New("the child did not end before remote stop confirmation")
		}
		if err := waitForStopBounded(waiter, stopGrace); err != nil {
			return err
		}
		// WaitForStop can observe STOPPED before the original Wait has finished
		// its log copy. Join that waiter with a bound so a broken watcher cannot
		// strand an abort forever.
		select {
		case <-fl.done:
			return nil
		case <-time.After(stopGrace):
			return errors.New("the child did not finish its final log copy")
		}
	}
	select {
	case <-fl.done:
		return nil
	case <-time.After(stopGrace):
		fl.child.Kill()
		select {
		case <-fl.done:
			return nil
		case <-time.After(stopGrace):
			return errors.New("the child did not end after being killed")
		}
	}
}

// consumeAborts takes up every abort ask standing on the state: the
// marked item's agent stopped the way a clean interrupt stops it — the
// record and the flight gone, the state saved, the stop, the grace, the
// hard end — and the ask consumed only when the child has actually ended.
// An unconfirmed remote stop retains both the marker and the admission fence
// for a later retry. The id is returned so the pass that took it up does not
// re-admit it. A marker for an item not in flight is taken up alone: the ask
// is consumed, and nothing else changes.
func (w *WorkList) consumeAborts() map[string]bool {
	w.abortMu.Lock()
	defer w.abortMu.Unlock()
	markers, err := pendingAbortMarkers(w.backlog)
	suppressed := map[string]bool{}
	if err != nil {
		// Without a readable abort set, admission cannot prove that no marker
		// exists. Hold every item for this pass rather than failing open.
		w.mu.Lock()
		for _, item := range w.items {
			suppressed[item.ID] = true
		}
		w.mu.Unlock()
		w.log.Error("reading the abort asks", slog.String("error", err.Error()))
		return suppressed
	}
	for _, marker := range markers {
		id := marker.ItemID
		w.mu.Lock()
		fl, ok, fenceErr := w.detachLocked(id)
		if fenceErr != nil {
			suppressed[id] = true
			w.mu.Unlock()
			w.log.Error("fencing the asynchronous attempt; retaining the abort marker", slog.String("item", id), slog.String("error", fenceErr.Error()))
			continue
		}
		if ok {
			w.stopping[id] = fl
		} else {
			fl = w.stopping[id]
			if fl == nil {
				reconciled, reconcileErr := w.reconcileAbortWithoutFlightLocked(id)
				if reconcileErr != nil {
					suppressed[id] = true
					w.mu.Unlock()
					w.log.Error("reconciling the abort without a flight; retaining the abort marker", slog.String("item", id), slog.String("error", reconcileErr.Error()))
					continue
				}
				if reconciled {
					// The item was between workflow steps. Hold this pass so the
					// requeued step is not admitted until the next pass.
					suppressed[id] = true
				}
			}
		}
		w.mu.Unlock()
		if fl != nil {
			suppressed[id] = true
			if err := w.stopFlightAndWait(fl); err != nil {
				// Keep both the marker and the admission fence. A later pass can
				// retry the stop instead of admitting a second harness.
				w.log.Error("confirming the aborted child", slog.String("item", id), slog.String("error", err.Error()))
				continue
			}
		}
		var consumeErr error
		if fl != nil {
			consumeErr = takeAbortForFlight(w.backlog, id, fl)
		} else {
			consumeErr = takeAbortMarker(w.backlog, marker)
		}
		if consumeErr != nil {
			suppressed[id] = true
			w.log.Error("consuming the abort ask", slog.String("item", id), slog.String("error", consumeErr.Error()))
			continue
		}
		if fl != nil {
			// The child has ended and the marker is consumed, so the note
			// follows its final output and the admission fence can be released.
			w.mu.Lock()
			w.clearRemoteAttemptIdentityLocked(id, fl)
			delete(w.stopping, id)
			w.note(fl.item, "aborted, back in the backlog")
			w.mu.Unlock()
		}
	}
	return suppressed
}

// pruneLocked drops a record the file no longer carries and that is not in
// flight: the file is the set of items the run works, and a record that
// outlived its item would stand in the state, refusing the id's re-add. DynamoDB
// record and snapshot deletion is atomic; on failure the in-memory record stays
// in place so a later save cannot acknowledge only half of the transition. The
// caller holds the lock.
func (w *WorkList) pruneLocked() error {
	for id := range w.records {
		if _, running := w.inflight[id]; running {
			continue
		}
		if !w.carries(id) {
			if dynamo, ok := w.store.(*dynamoStore); ok {
				if err := dynamo.pruneRecordAndWorkflowInput(id); err != nil {
					return err
				}
				delete(w.records, id)
				delete(w.workflowInputs, id)
				w.workflowInputsDirty = true
				if w.workflowInputsDeleted == nil {
					w.workflowInputsDeleted = map[string]bool{}
				}
				if w.workflowInputsAtomicDeleted == nil {
					w.workflowInputsAtomicDeleted = map[string]bool{}
				}
				w.workflowInputsDeleted[id] = true
				w.workflowInputsAtomicDeleted[id] = true
			} else {
				delete(w.records, id)
				w.dropWorkflowInputsLocked(id)
			}
			w.log.Info("record dropped, the file no longer carries the item",
				slog.String("item", id))
		}
	}
	return nil
}

// holdLaunchedFlightLocked retains a child that won a launch race with an
// abort marker. The item stays out of admission in stopping; the next marker
// pass can stop and confirm it without writing a contradictory terminal state.
// The caller holds w.mu.
func (w *WorkList) holdLaunchedFlightLocked(item Item, child Child, stepDef WorkflowStep, attempt *Attempt) {
	if child == nil {
		return
	}
	if w.stopping == nil {
		w.stopping = map[string]*flight{}
	}
	if w.stopping[item.ID] != nil {
		child.Stop()
		return
	}
	fl := &flight{item: item, child: child, done: make(chan struct{}), stepDef: stepDef, attempt: attempt}
	w.stopping[item.ID] = fl
	if w.results != nil {
		go func() {
			err := child.Wait()
			close(fl.done)
			w.results <- result{id: item.ID, flight: fl, err: err}
		}()
	}
	child.Stop()
}

// persistWorkflowInputsLocked writes a new definition snapshot before a
// launch can create recorded progress. The caller holds w.mu. Stores without
// a durable sidecar are process-local and need no write.
func (w *WorkList) persistWorkflowInputsLocked() error {
	if !w.workflowInputsDirty || w.store == nil {
		return nil
	}
	if err := saveWorkflowInputsForStore(w.store, w.workflowInputs); err != nil {
		return err
	}
	if dynamo, ok := w.store.(*dynamoStore); ok {
		for id := range w.workflowInputsDeleted {
			if w.workflowInputsAtomicDeleted[id] {
				// The item removal transaction already deleted this generation.
				continue
			}
			if _, keep := w.workflowInputs[id]; keep {
				continue
			}
			if err := dynamo.deleteWorkflowInput(id); err != nil {
				return err
			}
		}
	}
	for id := range w.workflowInputsDeleted {
		delete(w.workflowInputsDeleted, id)
		delete(w.workflowInputsAtomicDeleted, id)
	}
	w.workflowInputsDirty = false
	return nil
}

func (w *WorkList) dropWorkflowInputsLocked(id string) {
	if _, found := w.workflowInputs[id]; found {
		delete(w.workflowInputs, id)
		w.workflowInputsDirty = true
		if w.workflowInputsDeleted == nil {
			w.workflowInputsDeleted = map[string]bool{}
		}
		w.workflowInputsDeleted[id] = true
	}
}

func (w *WorkList) recordedAttemptContext(itemID, hash string) (*ContextManifest, error) {
	if w.attempts == nil {
		return nil, nil
	}
	history, ok := w.attempts.(AttemptContextHistoryStore)
	if !ok {
		return nil, nil
	}
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	return history.AttemptContextManifest(ctx, itemID, hash)
}

func (w *WorkList) reuseWorkflowContext(manifest *ContextManifest) (*ContextManifest, error) {
	if manifest == nil {
		return nil, nil
	}
	if contextManifestHasAssets(manifest) {
		if err := validateContextManifest(manifest); err != nil {
			return nil, &errConflict{msg: fmt.Sprintf("cached context manifest is invalid: %v", err)}
		}
		return manifest.withHash(), nil
	}
	return reattachRecordedContextManifest(w.contextResolver, manifest)
}

func (w *WorkList) contextForWorkflow(item Item, step WorkflowStep) (*ContextManifest, error) {
	if cached := w.contexts[item.ID]; cached != nil {
		if err := validateContextManifest(cached); err != nil {
			return nil, &errConflict{msg: fmt.Sprintf("cached context manifest is invalid: %v", err)}
		}
		if st, recorded := w.records[item.ID]; recorded && st.ContextHash != "" && !sameContextIDs(cached, step.Context) {
			return nil, &errConflict{msg: "recorded workflow context selection changed"}
		}
	}
	if len(step.Context) == 0 {
		return nil, nil
	}
	if cached := w.contexts[item.ID]; cached != nil && sameContextIDs(cached, step.Context) {
		return w.reuseWorkflowContext(cached)
	}
	// Attempt history is the durable record of the effective launch. It lets a
	// cold process reuse commit A for a later step without another Git/network
	// resolution, while the hash still fences changed context under progress.
	if st, recorded := w.records[item.ID]; recorded && st.ContextHash != "" {
		manifest, err := w.recordedAttemptContext(item.ID, st.ContextHash)
		if err != nil {
			return nil, err
		}
		if manifest != nil {
			if err := validateContextManifest(manifest); err != nil {
				return nil, &errConflict{msg: fmt.Sprintf("recorded attempt context is invalid: %v", err)}
			}
			if !sameContextIDs(manifest, step.Context) {
				return nil, &errConflict{msg: "recorded attempt context selection does not match the workflow step"}
			}
			hash, err := validatedContextHash(manifest)
			if err != nil {
				return nil, &errConflict{msg: err.Error()}
			}
			if hash != st.ContextHash {
				return nil, &errConflict{msg: "recorded attempt context no longer matches workflow progress"}
			}
			resolved, err := w.reuseWorkflowContext(manifest)
			if err != nil {
				return nil, err
			}
			if w.contexts == nil {
				w.contexts = map[string]*ContextManifest{}
			}
			w.contexts[item.ID] = resolved
			return resolved.withHash(), nil
		}
	}
	return resolveDispatchContextManifest(w.contextResolver, step.Context)
}

// pass admits the backlog under the run's own limits: every item is a
// candidate — the gateway routes by the model the item names, so there is
// nothing to match a node against — and the launch follows, the record the
// item takes as it goes in flight. It holds the lock across the launch, so
// the API's operations — an add, a remove, an abort — never interleave a
// launch mid-way. suppressed is the ids this pass took up from an abort
// marker: the take-out is not undone on the same pass, and the item is
// eligible on the next. A workflow item is admitted at the step it is to
// run: its next step not done, paced on the step's effective tags — and an
// item recorded running between steps is admissible exactly as it is.
func (w *WorkList) pass(suppressed map[string]bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if suppressed == nil {
		suppressed = map[string]bool{}
	}
	if err := w.pruneLocked(); err != nil {
		w.log.Error("pruning an externally removed item", slog.String("error", err.Error()))
		// Do not admit work while a durable cleanup transition is unresolved.
		// The next pass retries the same fenced transition.
		return
	}
admissionItem:
	for _, authored := range sortedForAdmission(w.items) {
		// The default belongs to this dispatch copy only. w.items remains
		// authored, so file writes and API views never acquire it.
		item := withWorkflowDefault(authored, w.defaultWorkflow)
		if suppressed[item.ID] {
			continue // the pass that took the marker up does not re-admit it
		}
		if st, recorded := w.records[item.ID]; recorded && (st.State == StateDone || st.State == StateFailed) {
			continue // a finished end stands: no retry on its own
		}
		if _, running := w.inflight[item.ID]; running {
			continue
		}
		if w.stopping[item.ID] != nil {
			continue // an abort detached this item, and its old agent has not exited yet
		}
		// The work to admit: a plain item's own prompt on its own
		// tags, or — where the item names a workflow — the step it is to
		// run, its prompt and its effective tags.
		prompt, tags := item.Prompt, item.Tags
		var stepDef WorkflowStep
		var steps []StepState
		stepIdx := -1
		if item.Workflow != "" {
			var ok bool
			prompt, tags, stepDef, steps, stepIdx, ok = w.workflowStepForAdmission(item)
			if !ok {
				continue // the item waits, or the pass has failed it naming the change
			}
			if snapshot, found := w.workflowInputs[item.ID]; found {
				item.DefinitionSnapshot = cloneWorkflowDefinitionSnapshotPtr(&snapshot)
				for i := range w.items {
					if w.items[i].ID == item.ID {
						w.items[i].DefinitionSnapshot = cloneWorkflowDefinitionSnapshotPtr(&snapshot)
					}
				}
			}
		} else if st, recorded := w.records[item.ID]; recorded && len(st.Steps) > 0 {
			// The item no longer names a workflow, but its record holds
			// step progress: retain that evidence so a retry cannot erase the
			// definition/snapshot binding.
			w.failWorkflowProgressLocked(item, "the item no longer names a workflow, but its record holds step progress")
			continue
		}
		// The pacing is the step's too: a workflow item counts and is
		// counted against the limits under its step's effective tags.
		paceItem := item
		paceItem.Tags = tags
		// Rebuilt per item: an item admitted earlier this pass is in
		// flight and counts against the limits for the rest of it. A
		// workflow item in flight counts against the effective tags of
		// its in-flight step — the step's own where it declares them, the
		// item's otherwise — and against nothing between its steps.
		inflightItems := make([]Item, 0, len(w.inflight))
		for _, fl := range w.inflight {
			it := fl.item
			it.Tags = stepTags(fl.stepDef, fl.item)
			inflightItems = append(inflightItems, it)
		}
		if !Admits(w.limits, inflightItems, paceItem) {
			continue // the limits hold the line until a slot frees
		}
		// Re-read immediately before admission. consumeAborts may have run a
		// pass ago, and an API or another writer may have added a marker since.
		markerFound, markerErr := pendingAbortMarkerForItem(w.backlog, item.ID)
		if markerErr != nil {
			suppressed[item.ID] = true
			continue
		}
		if markerFound {
			suppressed[item.ID] = true
			continue admissionItem
		}
		// The dispatcher learns nothing of steps: it is handed an Item
		// whose Prompt is the step's, at the step's own log path —
		// the existing seam carries everything.
		launchItem := item
		launchItem.Prompt = prompt
		launchItem.Run = ""
		launchContextHash := ""
		if item.Workflow != "" {
			launchItem.Run = stepDef.Run
			launchItem = withStepMetadata(launchItem, stepDef, stepIdx, steps)
			if st, recorded := w.records[item.ID]; recorded {
				if err := validateWorkflowContextProgress(&st, w.workflows[item.Workflow]); err != nil {
					w.failLocked(item, fmt.Sprintf("item %q: %v", item.ID, err))
					continue
				}
			}
			manifest, err := w.contextForWorkflow(item, stepDef)
			if err != nil {
				if isTransientContextResolutionError(err) || !isPermanentContextError(err) {
					// Resolution is retryable and must not erase the steps or the
					// context identity which a later attempt will reuse.
					w.log.Warn("context resolution failed; retaining workflow progress",
						slog.String("item", item.ID), slog.String("error", err.Error()))
					continue
				}
				w.failLocked(item, err.Error())
				continue
			}
			launchContextHash, err = validatedContextHash(manifest)
			if err != nil {
				w.failLocked(item, fmt.Sprintf("item %q has an invalid context manifest: %v", item.ID, err))
				continue
			}
			if st, recorded := w.records[item.ID]; recorded && st.ContextHash != "" && launchContextHash != st.ContextHash {
				w.failLocked(item, fmt.Sprintf("item %q's workflow context no longer matches its record", item.ID))
				continue
			}
			launchItem.Context = manifest
		} else if err := validateContextManifest(launchItem.Context); err != nil {
			w.failLocked(item, fmt.Sprintf("item %q has an invalid context manifest: %v", item.ID, err))
			continue
		}
		logPath := w.store.LogPath(item.ID)
		var child Child
		var sessionID string
		var attempt *Attempt
		var launchErr error
		if item.Workflow != "" {
			logPath = w.store.StepLogPath(item.ID, stepDef.Name)
			// The step's log stands in the item's own log directory:
			// created here, so every backend opens the step's file
			// without knowing of steps.
			if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
				launchErr = fmt.Errorf("creating the item's step log directory: %v", err)
			}
		}
		if item.Workflow != "" && launchErr == nil {
			if err := w.persistWorkflowInputsLocked(); err != nil {
				launchErr = fmt.Errorf("persisting workflow definition state: %v", err)
			}
		}
		if launchErr == nil {
			if supportsAttemptLauncher(w.dispatch) && w.attempts != nil {
				child, sessionID, attempt, launchErr = w.launchAttempt(item, launchItem, stepDef, stepIdx, logPath)
			} else {
				child, sessionID, launchErr = w.dispatch.Launch(launchItem, logPath)
			}
		}
		// Check once more after every backend returns. A marker that appeared
		// during Launch must not turn into StateFailed, and a successful child
		// must not be left running without an admission fence.
		markerFound, markerErr = pendingAbortMarkerForItem(w.backlog, item.ID)
		if markerErr != nil || markerFound {
			suppressed[item.ID] = true
			if attempt != nil && w.attempts != nil {
				ctx, cancel := attemptOperationContext(context.Background())
				latest, getErr := w.attempts.GetAttempt(ctx, attempt.AttemptID)
				cancel()
				if getErr == nil && (latest.Status == AttemptStatusActive || attemptRemoteStopPending(latest)) {
					w.recoverLaunchFenceLocked(item, stepDef, latest)
				}
			}
			if child != nil && w.inflight[item.ID] == nil && w.stopping[item.ID] == nil {
				w.holdLaunchedFlightLocked(item, child, stepDef, attempt)
			}
			continue admissionItem
		}
		if launchErr != nil && w.attempts != nil {
			var fenceErr *attemptFenceError
			if errors.As(launchErr, &fenceErr) {
				if attempt == nil {
					w.log.Error("launch fencing failed without a durable attempt identity",
						slog.String("item", item.ID), slog.String("error", launchErr.Error()))
					continue admissionItem
				}
				ctx, cancel := attemptOperationContext(context.Background())
				latest, getErr := w.attempts.GetAttempt(ctx, attempt.AttemptID)
				cancel()
				if getErr != nil {
					w.log.Error("reading the durable attempt after a launch fencing failure",
						slog.String("item", item.ID), slog.String("error", getErr.Error()))
					continue admissionItem
				}
				// The latest durable record is authoritative. Reattach it rather
				// than writing a contradictory failed item state or watching a
				// stale invocation snapshot.
				w.recoverLaunchFenceLocked(item, stepDef, latest)
				continue admissionItem
			}
			if attempt == nil && w.recoverActiveLaunchAttemptLocked(item, stepDef) {
				continue admissionItem
			}
		}
		if launchErr != nil {
			err := launchErr
			st := ItemState{
				State: StateFailed, Why: err.Error(),
				EndedAt: time.Now().UTC().Format(time.RFC3339),
			}
			if current, recorded := w.records[item.ID]; recorded {
				st.StartedAt = current.StartedAt
				st.ContextHash = current.ContextHash
				st.WorkspaceLocation = current.WorkspaceLocation
				st.WorkspacePointer = current.WorkspacePointer
			}
			note := "failed to launch: " + err.Error()
			if item.Workflow != "" {
				// The step stands failed in the record: a retry resumes
				// at it, the steps before it standing done.
				steps[stepIdx] = StepState{Name: stepDef.Name, State: StepFailed, Why: err.Error()}
				st.Steps = steps
				st.Why = fmt.Sprintf("step %q failed to launch: %v", stepDef.Name, err)
				syncStep(&st)
				note = st.Why
			}
			w.records[item.ID] = st
			w.log.Info("item failed to launch",
				slog.String("item", item.ID),
				slog.String("error", err.Error()))
			w.note(item, note)
			if attempt != nil {
				w.saveLocked()
			}
			continue // the rest of the backlog goes on
		}
		if w.contexts == nil {
			w.contexts = map[string]*ContextManifest{}
		}
		if item.Workflow != "" && launchItem.Context != nil {
			w.contexts[item.ID] = launchItem.Context
		} else {
			delete(w.contexts, item.ID)
		}
		fl := &flight{item: item, child: child, done: make(chan struct{}), stepDef: stepDef, attempt: attempt}
		w.inflight[item.ID] = fl
		now := time.Now().UTC().Format(time.RFC3339)
		// A workflow item's record stands between its steps: the launch
		// moves its state and its step, the started time keeps its first.
		// A plain item's record is fresh, as the loop has always written it.
		st := w.records[item.ID]
		st.State = StateRunning
		st.Why = ""
		st.EndedAt = ""
		if st.StartedAt == "" {
			st.StartedAt = now
		}
		// The agent's identity goes into the durable record with the
		// launch, not just the log: a crash takes the factory's watch,
		// not the session's turn, and the recovery of an interrupted item
		// names where its agent may still be working.
		st.Session = sessionID
		if item.Workflow != "" {
			st.ContextHash = launchContextHash
		} else {
			st.ContextHash = ""
		}
		if attempt != nil {
			st.AttemptID = attempt.AttemptID
			st.ClaimID = attempt.ClaimID
		}
		if item.Workflow != "" {
			steps[stepIdx] = StepState{Name: stepDef.Name, State: StepRunning, StartedAt: now}
			st.Steps = steps
		}
		syncStep(&st)
		w.records[item.ID] = st
		// The record is saved with the launch, before the next thing that
		// can go wrong: a crashed pass must never be able to leave an
		// agent working under a record that does not say so. An asynchronous
		// attempt already committed that record in BeginAttempt; saving an
		// older in-memory snapshot here could overwrite a fast completion.
		if attempt == nil {
			w.saveLocked()
		} else if err := w.store.Sync(); err != nil {
			w.log.Error("mirroring the kept logs", slog.String("error", err.Error()))
		}
		shellStep := item.Workflow != "" && stepDef.Run != ""
		attrs := []any{slog.String("item", item.ID)}
		if !shellStep {
			attrs = append(attrs, slog.String("model", item.Model))
		}
		if stepDef.Name != "" {
			attrs = append(attrs, slog.String("step", stepDef.Name))
		}
		w.log.Info("item launched", attrs...)
		launchNote := "running against " + item.Model
		if shellStep {
			// A shell step has no inference request. Quote the command so a
			// multiline script cannot create unprefixed lines in the kept log.
			launchNote = fmt.Sprintf("step %q running shell command %q", stepDef.Name, stepDef.Run)
		} else if item.Workflow != "" {
			launchNote = fmt.Sprintf("step %q running against %s", stepDef.Name, item.Model)
		}
		if sessionID != "" && !shellStep {
			launchNote += ", session " + sessionID
		}
		w.note(item, launchNote)
		go func(id string, f *flight) {
			err := f.child.Wait()
			close(f.done)
			w.results <- result{id: id, flight: f, err: err}
		}(item.ID, fl)
	}
}

// workflowStepForAdmission resolves the work a workflow item's next
// admission runs: the step's prompt and effective tags, the step's
// definition, the record's step progress with the step's index in it. ok
// false means the item is not admissible this pass: the pass has failed it
// naming the change — an unknown workflow, steps that no longer match the
// record — or there is no step left to run. The caller holds the lock.
func (w *WorkList) workflowStepForAdmission(item Item) (prompt string, tags []string, stepDef WorkflowStep, steps []StepState, idx int, ok bool) {
	defs, defined := w.workflows[item.Workflow]
	if isQualifiedWorkflow(item.Workflow) && (!defined || w.workflowResolver == nil || hasStagedWorkflowResolver(w.workflowResolver)) {
		var err error
		defs, err = w.resolveWorkflowForAdmission(item)
		if err != nil {
			w.failLocked(item, err.Error())
			return "", nil, WorkflowStep{}, nil, -1, false
		}
		defined = true
	}
	if !defined {
		// An unknown workflow fails the item alone, naming the item and
		// the name: the run goes on with the rest of the backlog. Preserve
		// any recorded steps so retry cannot discard their snapshot binding.
		why := fmt.Sprintf("item %q names the workflow %q, which factory.yaml does not define", item.ID, workflowrepo.SafeReferenceForError(item.Workflow))
		if st, recorded := w.records[item.ID]; recorded && len(st.Steps) > 0 {
			w.failWorkflowProgressLocked(item, why)
		} else {
			w.failLocked(item, why)
		}
		return "", nil, WorkflowStep{}, nil, -1, false
	}
	st, recorded := w.records[item.ID]
	if recorded && len(st.Steps) > 0 {
		if !sameStepNames(recordedStepNames(st.Steps), definitionStepNames(defs)) {
			// The record's steps no longer match the workflow the item names —
			// the item's field changed under the record, or the definitions
			// changed across a restart. Fail it, naming the change: the run
			// works the steps the record holds until the record is gone, and a
			// record that no longer stands is a fresh start.
			w.failWorkflowProgressLocked(item, fmt.Sprintf("the item's workflow %q no longer matches the steps its record holds", workflowrepo.SafeReferenceForError(item.Workflow)))
			return "", nil, WorkflowStep{}, nil, -1, false
		}
		snapshot, hasSnapshot := w.workflowInputs[item.ID]
		if dynamo, ok := w.store.(*dynamoStore); ok {
			ds := NewDynamoDurableState(dynamo.w.tbl, dynamo.w.ns, nil, DurableStateOptions{Workflows: w.workflows})
			recovered, err := ds.intentWorkflowSnapshot(context.Background(), item.ID, st.AttemptID)
			if err != nil {
				w.failWorkflowProgressLocked(item, err.Error())
				return "", nil, WorkflowStep{}, nil, -1, false
			}
			if recovered != nil {
				if hasSnapshot && !sameWorkflowDefinitionSnapshot(snapshot, *recovered) {
					w.failWorkflowProgressLocked(item, fmt.Sprintf("item %q has conflicting durable workflow definition snapshots", item.ID))
					return "", nil, WorkflowStep{}, nil, -1, false
				}
				snapshot = cloneWorkflowDefinitionSnapshot(*recovered)
				hasSnapshot = true
				w.workflowInputs[item.ID] = cloneWorkflowDefinitionSnapshot(snapshot)
				w.workflowInputsDirty = true
			}
		}
		if !hasSnapshot && workflowInputsDurable(w.store) {
			w.failWorkflowProgressLocked(item, legacyWorkflowSnapshotError(item.ID).Error())
			return "", nil, WorkflowStep{}, nil, -1, false
		}
		if hasSnapshot && !snapshot.matches(item.Workflow, defs) {
			w.failWorkflowProgressLocked(item, fmt.Sprintf("the item's workflow %q definition changed under its recorded step progress (step name, kind, or input)", item.Workflow))
			return "", nil, WorkflowStep{}, nil, -1, false
		}
		if !hasSnapshot && !workflowInputsDurable(w.store) {
			if w.workflowInputs == nil {
				w.workflowInputs = map[string]workflowDefinitionSnapshot{}
			}
			w.workflowInputs[item.ID] = snapshotWorkflowDefinition(item.Workflow, defs)
			w.workflowInputsDirty = true
		}
	}
	if !recorded || len(st.Steps) == 0 {
		// No recorded step history exists to fence. Replace even an old
		// sidecar snapshot with the current definition; only recorded progress
		// above may reject an edited workflow.
		if w.workflowInputs == nil {
			w.workflowInputs = map[string]workflowDefinitionSnapshot{}
		}
		snapshot := snapshotWorkflowDefinition(item.Workflow, defs)
		if existing, exists := w.workflowInputs[item.ID]; !exists || !sameWorkflowDefinitionSnapshot(existing, snapshot) {
			w.workflowInputs[item.ID] = snapshot
			w.workflowInputsDirty = true
		}
		steps = initSteps(defs)
	} else {
		steps = st.Steps
	}
	idx = nextPendingIndex(steps)
	if idx < 0 {
		// Every step stands done. The record's own end should stand where
		// the steps' ends earned it; a crash between the last step's end
		// and the record's write leaves this, and the done the steps
		// earned is recorded.
		st.State = StateDone
		st.Why = ""
		if st.EndedAt == "" {
			st.EndedAt = time.Now().UTC().Format(time.RFC3339)
		}
		syncStep(&st)
		w.records[item.ID] = st
		return "", nil, WorkflowStep{}, nil, -1, false
	}
	stepDef = defs[idx]
	resolved, err := workflowStepPrompt(item, defs, idx)
	if err != nil {
		w.failWorkflowProgressLocked(item, err.Error())
		return "", nil, WorkflowStep{}, nil, -1, false
	}
	prompt = resolved
	return prompt, stepTags(stepDef, item), stepDef, steps, idx, true
}

// resolveWorkflowForAdmission resolves a qualified item added after startup
// and adds its definition to the map held for this run.
func (w *WorkList) resolveWorkflowForAdmission(item Item) ([]WorkflowStep, error) {
	if w.workflowResolver == nil {
		resolver, err := newWorkflowResolver()
		if err != nil {
			return nil, fmt.Errorf("item %q names workflow %q: %w", item.ID, workflowrepo.SafeReferenceForError(item.Workflow), err)
		}
		w.workflowResolver = resolver
	}
	ref, err := workflowrepo.ParseID(item.Workflow)
	if err != nil {
		return nil, fmt.Errorf("item %q names workflow %q: %w", item.ID, workflowrepo.SafeReferenceForError(item.Workflow), err)
	}
	def, err := w.workflowResolver.Resolve(ref)
	if err != nil {
		return nil, fmt.Errorf("item %q names workflow %q: %w", item.ID, workflowrepo.SafeReferenceForError(item.Workflow), err)
	}
	steps, err := factoryWorkflowSteps(def.ApplyContext())
	if err != nil {
		return nil, fmt.Errorf("item %q names workflow %q: %w", item.ID, item.Workflow, err)
	}
	if w.workflows == nil {
		w.workflows = map[string][]WorkflowStep{}
	}
	w.workflows[item.Workflow] = steps
	return steps, nil
}

// appendLead is the first subsequent agent step's prompt: the step's own
// prompt with the item's brief appended after, separated so each reads as its own
// paragraph.
func appendLead(step, lead string) string {
	if strings.TrimSpace(step) == "" {
		return lead
	}
	return strings.TrimRight(step, "\n") + "\n\n" + lead
}

// failLocked fails an item where the pass finds it cannot be worked — an
// unknown workflow, steps that no longer match the record — naming the item
// and the change: the item alone fails, and the rest of the backlog goes on.
// The caller holds the lock.
func (w *WorkList) failLocked(item Item, why string) {
	now := time.Now().UTC().Format(time.RFC3339)
	st := ItemState{State: StateFailed, Why: why, EndedAt: now}
	if current, recorded := w.records[item.ID]; recorded {
		// A validation/change failure is terminal for the item, but it must not
		// erase the workflow history needed to diagnose or retry it. In
		// particular ContextHash and completed steps survive a bad resolver or
		// a changed context selection.
		st.StartedAt = current.StartedAt
		st.Steps = append([]StepState(nil), current.Steps...)
		st.ContextHash = current.ContextHash
		st.WorkspaceLocation = current.WorkspaceLocation
		st.WorkspacePointer = current.WorkspacePointer
		for i := range st.Steps {
			if st.Steps[i].State == StepRunning {
				st.Steps[i].State = StepFailed
				st.Steps[i].Why = why
				st.Steps[i].EndedAt = now
			}
		}
		if len(st.Steps) == 0 {
			st.Step = current.Step
		}
	}
	if len(st.Steps) > 0 {
		syncStep(&st)
	}
	w.records[item.ID] = st
	w.log.Info("item failed",
		slog.String("item", item.ID),
		slog.String("error", why))
	w.note(item, "failed: "+why)
}

// failWorkflowProgressLocked is the admission-failure counterpart for a
// workflow with recorded steps. It retains those steps and marks the current
// unfinished step failed, so Retry resumes that step instead of erasing the
// evidence needed to reject a changed definition or a missing snapshot.
func (w *WorkList) failWorkflowProgressLocked(item Item, why string) {
	st := w.records[item.ID]
	now := time.Now().UTC().Format(time.RFC3339)
	st.State = StateFailed
	st.Why = why
	st.EndedAt = now
	if len(st.Steps) > 0 {
		index := -1
		for i := range st.Steps {
			if st.Steps[i].Name == st.Step && st.Steps[i].State != StepDone {
				index = i
				break
			}
		}
		if index < 0 {
			for i := range st.Steps {
				if st.Steps[i].State != StepDone {
					index = i
					break
				}
			}
		}
		if index >= 0 {
			st.Steps[index].State = StepFailed
			st.Steps[index].Why = why
			st.Steps[index].EndedAt = now
		}
		syncStep(&st)
	} else {
		st.Step = ""
	}
	w.records[item.ID] = st
	w.log.Info("item failed",
		slog.String("item", item.ID),
		slog.String("error", why))
	w.note(item, "failed: "+why)
}

// reap takes every finished child the waits have reported: done where the
// agent ended cleanly, failed where it did not, its slot freed.
func (w *WorkList) reap() {
	for {
		select {
		case r := <-w.results:
			w.finish(r)
		default:
			return
		}
	}
}

// retainFlightForRecoveryLocked keeps an attempt-owned item fenced when its
// result cannot be validated. It first tries a fresh durable watcher; if that
// cannot be installed, the flight remains in stopping with an explicit error.
func (w *WorkList) retainFlightForRecoveryLocked(fl *flight, cause error, recover bool) {
	if fl == nil {
		return
	}
	if current, ok := w.inflight[fl.item.ID]; ok && current == fl {
		delete(w.inflight, fl.item.ID)
	}
	if recover && fl.attempt != nil && w.attempts != nil {
		w.recoverLaunchFenceLocked(fl.item, fl.stepDef, fl.attempt.AttemptRecord)
		if w.inflight[fl.item.ID] != nil || w.stopping[fl.item.ID] != nil {
			return
		}
	}
	if w.stopping == nil {
		w.stopping = map[string]*flight{}
	}
	if existing := w.stopping[fl.item.ID]; existing != nil && existing != fl {
		return
	}
	fl.stopErr = errors.Join(fl.stopErr, cause)
	w.stopping[fl.item.ID] = fl
}

// finish records one finished child and frees its slot. A result the abort
// has already taken up is skipped: the slot is gone, and with it the
// record. A workflow step's end advances the record — see
// finishStepLocked; a plain item's end is the item's own.
func (w *WorkList) finish(r result) {
	w.mu.Lock()
	defer w.mu.Unlock()
	fl, ok := w.inflight[r.id]
	if !ok || r.flight != nil && fl != r.flight {
		// A result from an aborted or replaced flight must never finish the
		// newer flight that happens to carry the same item id.
		return
	}
	var durableAttempt *AttemptRecord
	if fl.attempt != nil && w.attempts != nil {
		ctx, cancel := attemptOperationContext(context.Background())
		latest, err := w.attempts.GetAttempt(ctx, fl.attempt.AttemptID)
		cancel()
		if err != nil {
			w.retainFlightForRecoveryLocked(fl, fmt.Errorf("reading the durable attempt before finish: %v", err), true)
			return
		}
		if latest.ItemID != fl.item.ID || latest.AttemptID != fl.attempt.AttemptID || latest.ClaimID != fl.attempt.ClaimID {
			st, recorded := w.records[r.id]
			if recorded && (st.AttemptID != fl.attempt.AttemptID || st.ClaimID != fl.attempt.ClaimID) {
				// A replacement owns the item now; only the stale flight is
				// discarded and the newer record is left untouched.
				delete(w.inflight, r.id)
				return
			}
			w.retainFlightForRecoveryLocked(fl, errors.New("the durable attempt identity changed before finish"), false)
			return
		}
		durableAttempt = &latest
		if attemptRemoteStopPending(latest) {
			// Pending intent is independent of status. Keep the flight and
			// record fenced until a real stop-confirming watcher confirms it.
			if current, exists := w.inflight[r.id]; exists && current == fl {
				delete(w.inflight, r.id)
			}
			if w.stopping == nil {
				w.stopping = map[string]*flight{}
			}
			if w.stopping[r.id] == nil {
				if _, confirming := findStopConfirmingChild(fl.child); !confirming {
					fl.stopErr = errors.Join(fl.stopErr, errors.New("the durable attempt has a pending remote stop without a stop-confirming child"))
				}
				w.stopping[r.id] = fl
			}
			if fl.child != nil {
				fl.child.Stop()
			}
			return
		}
		if latest.Status == AttemptStatusActive {
			if attemptClaimExpired(latest) && attemptRemoteStopRequired(latest) && w.backlog != nil {
				marker := AttemptAbortMarker{ItemID: r.id, TargetAttemptID: latest.AttemptID, ClaimID: latest.ClaimID}
				if abortErr := askAbortMarker(w.backlog, marker); abortErr != nil && w.log != nil {
					w.log.Error("marking an expired remote attempt for stop", slog.String("item", r.id), slog.String("error", abortErr.Error()))
				}
			}
			// A local watcher ending is not a durable terminal outcome while
			// the attempt remains active. Reattach the latest record instead
			// of writing done/failed in the foreground.
			fl.attempt.AttemptRecord = latest
			w.retainFlightForRecoveryLocked(fl, errors.New("the durable attempt is still active"), true)
			return
		}
		if !attemptTerminal(latest) {
			w.retainFlightForRecoveryLocked(fl, errors.New("the durable attempt has no terminal outcome"), false)
			return
		}
		// Synchronize the foreground record from the one validated durable
		// record before applying its outcome. Legacy progress without a context
		// hash is not permission to mix a newly resolved version into recovery.
		if err := validateRecoveredAttemptContext(*durableAttempt); err != nil {
			w.retainFlightForRecoveryLocked(fl, err, true)
			return
		}
		if fl.stepDef.Name != "" {
			defs := w.workflows[w.workflowForAttempt(fl.item, *durableAttempt)]
			if err := validateWorkflowContextProgress(&latest.State, defs); err != nil {
				w.retainFlightForRecoveryLocked(fl, err, true)
				return
			}
			if current, recorded := w.records[fl.item.ID]; recorded {
				if err := validateWorkflowContextProgress(&current, defs); err != nil {
					w.retainFlightForRecoveryLocked(fl, err, true)
					return
				}
			}
		}
		w.syncRecoveredRecordLocked(fl.item, fl.stepDef, latest)
		st, recorded := w.records[r.id]
		if recorded && (st.AttemptID != fl.attempt.AttemptID || st.ClaimID != fl.attempt.ClaimID) {
			delete(w.inflight, r.id)
			return
		}
	}
	if fl.attempt != nil && w.attempts == nil {
		st, recorded := w.records[r.id]
		if !recorded || st.State != StateRunning || st.AttemptID != fl.attempt.AttemptID || st.ClaimID != fl.attempt.ClaimID {
			delete(w.inflight, r.id)
			return
		}
	}
	workspaceState := w.records[r.id]
	if durableAttempt != nil {
		if durableAttempt.State.WorkspacePointer {
			workspaceState.WorkspaceLocation = durableAttempt.State.WorkspaceLocation
			workspaceState.WorkspacePointer = true
		}
		if durableAttempt.WorkspaceCommitted && durableAttempt.WorkspaceLocation != "" {
			workspaceState.WorkspaceLocation = durableAttempt.WorkspaceLocation
			workspaceState.WorkspacePointer = true
		}
	}
	delete(w.inflight, r.id)
	w.materializeAttemptLog(fl, durableAttempt)
	now := time.Now().UTC().Format(time.RFC3339)
	stepErr := r.err
	if durableAttempt != nil {
		// Durable terminal status, not a disagreeing child error, owns the
		// workflow and item outcome.
		stepErr = AttemptError(*durableAttempt)
	}
	if fl.stepDef.Name != "" {
		w.finishStepLocked(fl, stepErr, now)
		return
	}
	if r.err != nil && fl.stepDef.Run == "" && w.gatewayDown() {
		// The gateway was down when the agent died: the outage is the
		// environment's fault, not the item's — back to the backlog,
		// where the recovered run works it again by itself.
		delete(w.records, r.id)
		w.log.Info("item ended, gateway down, back in the backlog",
			slog.String("item", r.id))
		w.note(fl.item, "gateway down, back in the backlog")
		return
	}
	st := ItemState{EndedAt: now, WorkspaceLocation: workspaceState.WorkspaceLocation, WorkspacePointer: workspaceState.WorkspacePointer}
	if durableAttempt != nil {
		st = cloneItemState(durableAttempt.State)
		if st.EndedAt == "" {
			st.EndedAt = now
		}
		if durableAttempt.Status == AttemptStatusDone {
			st.State = StateDone
			st.Why = ""
		} else if durableAttempt.Status == AttemptStatusFailed {
			st.State = StateFailed
			if st.Why == "" && stepErr != nil {
				st.Why = stepErr.Error()
			}
		}
	} else if r.err == nil {
		st.State = StateDone
	} else {
		st.State = StateFailed
		st.Why = r.err.Error()
	}
	w.records[r.id] = st
	w.log.Info("item ended", slog.String("item", r.id), slog.String("state", st.State))
	if stepErr == nil {
		w.note(fl.item, "done")
	} else {
		w.note(fl.item, "failed: "+stepErr.Error())
	}
}

// finishStepLocked records one workflow step's end and the item's state
// after it: the step done where its agent ended successfully, failed where
// it did not — the item failed, naming the step and the reason; the record
// running with the next step pending where steps remain, the item no
// longer in flight and its next step admitted through the same machinery as
// any backlog item; done where the last step ended successfully. The step's
// output moves into the item's canonical log under the notes that marked
// it, the run's note follows the output, and the item's own directory copy
// is rewritten from the assembly. The caller holds the lock.
func (w *WorkList) finishStepLocked(fl *flight, stepErr error, now string) {
	st := w.records[fl.item.ID]
	if stepErr != nil && fl.stepDef.Run == "" && w.gatewayDown() {
		// The gateway was down when the step's agent died: the outage is
		// the environment's fault, not the item's — the step returns to
		// pending, the completed steps stand, and the recovered run
		// resumes the item at this step.
		w.records[fl.item.ID] = backToBacklogLocked(st, fl.stepDef.Name)
		w.appendStepOutputLocked(fl.item, fl.stepDef.Name)
		w.log.Info("item ended",
			slog.String("item", fl.item.ID),
			slog.String("step", fl.stepDef.Name),
			slog.String("state", StateBacklog))
		w.note(fl.item, fmt.Sprintf("gateway down, back in the backlog at step %q", fl.stepDef.Name))
		w.rewriteItemCopyLocked(fl.item)
		return
	}
	for i := range st.Steps {
		if st.Steps[i].Name != fl.stepDef.Name {
			continue
		}
		if stepErr == nil {
			st.Steps[i] = StepState{Name: fl.stepDef.Name, State: StepDone, EndedAt: now}
		} else {
			st.Steps[i] = StepState{Name: fl.stepDef.Name, State: StepFailed, Why: stepErr.Error(), EndedAt: now}
		}
	}
	if fl.recovered {
		w.appendRecoveredStepOutputLocked(fl.item, fl.stepDef.Name)
	} else {
		w.appendStepOutputLocked(fl.item, fl.stepDef.Name)
	}
	// The step's agent has ended its turn: the session it ran under goes
	// with it, and the next step's launch carries its own.
	st.Session = ""
	note := fmt.Sprintf("step %q done", fl.stepDef.Name)
	switch {
	case stepErr != nil:
		st.State = StateFailed
		st.Why = fmt.Sprintf("step %q failed: %v", fl.stepDef.Name, stepErr)
		st.EndedAt = now
		note = fmt.Sprintf("step %q failed: %v", fl.stepDef.Name, stepErr)
	case nextPendingIndex(st.Steps) >= 0:
		// Steps remain: the record stays running, the next step pending,
		// the item holding no slot until the next pass admits it.
		st.State = StateRunning
		st.EndedAt = ""
	default:
		st.State = StateDone
		st.EndedAt = now
	}
	syncStep(&st)
	w.records[fl.item.ID] = st
	w.log.Info("item ended",
		slog.String("item", fl.item.ID),
		slog.String("step", fl.stepDef.Name),
		slog.String("state", st.State))
	w.note(fl.item, note)
	w.rewriteItemCopyLocked(fl.item)
}

// appendStepOutputLocked moves one ended step's kept output into the
// item's canonical log: the step's own log holds its latest attempt's
// output, live while the step runs; the item's canonical log is the run's
// own, carrying every step's output in step order, under the notes that
// marked each step. A step's re-run stands beside the attempt before it.
// Best-effort: a step whose output cannot be read or appended keeps its own
// file, and the run goes on. The caller holds the lock.
func (w *WorkList) appendStepOutputLocked(item Item, stepName string) {
	data, ok, err := w.store.ReadStepLog(item.ID, stepName)
	if err != nil {
		w.log.Error("reading the step's kept output",
			slog.String("item", item.ID),
			slog.String("step", stepName),
			slog.String("error", err.Error()))
		return
	}
	if !ok || data == "" {
		return
	}
	if err := w.store.AppendLog(item.ID, []byte(data)); err != nil {
		w.log.Error("appending the step's output to the item's log",
			slog.String("item", item.ID),
			slog.String("error", err.Error()))
	}
}

// appendRecoveredStepOutputLocked is the recovery counterpart of
// appendStepOutputLocked. A previous factory may already have assembled the
// same durable transcript into the canonical log before crashing, so append it
// only when that exact body is not already present.
func (w *WorkList) appendRecoveredStepOutputLocked(item Item, stepName string) {
	data, ok, err := w.store.ReadStepLog(item.ID, stepName)
	if err != nil {
		w.log.Error("reading the recovered step log", "item", item.ID, "error", err.Error())
		return
	}
	if !ok || data == "" {
		return
	}
	canonical, canonicalOK, err := w.store.ReadLog(item.ID)
	if err != nil {
		w.log.Error("reading the canonical log during recovery", "item", item.ID, "error", err.Error())
		return
	}
	if canonicalOK && strings.Contains(canonical, data) {
		return
	}
	if err := w.store.AppendLog(item.ID, []byte(data)); err != nil {
		w.log.Error("appending the recovered step output", "item", item.ID, "error", err.Error())
	}
}

// rewriteItemCopyLocked rewrites the item's own directory copy of its log
// from the assembly: the backend's copy ran for the step's own output when
// the step's child ended, and the item's copy for a workflow item is the
// whole assembly — every step's output in order, the run's notes with it.
// Best-effort: the item's directory gone, a permissions problem — the
// recorded outcome stands. The caller holds the lock.
func (w *WorkList) rewriteItemCopyLocked(item Item) {
	text, ok, err := w.assembledLogLocked(item.ID)
	if err != nil || !ok {
		return
	}
	dir := ResolveItemDir(w.baseDir, item.Dir)
	if err := os.WriteFile(ItemLogFile(dir), []byte(text), 0o600); err != nil {
		w.log.Error("rewriting the item's own copy of its log",
			slog.String("item", item.ID),
			slog.String("error", err.Error()))
	}
}

// assembledLogLocked is a workflow item's kept log: the canonical log's
// contents — the run's notes and every ended step's output, in order —
// plus the in-flight step's own log appended while a step runs. The
// assembly only grows: a step's output moves from the live file into the
// canonical at the step's end, in the same order, so a follow tail's
// prefix-suffix logic holds unchanged. ok false where nothing has been
// written yet — an item that has not run a step — which is an answer, not
// a fault. The caller holds the lock.
func (w *WorkList) assembledLogLocked(id string) (string, bool, error) {
	var b strings.Builder
	if data, ok, err := w.store.ReadLog(id); err != nil {
		return "", false, err
	} else if ok {
		b.WriteString(data)
	}
	if fl, running := w.inflight[id]; running && fl.stepDef.Name != "" {
		if data, ok, err := w.store.ReadStepLog(id, fl.stepDef.Name); err == nil && ok {
			b.WriteString(data)
		}
	}
	text := b.String()
	if text == "" {
		return "", false, nil
	}
	return text, true, nil
}

// save writes the records to the store; a failure is logged, the way the
// loop always has logged one: the run goes on, and the next save retries.
func (w *WorkList) save() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.saveLocked()
}

// saveLocked writes the records, the caller holding the lock, and pushes
// whatever the logs gained to the durable mirror: the state and the story
// of the attempt move together, so a restart — here or anywhere — reads
// both at the same moment.
func (w *WorkList) saveLocked() {
	if err := w.store.Save(w.records); err != nil {
		w.log.Error("saving the state", slog.String("error", err.Error()))
	}
	if err := w.persistWorkflowInputsLocked(); err != nil {
		w.log.Error("saving durable workflow definition state", slog.String("error", err.Error()))
	}
	if err := w.store.Sync(); err != nil {
		w.log.Error("mirroring the kept logs", slog.String("error", err.Error()))
	}
}

// shutdown is the clean interrupt: stop the agents, put their items back in
// the backlog — no work lost, none run twice — and give them the grace
// before the hard end. A workflow item keeps its progress: the in-flight
// step back to pending, the steps before it standing done, the item back in
// the backlog at the step it was on.
func waitForStopBounded(waiter stopConfirmingChild, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	done := make(chan error, 1)
	go func() { done <- waiter.WaitForStop() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		return errors.New("timed out waiting for remote stop confirmation")
	}
}

func (w *WorkList) shutdownAttemptRecord(fl *flight) (AttemptRecord, error) {
	if fl == nil || fl.attempt == nil || w.attempts == nil {
		return AttemptRecord{}, errors.New("the flight has no durable attempt")
	}
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	record, err := w.attempts.GetAttempt(ctx, fl.attempt.AttemptID)
	if err != nil {
		return AttemptRecord{}, err
	}
	if record.ItemID != fl.item.ID || record.AttemptID != fl.attempt.AttemptID || record.ClaimID != fl.attempt.ClaimID {
		return AttemptRecord{}, errors.New("the attempt identity changed during shutdown")
	}
	return record, nil
}

func (w *WorkList) shutdown() error {
	// Finish first: a child that has already ended has its result waiting,
	// and its outcome — done, failed, or back to the backlog where the
	// outage caused it — is recorded before the run stops the rest. Only
	// agents still running are stopped and re-queued below. Durable attempts
	// use shutdown's own result drain below; pre-draining them here would
	// consume the results that drain needs to finish their flights.
	if w.attempts == nil {
		w.finishEnded()
	}

	// Abort and marker consumption use abortMu before mu. Shutdown must use
	// the same order so it cannot deadlock with an API abort.
	w.abortMu.Lock()
	defer w.abortMu.Unlock()
	w.mu.Lock()
	terminal := make(map[string]string)
	pending := make(map[string]bool)
	blocked := make(map[string]error)
	var fenceErr error
	all := make(map[string]*flight, len(w.inflight)+len(w.stopping))
	for id, fl := range w.inflight {
		all[id] = fl
	}
	for id, fl := range w.stopping {
		all[id] = fl
	}
	// Fence every durable claim before stopping any child. A fence failure is
	// different from a later remote-confirmation failure: the former retains
	// the old all-or-nothing behavior, while the latter drains safe flights.
	for id, fl := range all {
		if fl == nil {
			blocked[id] = errors.New("the flight is nil")
			continue
		}
		if fl.attempt == nil || w.attempts == nil {
			continue
		}
		latest, err := w.shutdownAttemptRecord(fl)
		if err != nil {
			blocked[id] = err
			continue
		}
		if attemptRemoteStopPending(latest) {
			pending[id] = true
			continue
		}
		if attemptTerminal(latest) {
			if latest.Status != AttemptStatusAborted {
				terminal[id] = latest.Status
			}
			continue
		}
		if latest.Status != AttemptStatusActive {
			continue
		}
		if err := w.fenceAttempt(fl); err != nil {
			latest, readErr := w.shutdownAttemptRecord(fl)
			if readErr == nil && attemptTerminal(latest) && !attemptRemoteStopPending(latest) {
				if latest.Status != AttemptStatusAborted {
					terminal[id] = latest.Status
				}
				continue
			}
			fenceErr = errors.Join(fenceErr, fmt.Errorf("item %q: %v", id, err))
			blocked[id] = err
			continue
		}
		// Re-read after fencing. An ambiguous active attempt may now have a
		// pending remote stop even though its local status was active before.
		latest, err = w.shutdownAttemptRecord(fl)
		if err != nil {
			blocked[id] = err
			continue
		}
		if attemptRemoteStopPending(latest) {
			pending[id] = true
			continue
		}
		if attemptTerminal(latest) {
			if latest.Status != AttemptStatusAborted {
				terminal[id] = latest.Status
			}
			continue
		}
		if latest.Status != AttemptStatusAborted {
			blocked[id] = fmt.Errorf("attempt %s remained %s after fencing", latest.AttemptID, latest.Status)
		}
	}
	if fenceErr != nil {
		w.mu.Unlock()
		return fenceErr
	}
	// Recovered stopping flights join the same drain set unless their fence is
	// already known to be blocked. Their records remain untouched meanwhile.
	stoppingFlights := make(map[string]bool, len(w.stopping))
	for id := range w.stopping {
		stoppingFlights[id] = true
	}
	for id, fl := range w.stopping {
		if blocked[id] != nil {
			continue
		}
		if current := w.inflight[id]; current != nil && current != fl {
			blocked[id] = errors.New("item gained a different active flight during shutdown")
			continue
		}
		delete(w.stopping, id)
		w.inflight[id] = fl
	}
	waiters := make(map[string]stopConfirmingChild)
	for id, fl := range w.inflight {
		if terminal[id] != "" && !stoppingFlights[id] || blocked[id] != nil {
			continue
		}
		if fl == nil || fl.child == nil {
			blocked[id] = errors.New("the flight has no child to stop")
			continue
		}
		if pending[id] {
			_, ok := findStopConfirmingChild(fl.child)
			if !ok || fl.stopErr != nil {
				blocked[id] = errors.New("an ambiguous remote attempt has no stop-confirming child")
				continue
			}
		}
		fl.child.Stop()
		if waiter, ok := findStopConfirmingChild(fl.child); ok {
			waiters[id] = waiter
		}
	}
	// Issue every stop before waiting for any one of them. A failure for one
	// flight is retained without preventing ordinary flights from draining.
	for id, waiter := range waiters {
		if blocked[id] != nil {
			continue
		}
		if err := waitForStopBounded(waiter, stopGrace); err != nil {
			blocked[id] = fmt.Errorf("confirming the stop for item %q: %v", id, err)
			continue
		}
		fl := w.inflight[id]
		if fl.attempt == nil || w.attempts == nil {
			// Ordinary children can confirm their own stop without a durable
			// attempt row. There is no attempt record to re-read on this path.
			continue
		}
		latest, err := w.shutdownAttemptRecord(fl)
		if err != nil {
			blocked[id] = err
			continue
		}
		if attemptRemoteStopPending(latest) {
			blocked[id] = errors.New("remote stop returned without durable confirmation")
			continue
		}
		if !attemptTerminal(latest) {
			blocked[id] = fmt.Errorf("attempt %s is still %s after stop confirmation", latest.AttemptID, latest.Status)
			continue
		}
		if latest.Status == AttemptStatusDone || latest.Status == AttemptStatusFailed || latest.Status == AttemptStatusRemoved {
			terminal[id] = latest.Status
		}
	}
	// A confirmed remote stop may consume its exact marker now. A mismatch
	// retains both marker and flight rather than deleting a newer request.
	for id, fl := range w.inflight {
		if blocked[id] != nil || !remoteAttemptFlight(fl) || w.backlog == nil ||
			(terminal[id] != "" && terminal[id] != AttemptStatusAborted) {
			continue
		}
		if err := takeAbortForFlight(w.backlog, id, fl); err != nil {
			blocked[id] = err
		}
	}
	// Only safe, nonterminal flights return to the backlog. Terminal durable
	// outcomes stay for finish; blocked flights retain their records and fences.
	for id, fl := range w.inflight {
		if blocked[id] != nil {
			continue
		}
		status := terminal[id]
		if status == AttemptStatusDone || status == AttemptStatusFailed {
			continue
		}
		if status == AttemptStatusRemoved {
			delete(w.records, id)
			continue
		}
		if fl.stepDef.Name != "" {
			if st, recorded := w.records[id]; recorded {
				w.records[id] = backToBacklogLocked(st, fl.stepDef.Name)
			}
			w.clearRemoteAttemptIdentityLocked(id, fl)
			continue
		}
		delete(w.records, id)
		w.clearRemoteAttemptIdentityLocked(id, fl)
	}
	if w.store != nil {
		w.saveLocked()
	}
	w.mu.Unlock()

	finishResult := func(r result) {
		w.mu.Lock()
		fl, ok := w.inflight[r.id]
		if !ok || fl == nil || r.flight != nil && fl != r.flight {
			w.mu.Unlock()
			return
		}
		if blocked[r.id] != nil {
			if fl.completed == nil {
				copy := r
				fl.completed = &copy
			}
			w.mu.Unlock()
			return
		}
		w.mu.Unlock()
		switch terminal[r.id] {
		case AttemptStatusDone, AttemptStatusFailed:
			w.finish(r)
		case AttemptStatusRemoved:
			w.mu.Lock()
			if current, ok := w.inflight[r.id]; ok && (r.flight == nil || current == r.flight) {
				delete(w.inflight, r.id)
				delete(w.records, r.id)
				if w.store != nil {
					w.saveLocked()
				}
			}
			w.mu.Unlock()
		default:
			w.dropFlight(r)
		}
	}
	processReady := func() {
		var ready []result
		w.mu.Lock()
		for id, fl := range w.inflight {
			if blocked[id] != nil {
				continue
			}
			if fl.completed == nil && fl.done == nil {
				fl.completed = &result{id: id, flight: fl}
			}
			if fl.completed != nil {
				ready = append(ready, *fl.completed)
				fl.completed = nil
			}
		}
		w.mu.Unlock()
		for _, r := range ready {
			finishResult(r)
		}
	}
	timedOut := false
	if w.results != nil {
		timer := time.NewTimer(stopGrace)
	drain:
		for {
			processReady()
			w.mu.Lock()
			remaining := 0
			for id := range w.inflight {
				if blocked[id] == nil {
					remaining++
				}
			}
			w.mu.Unlock()
			if remaining == 0 {
				break
			}
			select {
			case r := <-w.results:
				finishResult(r)
			case <-timer.C:
				timedOut = true
				w.killFlightsExcept(terminal)
				// Drain only results already queued; never wait again for a
				// terminal child whose watcher is blocked.
				for {
					select {
					case r := <-w.results:
						finishResult(r)
					default:
						break drain
					}
				}
			}
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	} else {
		// Tests and embedders may construct a WorkList without a result
		// channel. Join each done channel with one shared deadline rather than
		// waiting forever or discarding a result twice.
		deadline := time.Now().Add(stopGrace)
		w.mu.Lock()
		flights := make([]*flight, 0, len(w.inflight))
		for _, fl := range w.inflight {
			flights = append(flights, fl)
		}
		w.mu.Unlock()
		for _, fl := range flights {
			if blocked[fl.item.ID] != nil {
				continue
			}
			if fl.done == nil {
				finishResult(result{id: fl.item.ID, flight: fl})
				continue
			}
			remaining := time.Until(deadline)
			if remaining <= 0 {
				blocked[fl.item.ID] = errors.New("timed out joining a flight")
				continue
			}
			select {
			case <-fl.done:
				finishResult(result{id: fl.item.ID, flight: fl, err: fl.child.Wait()})
			case <-time.After(remaining):
				blocked[fl.item.ID] = errors.New("timed out joining a flight")
			}
		}
	}
	if timedOut {
		w.mu.Lock()
		for id := range w.inflight {
			if blocked[id] == nil {
				blocked[id] = fmt.Errorf("timed out waiting for item %q to finish", id)
			}
		}
		w.mu.Unlock()
	}
	var errs error
	for _, err := range blocked {
		errs = errors.Join(errs, err)
	}
	// Save once more after the drain: the interruption notes the drain
	// writes are the last state the run owes, and the store's sync mirrors
	// them (the logs to S3 where a bucket stands) before the run returns.
	w.save()
	return errs
}

func remoteAttemptFlight(fl *flight) bool {
	if fl == nil {
		return false
	}
	for child := fl.child; child != nil; {
		if _, ok := child.(*remoteAttemptChild); ok {
			return true
		}
		unwrap, ok := child.(interface{ Unwrap() Child })
		if !ok {
			return false
		}
		child = unwrap.Unwrap()
	}
	return false
}

// clearRemoteAttemptIdentityLocked clears the live session only after a custom
// runtime stop has been confirmed and the item is back in the backlog. The
// attempt/claim IDs remain as terminal ownership history: the DynamoDB state
// writer requires a backlog write to name the attempt that owns its current
// row, and admission only reuses a session while that attempt is active.
func (w *WorkList) clearRemoteAttemptIdentityLocked(id string, fl *flight) {
	if !remoteAttemptFlight(fl) {
		return
	}
	st, recorded := w.records[id]
	if !recorded || st.State != StateBacklog {
		return
	}
	if fl.attempt == nil || st.AttemptID != fl.attempt.AttemptID || st.ClaimID != fl.attempt.ClaimID {
		return
	}
	st.Session = ""
	w.records[id] = st
	w.saveLocked()
}

// terminalAttemptStatus returns the durable terminal status for a flight, or
// empty when the attempt is active or cannot be read. Callers still use the
// conditional abort fence when the read is inconclusive.
func (w *WorkList) terminalAttemptStatus(fl *flight) string {
	if fl == nil || fl.attempt == nil || w.attempts == nil {
		return ""
	}
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	record, err := w.attempts.GetAttempt(ctx, fl.attempt.AttemptID)
	if err != nil || record.ItemID != fl.item.ID || record.ClaimID != fl.attempt.ClaimID || !attemptTerminal(record) {
		return ""
	}
	return record.Status
}

// finishEnded finishes every child that has ended but whose result is
// still waiting: the waiter closes done before sending the result, so a
// closed done means a result is coming, and each receive finishes one.
// A final non-blocking drain takes any result already waiting for a flight
// the abort has detached, so those waiters are not left blocked. Children
// still running are left for shutdown to stop and re-queue — an end that
// coincides with the stop is the interrupt's, not a finished piece of work.
func (w *WorkList) finishEnded() {
	for {
		w.mu.Lock()
		var ended bool
		for _, fl := range w.inflight {
			select {
			case <-fl.done:
				ended = true
			default:
			}
		}
		w.mu.Unlock()
		if !ended {
			break
		}
		w.finish(<-w.results)
	}
	for {
		select {
		case r := <-w.results:
			w.finish(r)
		default:
			return
		}
	}
}

// inflightCount is how many children the run still waits on.
func (w *WorkList) inflightCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.inflight)
}

// dropFlight frees one finished child's slot, where the abort has not taken
// it up first. The clean interrupt's note goes here: the item's record is
// already gone — the run put it back in the backlog — and the agent's final
// output is kept.
func (w *WorkList) dropFlight(r result) {
	w.mu.Lock()
	defer w.mu.Unlock()
	fl, ok := w.inflight[r.id]
	if !ok || r.flight != nil && fl != r.flight {
		// A result from an aborted or replaced flight must not free the newer
		// flight that happens to carry the same item id.
		return
	}
	delete(w.inflight, r.id)
	if it, ok := w.itemByIDLocked(r.id); ok {
		w.note(it, "interrupted, back in the backlog")
	}
}

// killFlights ends every still-running child hard, after the grace a Stop
// has had.
func (w *WorkList) killFlights() {
	w.killFlightsExcept(nil)
}

// killFlightsExcept ends active children after the grace period. Terminal
// durable attempts are left to their already-completed waiters; killing one
// could replace its recorded outcome with a synthetic interrupt error.
func (w *WorkList) killFlightsExcept(terminal map[string]string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, fl := range w.inflight {
		if terminal[id] != "" {
			continue
		}
		fl.child.Kill()
	}
}

// List is the work list: every item the items file carries, in the file's
// order, each with its record — backlog where there is none.
func (w *WorkList) List() []ItemView {
	w.mu.Lock()
	defer w.mu.Unlock()
	return Join(w.items, w.records)
}

// Log is one item's kept agent output: the output's bytes as text, and ok
// false where there is none — an item in the backlog, an agent that has not
// written yet — which is an answer, not a fault. An id the file does not
// carry is a miss the API answers 404. A workflow item's log is the
// assembly: the canonical log's contents — the run's notes and every ended
// step's output, in order — plus the in-flight step's own log while a step
// runs.
func (w *WorkList) Log(id string) (string, bool, error) {
	w.mu.Lock()
	if !w.carries(id) {
		w.mu.Unlock()
		return "", false, &errMissing{msg: fmt.Sprintf("the items file carries no item with id %q", id)}
	}
	it, _ := w.itemByIDLocked(id)
	w.mu.Unlock()
	if withWorkflowDefault(it, w.defaultWorkflow).Workflow != "" {
		w.mu.Lock()
		text, ok, err := w.assembledLogLocked(id)
		w.mu.Unlock()
		return text, ok, err
	}
	return w.store.ReadLog(id)
}

// Add puts an item in the items file and the backlog: the file's validation
// on the item's fields, a refusal where the file already carries the id, and
// a refusal where the state records the id ended — done or failed, naming
// the record — and, where it is accepted, the items file re-written with the
// item, still a valid items file.
func (w *WorkList) Add(item Item) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	f := fileItemFromItem(item)
	if f.ID == "" {
		return &errInvalid{msg: "the item has no id"}
	}
	if err := checkItemWithWorkflowDefault(f, w.defaultWorkflow); err != nil {
		return &errInvalid{msg: err.Error()}
	}
	for _, it := range w.items {
		if it.ID == item.ID {
			return &errConflict{msg: fmt.Sprintf("the items file already carries an item with id %q", item.ID)}
		}
	}
	if st, recorded := w.records[item.ID]; recorded && (st.State == StateDone || st.State == StateFailed) {
		return &errConflict{msg: fmt.Sprintf("item %q is recorded %s: an ended item is not added again", item.ID, st.State)}
	}
	// The added item resolves like every other intake, and a refusal
	// leaves the file untouched: the file keeps what the caller
	// authored — an item may stay model-less and follow the default —
	// while the run's view speaks the effective name.
	work := item
	warn, err := w.models.resolve(&work)
	if err != nil {
		return &errInvalid{msg: err.Error()}
	}
	if dynamo, ok := w.store.(*dynamoStore); ok {
		// Capture the snapshot generation before the backlog write. Remove may
		// happen before the first admission, when no snapshot write has updated
		// the store's observation yet.
		if err := dynamo.observeWorkflowInput(item.ID); err != nil {
			return err
		}
	}
	kept := make([]fileItem, 0, len(w.items)+1)
	for _, it := range w.items {
		kept = append(kept, w.fileItemOf(it))
	}
	kept = append(kept, f)
	if readds, ok := w.backlog.(interface {
		PutAllWithReadds([]fileItem, map[string]bool) error
	}); ok {
		err = readds.PutAllWithReadds(kept, map[string]bool{item.ID: true})
	} else {
		err = w.backlog.PutAll(kept)
	}
	if err != nil {
		return err
	}
	if warn != "" {
		w.log.Warn(warn)
	}
	w.written[item.ID] = item.Model
	w.items = append(w.items, work)
	w.log.Info("item added", slog.String("item", item.ID))
	return nil
}

// SetPriority sets an item's priority: the items file re-written with the
// new priority, carrying the run's view of every other item unchanged, the
// view itself updated, and a not-carried id refused, naming it. Only the
// priority changes — the id, prompt, directory, tags and the item's
// record, kept output and position in the file all stand.
func (w *WorkList) SetPriority(id string, priority int) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	found := false
	kept := make([]Item, 0, len(w.items))
	for _, it := range w.items {
		if it.ID == id {
			found = true
			it.Priority = priority
		}
		kept = append(kept, it)
	}
	if !found {
		return &errMissing{msg: fmt.Sprintf("the items file carries no item with id %q", id)}
	}
	files := make([]fileItem, 0, len(kept))
	for _, it := range kept {
		files = append(files, w.fileItemOf(it))
	}
	if err := w.backlog.PutAll(files); err != nil {
		return err
	}
	w.items = kept
	w.log.Info("item's priority set", slog.String("item", id), slog.Int("priority", priority))
	return nil
}

// putAllRemovingWorkflowSnapshot uses the shared DynamoDB transaction for an
// item removal and its snapshot deletion. It returns false for non-Dynamo
// stores; a Dynamo store without the matching transactional backlog fails
// closed instead of committing an orphaned snapshot.
func (w *WorkList) putAllRemovingWorkflowSnapshot(files []fileItem, id string) (bool, error) {
	dynamo, ok := w.store.(*dynamoStore)
	if !ok {
		return false, nil
	}
	backlog, ok := w.backlog.(*dynamoBacklog)
	if !ok || dynamo.w != backlog.w {
		return true, fmt.Errorf("removing item %q with its workflow snapshot requires the shared DynamoDB backlog and store", id)
	}
	// Use the generation captured when the item was loaded (or added). A fresh
	// read here could bless a newer row installed after that observation and
	// then delete it; an unobserved item must fail closed instead.
	generation, observed := dynamo.workflowInputGeneration(id)
	if !observed {
		return true, fmt.Errorf("removing item %q requires an observed workflow snapshot generation", id)
	}
	if err := backlog.PutAllWithWorkflowSnapshotRemoval(files, id, generation); err != nil {
		return true, err
	}
	dynamo.markWorkflowInputRemoved(id)
	return true, nil
}

// Remove takes an item out of the work list: the items file, its record, and
// its kept output — a running item is refused, naming it and the abort that
// goes first, and an id the file does not carry is refused, naming it.
func (w *WorkList) Remove(id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, running := w.inflight[id]; running {
		return &errConflict{msg: fmt.Sprintf("item %q is running: abort it first, then remove it", id)}
	}
	if _, stopping := w.stopping[id]; stopping {
		return &errConflict{msg: fmt.Sprintf("item %q is stopping: wait for the old agent to confirm termination before removing it", id)}
	}
	kept := make([]Item, 0, len(w.items))
	var removed Item
	found := false
	for _, it := range w.items {
		if it.ID == id {
			found = true
			removed = it
			continue
		}
		kept = append(kept, it)
	}
	if !found {
		return &errMissing{msg: fmt.Sprintf("the items file carries no item with id %q", id)}
	}
	files := make([]fileItem, 0, len(kept))
	for _, it := range kept {
		files = append(files, w.fileItemOf(it))
	}
	atomicSnapshotRemoval, err := w.putAllRemovingWorkflowSnapshot(files, id)
	if err != nil {
		return err
	}
	if !atomicSnapshotRemoval {
		if err := w.backlog.PutAll(files); err != nil {
			return err
		}
	}
	w.items = kept
	delete(w.records, id)
	if atomicSnapshotRemoval {
		delete(w.workflowInputs, id)
		if w.workflowInputsDeleted == nil {
			w.workflowInputsDeleted = map[string]bool{}
		}
		if w.workflowInputsAtomicDeleted == nil {
			w.workflowInputsAtomicDeleted = map[string]bool{}
		}
		w.workflowInputsDeleted[id] = true
		w.workflowInputsAtomicDeleted[id] = true
		w.workflowInputsDirty = true
	} else {
		w.dropWorkflowInputsLocked(id)
	}
	w.saveLocked()
	w.log.Info("item removed", slog.String("item", id))
	// The kept output goes with it: the canonical file, the step
	// directory, and the durable mirrors alike. An item that wrote none
	// has no file, and the delete says nothing.
	if err := w.store.DeleteLogs(id); err != nil {
		w.log.Error("removing the kept output", slog.String("item", id), slog.String("error", err.Error()))
	}
	dir := ResolveItemDir(w.baseDir, removed.Dir)
	// The docker backend's scoped config goes with it too — a config
	// subdirectory of the item's own directory, left behind by the item's
	// workspace subdirectory, which is not the factory's to remove. A
	// bare-backend item, or one the docker backend never launched, has no
	// config directory — RemoveAll of one that is not there is a silent
	// no-op.
	os.RemoveAll(ItemConfigDir(dir))
	// The local workspace store goes with it too — the factory's own
	// durable directory beside the scratch. The scratch itself and any
	// relocated-<stamp> directory hold the operator's and the agent's
	// files, and stand as they always did.
	os.RemoveAll(ItemWorkspaceStoreDir(dir))
	// The workspace-contract marker goes with it: a re-added item id
	// starts clean again, as a new item does.
	os.Remove(workspaceStartedMarker(dir))
	// The item's own copy of its log goes with it too, the same as the
	// canonical one beside the items file; an item never launched has none.
	os.Remove(ItemLogFile(dir))
	return nil
}

// Abort stops a running item's agent the way a clean interrupt stops it —
// the polite signal, the grace, then the hard end — and puts the item back in
// the backlog: its record is gone from the state, and the run admits it
// again on a later pass. A backend that cannot confirm remote termination
// leaves the item fenced and returns an error so a repeated Abort can retry;
// it never admits a replacement behind a possibly live agent. An item that
// is not running is refused, naming the item and its state.
func (w *WorkList) Abort(id string) error {
	w.abortMu.Lock()
	defer w.abortMu.Unlock()
	w.mu.Lock()
	fl, ok, fenceErr := w.detachLocked(id)
	if fenceErr != nil {
		w.mu.Unlock()
		return &errConflict{msg: fmt.Sprintf("item %q could not be fenced; retry the abort: %v", id, fenceErr)}
	}
	if ok {
		w.stopping[id] = fl
	} else {
		// A previous attempt may have detached the flight but could not confirm
		// the remote stop. Retrying Abort resumes that same flight rather than
		// treating the item as an unrelated backlog entry.
		fl = w.stopping[id]
		if fl == nil {
			reconciled, reconcileErr := w.reconcileAbortWithoutFlightLocked(id)
			if reconcileErr != nil {
				w.mu.Unlock()
				return &errConflict{msg: fmt.Sprintf("item %q could not be fenced; retry the abort: %v", id, reconcileErr)}
			}
			if reconciled {
				w.mu.Unlock()
				return nil
			}
			state := ""
			if r, recorded := w.records[id]; recorded {
				state = r.State
			}
			if state == "" && !w.carries(id) {
				w.mu.Unlock()
				return &errMissing{msg: fmt.Sprintf("the items file carries no item with id %q", id)}
			}
			if state == "" {
				state = StateBacklog
			}
			w.mu.Unlock()
			return &errConflict{msg: fmt.Sprintf("item %q is not running: it is %s", id, state)}
		}
	}
	w.mu.Unlock()

	if err := w.stopFlightAndWait(fl); err != nil {
		// The flight remains in stopping, so a pass cannot admit a replacement
		// while the old agent may still be running. A repeated Abort retries it.
		return &errConflict{msg: fmt.Sprintf("item %q has not stopped; retry the abort after the old agent confirms termination: %v", id, err)}
	}

	w.mu.Lock()
	w.clearRemoteAttemptIdentityLocked(id, fl)
	delete(w.stopping, id)
	// The child has ended, so the note follows its final output: the item
	// is back in the backlog, the run admitting it on a later pass.
	w.note(fl.item, "aborted, back in the backlog")
	w.mu.Unlock()
	return nil
}

// Retry puts a failed item back in the backlog: its record is removed from
// the state, so the run admits it again on a later pass. A workflow item's
// record stands instead: the failed step is back to pending, the steps
// before it standing done, and the item's next admission runs the failed
// step — the completed steps are not run twice. The items file and the
// item's kept output are left as they are; the output is replaced when
// the new attempt starts. An item that has not failed is refused, naming the
// item and its state, and an id the file does not carry is refused, naming it.
func (w *WorkList) Retry(id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.carries(id) {
		return &errMissing{msg: fmt.Sprintf("the items file carries no item with id %q", id)}
	}
	state := StateBacklog
	if r, recorded := w.records[id]; recorded {
		state = r.State
	}
	if state != StateFailed {
		return &errConflict{msg: fmt.Sprintf("item %q is not failed: it is %s", id, state)}
	}
	if r, recorded := w.records[id]; recorded && len(r.Steps) > 0 {
		// A workflow item returns to the backlog at its failed step: the
		// failed step pending again, the record standing with its step
		// progress, the item eligible at the step it failed on.
		for i := range r.Steps {
			if r.Steps[i].State == StepFailed {
				r.Steps[i] = StepState{Name: r.Steps[i].Name, State: StepPending}
			}
		}
		r.State = StateBacklog
		r.Why = ""
		r.EndedAt = ""
		syncStep(&r)
		w.records[id] = r
		w.saveLocked()
		w.log.Info("item retried", slog.String("item", id))
		if it, found := w.itemByIDLocked(id); found {
			w.note(it, "retried, back in the backlog")
		}
		return nil
	}
	delete(w.records, id)
	w.saveLocked()
	w.log.Info("item retried", slog.String("item", id))
	// The kept output stands until the new attempt writes over it; the note
	// goes onto it now, so the log reads the item's way back to the backlog.
	if it, found := w.itemByIDLocked(id); found {
		w.note(it, "retried, back in the backlog")
	}
	return nil
}

// detachLocked removes the in-flight flight and its record and saves the
// state, the caller holding the lock: ok false where the id is not in
// flight. A workflow item's record stands — its in-flight step back to
// pending, the steps before it standing done, the item back in the backlog
// at the step it was on — a plain item's record is removed as it always was.
// The API's abort and the marker's consumption both take the item out this
// way, and the stop of the child goes on after the lock is free.
// The item's log is noted once the child has ended — the abort's paths note
// it themselves, after the wait, so the line follows the agent's final
// output rather than splitting it.
func (w *WorkList) detachLocked(id string) (*flight, bool, error) {
	fl, ok := w.inflight[id]
	if !ok {
		return nil, false, nil
	}
	if err := w.fenceAttempt(fl); err != nil {
		return nil, false, err
	}
	if fl.attempt != nil && w.attempts != nil {
		ctx, cancel := attemptOperationContext(context.Background())
		latest, err := w.attempts.GetAttempt(ctx, fl.attempt.AttemptID)
		cancel()
		if err != nil {
			return nil, false, fmt.Errorf("reading the attempt fence for item %q: %v", id, err)
		}
		if latest.ItemID != fl.item.ID || latest.AttemptID != fl.attempt.AttemptID || latest.ClaimID != fl.attempt.ClaimID {
			return nil, false, fmt.Errorf("item %q attempt identity changed before fencing", id)
		}
		if fl.stopErr != nil && (attemptRemoteStopPending(latest) || !attemptTerminal(latest)) {
			return nil, false, fl.stopErr
		}
		if attemptRemoteStopPending(latest) {
			if _, ok := findStopConfirmingChild(fl.child); !ok {
				return nil, false, fmt.Errorf("item %q has an ambiguous remote attempt but no stop-confirming child", id)
			}
		}
	}
	delete(w.inflight, id)
	if fl.stepDef.Name != "" {
		if st, recorded := w.records[id]; recorded {
			w.records[id] = backToBacklogLocked(st, fl.stepDef.Name)
		}
	} else {
		delete(w.records, id)
	}
	w.saveLocked()
	w.log.Info("item aborted",
		slog.String("item", id))
	return fl, true, nil
}

// backToBacklogLocked returns a workflow item's record to the backlog at
// the step it names: that step pending again — the half-finished attempt's
// record cleared, the step runs again — the steps before it standing done,
// the item's state back in the backlog. The record stands: the step
// progress is the workflow's, and the item resumes at it.
func backToBacklogLocked(st ItemState, stepName string) ItemState {
	st = cloneItemState(st)
	for i := range st.Steps {
		if st.Steps[i].Name == stepName || st.Steps[i].State == StepRunning {
			st.Steps[i] = StepState{Name: st.Steps[i].Name, State: StepPending}
		}
	}
	st.State = StateBacklog
	st.Why = ""
	st.EndedAt = ""
	st.Session = ""
	syncStep(&st)
	return st
}

// reconcileAbortWithoutFlightLocked handles an abort marker for an item with
// no local child. A workflow between steps has no remote agent to stop, but it
// still needs to return to the pending step. Any active durable attempt is an
// admission fence: retain the marker and refuse to requeue until that attempt
// is reconciled. The caller holds w.mu.
func (w *WorkList) reconcileAbortWithoutFlightLocked(id string) (bool, error) {
	// Check every item, not only workflows: a plain item's state row may
	// already have been deleted by the abort transaction. An active or
	// unconfirmed attempt is still an admission fence and must not be hidden by
	// the absence of a local child.
	if w.attempts != nil {
		active, err := w.activeAttempts()
		if err != nil {
			return true, err
		}
		pending, err := pendingAttemptStops(w.attempts)
		if err != nil {
			return true, err
		}
		for _, attempt := range active {
			if attempt.ItemID == id {
				return true, fmt.Errorf("item %q is still running under attempt %s", id, attempt.AttemptID)
			}
		}
		for _, attempt := range pending {
			if attempt.ItemID == id {
				return true, fmt.Errorf("item %q is waiting for attempt %s to confirm its remote stop", id, attempt.AttemptID)
			}
		}
	}
	item, carries := w.itemByIDLocked(id)
	if !carries || withWorkflowDefault(item, w.defaultWorkflow).Workflow == "" {
		return false, nil
	}
	r, recorded := w.records[id]
	if !recorded || r.State != StateRunning || len(r.Steps) == 0 {
		return false, nil
	}
	next := nextPendingIndex(r.Steps)
	if next < 0 {
		return false, nil
	}
	nextState := backToBacklogLocked(r, r.Steps[next].Name)
	// This path is reached only after every durable attempt for the item has
	// ended. A between-steps record must not carry the previous attempt's
	// identity into the next admission; an active attempt returns above and
	// retains its fence instead.
	nextState.AttemptID = ""
	nextState.ClaimID = ""
	w.records[id] = nextState
	w.saveLocked()
	w.note(item, "aborted, back in the backlog")
	return true, nil
}

// note appends one state-change line about an item to its kept logs: the
// store's canonical log always — through the store, so a state whose
// logs mirror elsewhere carries the note into the durable copy and never
// over it — and the item's own directory copy where it already stands;
// the copy is written when the agent ends, so a note made before the first
// end finds none, and one made after keeps the two in step. A note's
// failure is logged to the run's own log and changes nothing else: the
// notes are best-effort, and an item's outcome stands without them. The
// caller holds the lock, so two notes can never interleave with each
// other — however they interleave with the agent's own writes, which is
// the point.
func (w *WorkList) note(item Item, message string) {
	if err := w.store.AppendLog(item.ID, []byte(noteLine(item.ID, message))); err != nil {
		w.log.Error("noting the state change in the item's log",
			slog.String("item", item.ID),
			slog.String("error", err.Error()))
	}
	if copy := ItemLogFile(ResolveItemDir(w.baseDir, item.Dir)); isExistingFile(copy) {
		if err := noteState(item.ID, message, copy); err != nil {
			w.log.Error("noting the state change in the item's own copy",
				slog.String("item", item.ID),
				slog.String("error", err.Error()))
		}
	}
}

// carries reports whether the items view holds the id, the caller holding
// the lock.
func (w *WorkList) carries(id string) bool {
	_, ok := w.itemByIDLocked(id)
	return ok
}

// itemByIDLocked finds the item the view carries under id, the caller
// holding the lock.
func (w *WorkList) itemByIDLocked(id string) (Item, bool) {
	for _, it := range w.items {
		if it.ID == id {
			return it, true
		}
	}
	return Item{}, false
}

// writeItemsFile writes the items back to the items file, atomically: the
// file stays a valid items file through the write, the way the run re-reads
// it.
func writeItemsFile(path string, items []fileItem) error {
	data, err := yaml.Marshal(items)
	if err != nil {
		return fmt.Errorf("writing the work items file %s: %v", path, err)
	}
	return writeItemsFileData(path, data)
}

// writeItemsFileData writes the file's bytes, atomically: a torn write must
// never leave the run's re-read holding a half file.
func writeItemsFileData(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("writing the work items file %s: %v", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("writing the work items file %s: %v", path, err)
	}
	return nil
}

// ItemView is one item as the work list shows it: the file's fields joined
// with the run's record — backlog where there is none.
type ItemView struct {
	ID     string `json:"id"`
	Prompt string `json:"prompt"`
	// Workflow is the workflow the item's steps run, the item's own field.
	Workflow string `json:"workflow,omitempty"`
	Dir      string `json:"dir"`
	// Model is the model the item runs against, the item's own field.
	Model    string   `json:"model"`
	Tags     []string `json:"tags,omitempty"`
	Priority int      `json:"priority,omitempty"`
	// State is the record's state: backlog where there is no record.
	State string `json:"state"`
	// Why is the failed item's reason, the record's.
	Why string `json:"why,omitempty"`
	// StartedAt and EndedAt are the record's, RFC 3339.
	StartedAt string `json:"startedAt,omitempty"`
	EndedAt   string `json:"endedAt,omitempty"`
	// Session is the agent's identity where the record names one: the
	// AgentCore session an in-flight item runs under. Empty for backends
	// with no session beyond the factory host.
	Session string `json:"session,omitempty"`
	// AttemptID and ClaimID identify an asynchronous runtime attempt where one
	// is active. They are empty for foreground process/container backends.
	AttemptID string `json:"attemptId,omitempty"`
	ClaimID   string `json:"claimId,omitempty"`
	// Step is the step a workflow item is on: the step in flight where one
	// runs, the next pending step otherwise. Empty where the item names no
	// workflow.
	Step string `json:"step,omitempty"`
	// Steps is a workflow item's step progress, in the workflow's order.
	// Empty where the item names no workflow.
	Steps []StepState `json:"steps,omitempty"`
}

// UnmarshalJSON refuses the old API view field instead of rendering an empty
// prompt when a server still returns the pre-rename shape.
func (v *ItemView) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if _, found := fields["instructions"]; found {
		var id string
		_ = json.Unmarshal(fields["id"], &id)
		return fmt.Errorf("item %q uses the old instructions field: rename instructions to prompt", id)
	}
	type plain ItemView
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*v = ItemView(decoded)
	return nil
}

// The API's refusal errors, the status the API answers each with: a
// validation fault is a bad request, a conflict with the file's or the
// state's current shape is a conflict, an id the file does not carry is a
// miss.

// errInvalid is a fault in what the caller gave.
type errInvalid struct{ msg string }

func (e *errInvalid) Error() string { return e.msg }

// errConflict is a request the work list's current shape refuses.
type errConflict struct{ msg string }

func (e *errConflict) Error() string { return e.msg }

// errMissing is an id the items file does not carry.
type errMissing struct{ msg string }

func (e *errMissing) Error() string { return e.msg }

// apiStatus is the status the API answers a work list error with.
func apiStatus(err error) int {
	var inv *errInvalid
	var conf *errConflict
	var miss *errMissing
	var unauth *errUnauthorized
	switch {
	case errors.As(err, &unauth):
		return http.StatusUnauthorized
	case errors.As(err, &inv):
		return statusBadRequest
	case errors.As(err, &conf):
		return statusConflict
	case errors.As(err, &miss):
		return statusNotFound
	default:
		return statusInternalServerError
	}
}
