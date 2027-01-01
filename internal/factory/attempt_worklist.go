package factory

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// AttemptLauncher is implemented by launchers that accept an already-claimed
// durable attempt. WorkList uses it only when its state store supplies an
// AttemptStore; all existing launchers retain the original Launch contract.
type AttemptLauncher interface {
	LaunchAttempt(item Item, logPath string, attempt Attempt) (Child, string, error)
}

// AttemptWatcher is implemented by launchers that can reattach an existing
// invocation without invoking it. Custom AgentCore uses this to preserve its
// remote stop-confirming child during recovery.
type AttemptWatcher interface {
	WatchAttempt(item Item, logPath string, record AttemptRecord) (Child, string, error)
}

type attemptFenceError struct{ err error }

func (e *attemptFenceError) Error() string { return e.err.Error() }
func (e *attemptFenceError) Unwrap() error { return e.err }

func supportsAttemptLauncher(dispatch Launcher) bool {
	if capable, ok := dispatch.(interface{ AttemptCapable() bool }); ok {
		return capable.AttemptCapable()
	}
	_, ok := dispatch.(AttemptLauncher)
	return ok
}

func pendingAttemptStops(store AttemptStore) ([]AttemptRecord, error) {
	if recovery, ok := store.(AttemptStopRecoveryStore); ok {
		ctx, cancel := attemptOperationContext(context.Background())
		defer cancel()
		return recovery.PendingAttemptStops(ctx)
	}
	return nil, nil
}

func (w *WorkList) getAttempt(id string) (AttemptRecord, error) {
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	return w.attempts.GetAttempt(ctx, id)
}

func (w *WorkList) activeAttempts() ([]AttemptRecord, error) {
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	return w.attempts.ActiveAttempts(ctx)
}

func (w *WorkList) recoverAttempt(record AttemptRecord) (AttemptRecord, bool, error) {
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	recovery := w.attempts.(AttemptRecoveryStore)
	return recovery.RecoverAttempt(ctx, record)
}

func (w *WorkList) beginAttempt(request AttemptRequest) (Attempt, error) {
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	return w.attempts.BeginAttempt(ctx, request)
}

func (w *WorkList) failAttemptIfClaimed(attempt Attempt, runErr error) error {
	fencer := w.attempts.(AttemptConditionalFencer)
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	return fencer.FailAttemptIfClaimed(ctx, attempt.AttemptID, attempt.ClaimID, attempt.Revision, runErr)
}

func (w *WorkList) failAttempt(attempt Attempt, runErr error) error {
	fencer := w.attempts.(AttemptFencer)
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	return fencer.FailAttempt(ctx, attempt.AttemptID, attempt.ClaimID, runErr)
}

func (w *WorkList) fenceRecoveredAttempt(record AttemptRecord, runErr error, expired bool) error {
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	return fenceRecoveredAttempt(ctx, w.attempts, record, runErr, expired)
}

func pendingAbortMarkers(backlog Backlog) ([]AttemptAbortMarker, error) {
	if backlog == nil {
		return nil, nil
	}
	if durable, ok := backlog.(AttemptAbortBacklog); ok {
		return durable.PendingAbortMarkers()
	}
	ids, err := backlog.PendingAborts()
	if err != nil {
		return nil, err
	}
	markers := make([]AttemptAbortMarker, 0, len(ids))
	for _, id := range ids {
		markers = append(markers, AttemptAbortMarker{ItemID: id})
	}
	return markers, nil
}

func pendingAbortMarkerForItem(backlog Backlog, id string) (bool, error) {
	markers, err := pendingAbortMarkers(backlog)
	if err != nil {
		return false, err
	}
	for _, marker := range markers {
		if marker.ItemID == id {
			return true, nil
		}
	}
	return false, nil
}

func askAbortMarker(backlog Backlog, marker AttemptAbortMarker) error {
	if durable, ok := backlog.(AttemptAbortBacklog); ok {
		return durable.AskAbortMarker(marker)
	}
	return backlog.AskAbort(marker.ItemID)
}

func takeAbortMarker(backlog Backlog, marker AttemptAbortMarker) error {
	if durable, ok := backlog.(AttemptAbortBacklog); ok {
		// A targetless legacy marker is consumable only when the row is
		// unchanged. TakeAbortMarker's exact generation guard prevents it from
		// deleting a targeted replacement that arrives after the read.
		return durable.TakeAbortMarker(marker)
	}
	return backlog.TakeAbort(marker.ItemID)
}

// takeAbortForAttempt consumes only the marker belonging to this attempt. If a
// different marker is standing, it remains untouched and the caller retains the
// admission fence instead of deleting a newer request.
func takeAbortForFlight(backlog Backlog, id string, fl *flight) error {
	if fl != nil && fl.attempt != nil {
		return takeAbortForAttempt(backlog, id, fl.attempt.AttemptID, fl.attempt.ClaimID)
	}
	if durable, ok := backlog.(AttemptAbortBacklog); ok {
		markers, err := durable.PendingAbortMarkers()
		if err != nil {
			return err
		}
		for _, marker := range markers {
			if marker.ItemID != id {
				continue
			}
			if marker.TargetAttemptID != "" || marker.ClaimID != "" || marker.ControlAttemptID != "" {
				return &errConflict{msg: fmt.Sprintf("item %q has an attempt-targeted abort marker without a safe flight identity", id)}
			}
			// With no durable attempt identity there is no newer attempt to
			// adopt; consume only the exact targetless legacy generation.
			return takeAbortMarker(backlog, marker)
		}
		return nil
	}
	return backlog.TakeAbort(id)
}

type attemptAbortMarkerAdopter interface {
	AdoptAbortMarker(AttemptAbortMarker) error
}

// adoptLegacyAbortMarkerForFlight gives a Dynamo legacy item-only marker an
// exact current attempt identity before AbortAttempt evaluates it. Direct
// AbortAttempt callers retain their strict legacy behavior; WorkList has the
// flight identity needed to make adoption safe.
func adoptLegacyAbortMarkerForFlight(backlog Backlog, fl *flight) error {
	if backlog == nil || fl == nil || fl.attempt == nil {
		return nil
	}
	adopter, ok := backlog.(attemptAbortMarkerAdopter)
	if !ok {
		return nil
	}
	markers, err := pendingAbortMarkers(backlog)
	if err != nil {
		return err
	}
	for _, marker := range markers {
		if marker.ItemID != fl.item.ID || marker.TargetAttemptID != "" {
			continue
		}
		if marker.RequestedAt == "" && marker.ControlAttemptID == "" {
			return &errConflict{msg: fmt.Sprintf("item %q has a legacy abort marker without a safe generation identity", fl.item.ID)}
		}
		adopted := marker
		adopted.TargetAttemptID = fl.attempt.AttemptID
		adopted.ClaimID = fl.attempt.ClaimID
		return adopter.AdoptAbortMarker(adopted)
	}
	return nil
}

func takeAbortForAttempt(backlog Backlog, id, attemptID, claimID string) error {
	durable, ok := backlog.(AttemptAbortBacklog)
	if !ok {
		return backlog.TakeAbort(id)
	}
	markers, err := durable.PendingAbortMarkers()
	if err != nil {
		return err
	}
	found := false
	for _, marker := range markers {
		if marker.ItemID != id {
			continue
		}
		found = true
		if marker.TargetAttemptID == "" {
			// Adopt a legacy item-only marker only with its unchanged
			// generation identity and this exact current attempt/claim.
			if marker.RequestedAt == "" && marker.ControlAttemptID == "" {
				return &errConflict{msg: fmt.Sprintf("item %q has a legacy abort marker without a safe generation identity", id)}
			}
			adopted := marker
			adopted.TargetAttemptID = attemptID
			adopted.ClaimID = claimID
			return durable.TakeAbortMarker(adopted)
		}
		if marker.TargetAttemptID == attemptID && marker.ClaimID == claimID {
			return durable.TakeAbortMarker(marker)
		}
	}
	if found {
		return &errConflict{msg: fmt.Sprintf("item %q has a different abort marker; refusing to consume it", id)}
	}
	return nil
}

func ensureAttemptAbortMarker(backlog Backlog, record AttemptRecord) error {
	markers, err := pendingAbortMarkers(backlog)
	if err != nil {
		return err
	}
	for _, marker := range markers {
		if marker.ItemID != record.ItemID {
			continue
		}
		if marker.TargetAttemptID == record.AttemptID && marker.ClaimID == record.ClaimID {
			return nil
		}
		return &errConflict{msg: fmt.Sprintf("item %q has a different abort marker", record.ItemID)}
	}
	return askAbortMarker(backlog, AttemptAbortMarker{ItemID: record.ItemID, TargetAttemptID: record.AttemptID, ClaimID: record.ClaimID})
}

// reconcileExpiredAttemptStops turns an expired, possibly live remote invocation
// into the same durable abort path used by an operator. Even when the local
// child cannot confirm a remote stop, the marker and durable fence are written
// and the flight is retained with an explicit unsupported-confirmation error.
func (w *WorkList) reconcileExpiredAttemptStops() {
	if w.attempts == nil || w.backlog == nil {
		return
	}
	ctx, cancel := attemptOperationContext(context.Background())
	active, err := w.attempts.ActiveAttempts(ctx)
	cancel()
	if err != nil {
		if w.log != nil {
			w.log.Error("reading attempts for expiry reconciliation", slog.String("error", err.Error()))
		}
		return
	}
	for _, record := range active {
		if !attemptClaimExpired(record) || !attemptRemoteStopRequired(record) {
			continue
		}
		if err := ensureAttemptAbortMarker(w.backlog, record); err != nil && w.log != nil {
			w.log.Error("marking an expired remote attempt for stop", slog.String("item", record.ItemID), slog.String("error", err.Error()))
		}
		w.mu.Lock()
		fl := w.inflight[record.ItemID]
		if fl == nil {
			fl = w.stopping[record.ItemID]
		}
		matches := fl != nil && fl.attempt != nil && fl.attempt.AttemptID == record.AttemptID && fl.attempt.ClaimID == record.ClaimID
		if !matches {
			item, carries := w.itemByIDLocked(record.ItemID)
			if !carries {
				recovered, recoveryErr := attemptRecoveryItem(record)
				if recoveryErr != nil {
					w.mu.Unlock()
					if w.log != nil {
						w.log.Error("expired attempt has no safe durable recovery identity", slog.String("item", record.ItemID), slog.String("error", recoveryErr.Error()))
					}
					continue
				}
				item = recovered
			}
			var stepDef WorkflowStep
			if record.Step != "" {
				for _, candidate := range w.workflows[w.workflowForAttempt(item, record)] {
					if candidate.Name == record.Step {
						stepDef = candidate
						break
					}
				}
			}
			w.recoverLaunchFenceLocked(item, stepDef, record)
			fl = w.inflight[record.ItemID]
			if fl == nil {
				fl = w.stopping[record.ItemID]
			}
		}
		if fl == nil || fl.attempt == nil {
			w.mu.Unlock()
			if w.log != nil {
				w.log.Error("expired attempt has no recoverable flight; retaining its durable fence", slog.String("item", record.ItemID))
			}
			continue
		}
		if _, confirming := findStopConfirmingChild(fl.child); !confirming {
			fl.stopErr = errors.Join(fl.stopErr, errors.New("expired remote attempt has no stop-confirming child"))
		}
		if err := w.fenceAttempt(fl); err != nil && w.log != nil {
			w.log.Error("fencing an expired remote attempt", slog.String("item", record.ItemID), slog.String("error", err.Error()))
		}
		if current := w.inflight[record.ItemID]; current == fl {
			delete(w.inflight, record.ItemID)
		}
		if w.stopping == nil {
			w.stopping = map[string]*flight{}
		}
		w.stopping[record.ItemID] = fl
		if fl.child != nil {
			fl.child.Stop()
		}
		w.mu.Unlock()
	}
}

// ConfigureAttemptDispatch injects durable attempt state through workspace and
// other decorators without changing the Launcher interface used by the other
// backends.
func ConfigureAttemptDispatch(dispatch Launcher, store AttemptStore, apiURL string) Launcher {
	switch wrapper := dispatch.(type) {
	case *workspaceAttemptWatcherLauncher:
		wrapper.inner = ConfigureAttemptDispatch(wrapper.inner, store, apiURL)
		return wrapper
	case *workspaceLauncher:
		wrapper.inner = ConfigureAttemptDispatch(wrapper.inner, store, apiURL)
		return wrapper
	}
	if configurable, ok := dispatch.(interface {
		WithAttemptStore(AttemptStore) *agentcoreLauncher
		WithFactoryAPIURL(string) *agentcoreLauncher
	}); ok {
		configurable.WithAttemptStore(store)
		configurable.WithFactoryAPIURL(apiURL)
	}
	return dispatch
}

// ConfigureAttemptLogObjects supplies the runtime transcript object store when
// shared state has no separate logs mirror. The runtime then uses the workspace
// bucket with the standard logs prefix, and the factory reads the same object.
func ConfigureAttemptLogObjects(store Store, hc FactoryConfig) error {
	attempts := AttemptStoreFor(store)
	dynamo, ok := attempts.(*DynamoAttemptStore)
	if !ok {
		return nil
	}
	if hc.State != nil && hc.State.LogsBucket != "" {
		dynamo.WithLogConfig(hc.State.LogsBucket, hc.State.LogPrefix())
	}
	if dynamo.objects != nil || hc.State != nil && hc.State.LogsBucket != "" {
		return nil
	}
	if hc.Workspace == nil || hc.Workspace.StoreName() != "s3" || hc.Workspace.Bucket == "" {
		return nil
	}
	region := ""
	if hc.State != nil {
		region = hc.State.Region
	}
	if region == "" && hc.Workspace != nil {
		region = hc.Workspace.Region
	}
	objects, err := newLogObjects(withAWSRegion(context.Background(), region), hc.Workspace.Bucket, DefaultLogPrefix)
	if err != nil {
		return err
	}
	dynamo.objects = objects
	dynamo.WithLogConfig(hc.Workspace.Bucket, DefaultLogPrefix)
	return nil
}

// WithAttemptStore explicitly supplies an attempt store. State-backed stores
// normally provide it automatically through NewWorkList.
func (w *WorkList) WithAttemptStore(store AttemptStore) *WorkList {
	w.attempts = store
	if configurable, ok := store.(interface {
		WithWorkflows(map[string][]WorkflowStep) *DynamoAttemptStore
	}); ok {
		configurable.WithWorkflows(w.workflows)
	}
	if configurable, ok := store.(interface {
		WithContextResolver(ContextResolver) *DynamoAttemptStore
	}); ok {
		configurable.WithContextResolver(w.contextResolver)
	}
	return w
}

// WithFactoryAPIURL sets the address handed to each custom runtime attempt.
func (w *WorkList) WithFactoryAPIURL(url string) *WorkList {
	w.factoryAPIURL = url
	return w
}

// resumeAttempts rejoins durable claims left by a previous factory process.
// It never calls InvokeAgentRuntime: the child only watches the existing
// attempt, so a cold start cannot start a second agent for the same claim.
func (w *WorkList) resumeAttempts() error {
	if w.attempts == nil {
		return nil
	}
	active, err := w.activeAttempts()
	if err != nil {
		return err
	}
	pending, err := pendingAttemptStops(w.attempts)
	if err != nil {
		return fmt.Errorf("reading attempts awaiting remote-stop confirmation: %v", err)
	}
	records := make([]AttemptRecord, 0, len(active)+len(pending))
	records = append(records, active...)
	records = append(records, pending...)
	seenItems := make(map[string]string, len(records))
	seenIdentities := make(map[string]bool, len(records))
	unique := make([]AttemptRecord, 0, len(records))
	for _, record := range records {
		identity := record.ItemID + "\x00" + record.AttemptID + "\x00" + record.ClaimID
		if seenIdentities[identity] {
			continue
		}
		if previous, exists := seenItems[record.ItemID]; exists {
			return fmt.Errorf("item %s has multiple active or unconfirmed attempts %s and %s; refusing to choose one", record.ItemID, previous, record.AttemptID)
		}
		seenItems[record.ItemID] = record.AttemptID
		seenIdentities[identity] = true
		unique = append(unique, record)
	}
	for _, record := range unique {
		if attemptRemoteStopPending(record) {
			if err := w.resumeAttemptStop(record); err != nil {
				return err
			}
			continue
		}
		// A final transcript is evidence that the agent finished even when its
		// completion response or process did not survive. Finish that delivery
		// before considering any stale-claim policy.
		if _, ok := w.attempts.(AttemptRecoveryStore); ok {
			latest, recovered, recoveryErr := w.recoverAttempt(record)
			if recoveryErr != nil {
				return fmt.Errorf("recovering completion for attempt %s: %v", record.AttemptID, recoveryErr)
			}
			if recovered {
				w.mu.Lock()
				item, carries := w.itemByIDLocked(record.ItemID)
				st, recorded := w.records[record.ItemID]
				if !carries || !recorded || st.State != StateRunning || st.AttemptID != record.AttemptID || st.ClaimID != record.ClaimID {
					w.mu.Unlock()
					return fmt.Errorf("recovered attempt %s does not match item %s state", record.AttemptID, record.ItemID)
				}
				var stepDef WorkflowStep
				if record.Step != "" {
					foundStep := false
					for _, candidate := range w.workflows[w.workflowForAttempt(item, record)] {
						if candidate.Name == record.Step {
							stepDef = candidate
							foundStep = true
							break
						}
					}
					if !foundStep {
						w.mu.Unlock()
						return fmt.Errorf("recovered attempt %s names undefined workflow step %q", record.AttemptID, record.Step)
					}
				}
				if err := validateRecoveredAttemptContext(latest); err != nil {
					w.mu.Unlock()
					return fmt.Errorf("recovered attempt %s has invalid context: %v", record.AttemptID, err)
				}
				if record.Step != "" {
					defs := w.workflows[w.workflowForAttempt(item, record)]
					if err := validateWorkflowContextProgress(&latest.State, defs); err != nil {
						w.mu.Unlock()
						return fmt.Errorf("recovered attempt %s has legacy workflow progress: %v", record.AttemptID, err)
					}
					if err := validateWorkflowContextProgress(&st, defs); err != nil {
						w.mu.Unlock()
						return fmt.Errorf("recovered attempt %s has inconsistent workflow progress: %v", record.AttemptID, err)
					}
				}
				fl := &flight{item: item, attempt: &Attempt{AttemptRecord: record}, stepDef: stepDef, recovered: true}
				w.inflight[record.ItemID] = fl
				w.mu.Unlock()
				// Use the ordinary completion path so a recovered workflow step is
				// appended to the canonical log and the item copy is rewritten. The
				// durable record is already terminal; this only rebuilds the local
				// WorkList view and its log assembly.
				w.finish(result{id: record.ItemID, flight: fl, err: AttemptError(latest)})
				w.mu.Lock()
				if fl.stepDef.Name != "" {
					if _, running := w.inflight[record.ItemID]; !running {
						if current, ok := w.records[record.ItemID]; ok && current.AttemptID == record.AttemptID {
							w.records[record.ItemID] = latest.State
						}
					}
				}
				w.rewriteItemCopyLocked(item)
				w.mu.Unlock()
				continue
			}
			record = latest
		}
		if attemptRemoteStopPending(record) {
			if err := w.resumeAttemptStop(record); err != nil {
				return err
			}
			continue
		}

		w.mu.Lock()
		item, carries := w.itemByIDLocked(record.ItemID)
		st, recorded := w.records[record.ItemID]
		if !carries {
			w.mu.Unlock()
			return fmt.Errorf("active attempt %s names item %s, which is no longer in the backlog; refusing to hide it or admit a replacement", record.AttemptID, record.ItemID)
		}
		if !recorded || st.State != StateRunning || st.AttemptID != record.AttemptID || st.ClaimID != record.ClaimID {
			w.mu.Unlock()
			return fmt.Errorf("active attempt %s for item %s does not match the recovered item state; refusing to admit a replacement", record.AttemptID, record.ItemID)
		}
		if _, exists := w.inflight[record.ItemID]; exists {
			w.mu.Unlock()
			continue
		}
		w.mu.Unlock()

		expired := false
		if record.ClaimExpiresAt != "" {
			expiry, parseErr := time.Parse(time.RFC3339Nano, record.ClaimExpiresAt)
			if parseErr != nil {
				return fmt.Errorf("reading the claim expiry for attempt %s: %v", record.AttemptID, parseErr)
			}
			expired = !time.Now().Before(expiry)
		}
		invocation := normalizedAttemptInvocationState(record)
		execution := normalizedAttemptExecutionState(record)
		if invocation == AttemptInvocationClaimed && execution == AttemptExecutionUnclaimed && !expired {
			// A claimed attempt has a persisted session and has not reached the
			// invocation transition. Reuse that identity and let the launcher win
			// the same atomic claim; another winner simply becomes a watch.
			if err := w.resumeClaimedAttempt(record); err != nil {
				return err
			}
			continue
		}
		_, remoteWatcher := attemptWatcher(w.dispatch)
		if expired && attemptRemoteStopRequired(record) && remoteWatcher {
			// Expiry is not evidence that a remote session died. Fence the
			// attempt first (which persists the stop intent and abort marker),
			// then reattach a stop-confirming child instead of failing the claim.
			fl := &flight{item: item, attempt: &Attempt{AttemptRecord: record}}
			if err := w.fenceAttempt(fl); err != nil {
				latest, getErr := w.getAttempt(record.AttemptID)
				if getErr != nil {
					return fmt.Errorf("recovering expired attempt %s: %v", record.AttemptID, err)
				}
				if attemptRemoteStopPending(latest) {
					if err := w.resumeAttemptStop(latest); err != nil {
						return err
					}
					continue
				}
				if !attemptClaimExpired(latest) {
					// A heartbeat won the conditional abort race. Reattach the
					// renewed invocation rather than failing or duplicating it.
					record = latest
					expired = false
					invocation = normalizedAttemptInvocationState(record)
					execution = normalizedAttemptExecutionState(record)
				} else {
					return fmt.Errorf("recovering expired attempt %s: %v", record.AttemptID, err)
				}
			} else {
				latest, getErr := w.getAttempt(record.AttemptID)
				if getErr != nil {
					return getErr
				}
				if !attemptRemoteStopPending(latest) {
					return fmt.Errorf("attempt %s changed during expiry recovery: %+v", record.AttemptID, latest)
				}
				if err := w.resumeAttemptStop(latest); err != nil {
					return err
				}
				continue
			}
		}
		// Claimed/unclaimed is the only invocation state that can be failed
		// without knowing whether a remote process exists. Ambiguous recovered
		// invocations are reattached through the launcher so AgentCore returns
		// a stop-confirming remote child, not a plain completion watcher.
		if invocation == AttemptInvocationClaimed && execution == AttemptExecutionUnclaimed || expired && !attemptRemoteStopRequired(record) {
			reason := "the runtime invocation was not started before factory recovery"
			if expired {
				reason = "the attempt claim expired before completion"
			}
			if err := w.fenceRecoveredAttempt(record, errors.New(reason), expired); err != nil {
				latest, getErr := w.getAttempt(record.AttemptID)
				if getErr != nil || !attemptTerminal(latest) {
					return fmt.Errorf("recovering attempt %s: %v", record.AttemptID, err)
				}
			}
			latest, getErr := w.getAttempt(record.AttemptID)
			if getErr != nil {
				return getErr
			}
			w.mu.Lock()
			if current, ok := w.records[record.ItemID]; ok && current.AttemptID == record.AttemptID {
				w.records[record.ItemID] = latest.State
			}
			w.mu.Unlock()
			continue
		}
		if attemptInvocationAmbiguous(record) {
			if err := w.resumeAttemptWatch(record); err != nil {
				return err
			}
			continue
		}

		w.mu.Lock()
		item, carries = w.itemByIDLocked(record.ItemID)
		st, recorded = w.records[record.ItemID]
		if !carries {
			w.mu.Unlock()
			return fmt.Errorf("active attempt %s changed during recovery and its item disappeared", record.AttemptID)
		}
		if !recorded || st.State != StateRunning || st.AttemptID != record.AttemptID || st.ClaimID != record.ClaimID {
			w.mu.Unlock()
			return fmt.Errorf("active attempt %s changed during recovery; refusing to admit a replacement", record.AttemptID)
		}
		if _, exists := w.inflight[record.ItemID]; exists {
			w.mu.Unlock()
			continue
		}
		var stepDef WorkflowStep
		if record.Step != "" {
			foundStep := false
			for _, candidate := range w.workflows[w.workflowForAttempt(item, record)] {
				if candidate.Name == record.Step {
					stepDef = candidate
					foundStep = true
					break
				}
			}
			if !foundStep {
				w.mu.Unlock()
				return fmt.Errorf("active attempt %s names workflow step %q, which is no longer defined for item %s", record.AttemptID, record.Step, record.ItemID)
			}
		}
		attempt := Attempt{AttemptRecord: record}
		child := newAgentcoreAttemptChild(record, w.attempts)
		fl := &flight{item: item, child: child, done: make(chan struct{}), stepDef: stepDef, attempt: &attempt}
		w.inflight[record.ItemID] = fl
		w.mu.Unlock()
		go func(id string, f *flight) {
			err := f.child.Wait()
			close(f.done)
			w.results <- result{id: id, flight: f, err: err}
		}(record.ItemID, fl)
	}
	return nil
}

// resumeClaimedAttempt resumes only a durable claimed, unclaimed-execution
// attempt. It never invents a new session: the persisted identity is passed to
// LaunchAttempt, whose atomic transition decides whether this process may
// invoke. The returned flight is marked recovered so a concurrent replacement
// cannot be overwritten by its result.
func (w *WorkList) resumeClaimedAttempt(record AttemptRecord) error {
	if err := validateRecoveredAttemptContext(record); err != nil {
		return err
	}
	launcher, ok := w.dispatch.(AttemptLauncher)
	if !ok || w.attempts == nil {
		return fmt.Errorf("active attempt %s needs an attempt-aware dispatch backend", record.AttemptID)
	}
	w.mu.Lock()
	item, carries := w.itemByIDLocked(record.ItemID)
	st, recorded := w.records[record.ItemID]
	if !carries || !recorded || st.State != StateRunning || st.AttemptID != record.AttemptID || st.ClaimID != record.ClaimID {
		w.mu.Unlock()
		return fmt.Errorf("claimed attempt %s does not match item %s state", record.AttemptID, record.ItemID)
	}
	if _, exists := w.inflight[record.ItemID]; exists {
		w.mu.Unlock()
		return nil
	}
	var stepDef WorkflowStep
	if record.Step != "" {
		found := false
		for _, candidate := range w.workflows[w.workflowForAttempt(item, record)] {
			if candidate.Name == record.Step {
				stepDef = candidate
				found = true
				break
			}
		}
		if !found {
			w.mu.Unlock()
			return fmt.Errorf("claimed attempt %s names undefined workflow step %q", record.AttemptID, record.Step)
		}
	}
	logPath := w.store.LogPath(item.ID)
	if stepDef.Name != "" {
		logPath = w.store.StepLogPath(item.ID, stepDef.Name)
	}
	w.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return fmt.Errorf("creating the recovered attempt log directory: %v", err)
	}
	launchItem := withWorkflowDefault(item, w.defaultWorkflow)
	if record.Dispatch.Launch != nil {
		launchItem = record.Dispatch.Launch.item()
	}
	if record.Step != "" {
		defs := w.workflows[w.workflowForAttempt(item, record)]
		if err := validateWorkflowContextProgress(&record.State, defs); err != nil {
			return fmt.Errorf("claimed attempt %s has legacy workflow progress: %v", record.AttemptID, err)
		}
		if st, recordedState := w.records[record.ItemID]; recordedState {
			if err := validateWorkflowContextProgress(&st, defs); err != nil {
				return fmt.Errorf("claimed attempt %s has legacy workflow progress: %v", record.AttemptID, err)
			}
		}
		var recorded *ContextManifest
		if record.Dispatch.Launch != nil {
			recorded = record.Dispatch.Launch.Context
		}
		var current *ContextManifest
		var err error
		if recorded != nil {
			// A normal resolver is not called for a recorded launch. Only the
			// staged hosted resolver reattaches process-local assets.
			current, err = reattachRecordedContextManifest(w.contextResolver, recorded)
		} else {
			current, err = resolveDispatchContextManifest(w.contextResolver, stepDef.Context)
		}
		if err != nil {
			return fmt.Errorf("resuming claimed attempt %s context: %v", record.AttemptID, err)
		}
		if recorded != nil && !sameContextManifest(recorded, current) {
			return fmt.Errorf("claimed attempt %s context does not match its recorded launch", record.AttemptID)
		}
		if st, recordedState := w.records[record.ItemID]; recordedState && st.ContextHash != "" {
			hash, hashErr := validatedContextHash(current)
			if hashErr != nil {
				return fmt.Errorf("claimed attempt %s has an invalid context manifest: %v", record.AttemptID, hashErr)
			}
			if hash != st.ContextHash {
				return fmt.Errorf("claimed attempt %s context does not match the current workflow", record.AttemptID)
			}
		}
		launchItem.Context = current
	} else if record.Dispatch.Launch != nil && record.Dispatch.Launch.Context != nil {
		if err := validateContextManifest(record.Dispatch.Launch.Context); err != nil {
			return fmt.Errorf("claimed attempt %s has an invalid context manifest: %v", record.AttemptID, err)
		}
	}
	if record.Dispatch.Launch != nil {
		stepIndex := -1
		request := AttemptRequest{Item: item, Launch: launchItem, Step: record.Step}
		if record.StepIndex != nil {
			stepIndex = *record.StepIndex
			request.StepIndex = stepIndex
		}
		if !sameAttemptAdmission(record, request, launchItem, record.Step, stepIndex) {
			return fmt.Errorf("claimed attempt %s no longer matches its durable admission", record.AttemptID)
		}
	}
	attempt := Attempt{AttemptRecord: record}
	child, _, err := launcher.LaunchAttempt(launchItem, logPath, attempt)
	if err != nil {
		return fmt.Errorf("resuming claimed attempt %s: %v", record.AttemptID, err)
	}
	if child == nil {
		return fmt.Errorf("resuming claimed attempt %s returned no child", record.AttemptID)
	}
	fl := &flight{item: item, child: child, done: make(chan struct{}), stepDef: stepDef, attempt: &attempt, recovered: true}
	w.mu.Lock()
	current, recorded := w.records[record.ItemID]
	if !recorded || current.State != StateRunning || current.AttemptID != record.AttemptID || current.ClaimID != record.ClaimID {
		w.mu.Unlock()
		child.Stop()
		return fmt.Errorf("claimed attempt %s changed ownership during recovery", record.AttemptID)
	}
	if _, exists := w.inflight[record.ItemID]; exists {
		w.mu.Unlock()
		child.Stop()
		return nil
	}
	w.inflight[record.ItemID] = fl
	w.mu.Unlock()
	go func() {
		err := child.Wait()
		close(fl.done)
		w.results <- result{id: record.ItemID, flight: fl, err: err}
	}()
	return nil
}

func attemptWatcher(dispatch Launcher) (AttemptWatcher, bool) {
	for dispatch != nil {
		if watcher, ok := dispatch.(AttemptWatcher); ok {
			return watcher, true
		}
		wrapper, ok := dispatch.(*workspaceLauncher)
		if !ok {
			return nil, false
		}
		dispatch = wrapper.inner
	}
	return nil, false
}

func validateRecoveredAttemptContext(record AttemptRecord) error {
	if record.Dispatch.Item.ID != "" && record.Dispatch.Item.ID != record.ItemID {
		return &errConflict{msg: fmt.Sprintf("attempt %s dispatch item %q does not match %q", record.AttemptID, record.Dispatch.Item.ID, record.ItemID)}
	}
	if record.Dispatch.Item.Context != nil {
		return &errConflict{msg: fmt.Sprintf("attempt %s carries context in its authored dispatch", record.AttemptID)}
	}
	if record.Dispatch.Launch != nil {
		if err := validateContextManifest(record.Dispatch.Launch.Context); err != nil {
			return &errConflict{msg: fmt.Sprintf("attempt %s has an invalid recorded context manifest: %v", record.AttemptID, err)}
		}
		return nil
	}
	return nil
}

// recoveredAttemptChild reattaches an existing invocation. AgentCore exposes
// WatchAttempt so recovery never needs to invoke it again; other attempt
// launchers retain their durable completion watcher behaviour.
func (w *WorkList) recoveredAttemptChild(item Item, record AttemptRecord, stepDef WorkflowStep, requireRemote bool) (Child, error) {
	if err := validateRecoveredAttemptContext(record); err != nil {
		return nil, err
	}
	if record.Dispatch.Launch != nil {
		item = record.Dispatch.Launch.item()
	}
	logPath := w.store.LogPath(item.ID)
	if stepDef.Name != "" {
		logPath = w.store.StepLogPath(item.ID, stepDef.Name)
	}
	if watcher, ok := attemptWatcher(w.dispatch); ok {
		child, _, err := watcher.WatchAttempt(item, logPath, record)
		if err != nil {
			if child != nil {
				child.Stop()
			}
			return nil, err
		}
		if child == nil {
			return nil, fmt.Errorf("recovered attempt %s returned no child", record.AttemptID)
		}
		if requireRemote || attemptRemoteStopRequired(record) {
			if _, ok := findStopConfirmingChild(child); !ok {
				// The watcher was returned but cannot provide the required remote
				// fence. Stop it before discarding it; otherwise recovery would
				// leave an untracked invocation running behind the fallback.
				child.Stop()
				return nil, fmt.Errorf("recovered attempt %s did not return a stop-confirming remote child", record.AttemptID)
			}
		}
		return child, nil
	}
	if requireRemote {
		return nil, fmt.Errorf("recovered attempt %s needs an attempt-aware remote watcher", record.AttemptID)
	}
	return newAgentcoreAttemptChild(record, w.attempts), nil
}

// recoverLaunchFenceLocked installs a flight for an attempt that won a launch
// race after the foreground launch path lost its fence. The caller holds w.mu.
// It uses the latest durable record, never the stale launch snapshot.
func (w *WorkList) recoverLaunchFenceLocked(item Item, stepDef WorkflowStep, record AttemptRecord) {
	if fl, exists := w.inflight[item.ID]; exists {
		if fl.attempt != nil && fl.attempt.AttemptID == record.AttemptID && fl.attempt.ClaimID == record.ClaimID {
			w.syncRecoveredRecordLocked(item, stepDef, record)
		}
		return
	}
	if fl, exists := w.stopping[item.ID]; exists {
		if fl.attempt != nil && fl.attempt.AttemptID == record.AttemptID && fl.attempt.ClaimID == record.ClaimID {
			w.syncRecoveredRecordLocked(item, stepDef, record)
		}
		return
	}
	remoteRequired := attemptRemoteStopRequired(record)
	child, err := w.recoveredAttemptChild(item, record, stepDef, remoteRequired)
	var stopErr error
	if err != nil {
		if w.log != nil {
			w.log.Error("reattaching the durable attempt after a launch fence race", slog.String("item", item.ID), slog.String("error", err.Error()))
		}
		// Never fabricate a remoteAttemptChild with a nil stopRemote. A plain
		// durable watcher is useful for completion observation, but the flight
		// carries an explicit unsupported-stop fence until a real watcher can
		// confirm termination.
		child = newAgentcoreAttemptChild(record, w.attempts)
		if remoteRequired {
			stopErr = fmt.Errorf("recovered attempt %s has no stop-confirming watcher: %v", record.AttemptID, err)
		}
	}
	w.syncRecoveredRecordLocked(item, stepDef, record)
	attempt := Attempt{AttemptRecord: record}
	fl := &flight{item: item, child: child, done: make(chan struct{}), stepDef: stepDef, attempt: &attempt, recovered: true, stopErr: stopErr}
	pendingStop := attemptRemoteStopPending(record)
	if pendingStop || stopErr != nil && remoteRequired {
		if w.stopping == nil {
			w.stopping = map[string]*flight{}
		}
		w.stopping[item.ID] = fl
	} else {
		w.inflight[item.ID] = fl
	}
	if w.results != nil {
		go func() {
			err := child.Wait()
			close(fl.done)
			w.results <- result{id: item.ID, flight: fl, err: err}
		}()
	}
	if pendingStop || stopErr != nil {
		child.Stop()
	}
}

// syncRecoveredRecordLocked makes the foreground view agree with the latest
// durable attempt before a watcher can finish. In particular, a sparse memory
// attempt state must not erase workflow progress or leave an old attempt owner
// in records when the recovered flight's result arrives.
func (w *WorkList) syncRecoveredRecordLocked(item Item, stepDef WorkflowStep, record AttemptRecord) {
	if err := validateRecoveredAttemptContext(record); err != nil {
		if w.log != nil {
			w.log.Error("refusing to recover an invalid recorded context", slog.String("attempt", record.AttemptID), slog.String("error", err.Error()))
		}
		return
	}
	current, recorded := w.records[item.ID]
	if stepDef.Name != "" {
		defs := w.workflows[w.workflowForAttempt(item, record)]
		if err := validateWorkflowContextProgress(&record.State, defs); err != nil {
			if w.log != nil {
				w.log.Error("refusing to recover legacy workflow progress without a context hash", slog.String("attempt", record.AttemptID), slog.String("error", err.Error()))
			}
			return
		}
		if recorded {
			if err := validateWorkflowContextProgress(&current, defs); err != nil {
				if w.log != nil {
					w.log.Error("refusing to recover changed legacy workflow progress", slog.String("attempt", record.AttemptID), slog.String("error", err.Error()))
				}
				return
			}
		}
	}
	if record.Dispatch.Launch != nil && record.Dispatch.Launch.Context != nil {
		hash, err := validatedContextHash(record.Dispatch.Launch.Context)
		if err != nil {
			if w.log != nil {
				w.log.Error("refusing to recover an invalid recorded context", slog.String("attempt", record.AttemptID), slog.String("error", err.Error()))
			}
			return
		}
		if recorded && current.ContextHash != "" && current.ContextHash != hash {
			if w.log != nil {
				w.log.Error("refusing to recover a context which changed under workflow progress", slog.String("attempt", record.AttemptID))
			}
			return
		}
	}
	next := cloneItemState(record.State)
	if next.State == "" {
		switch record.Status {
		case AttemptStatusActive:
			next.State = StateRunning
		case AttemptStatusDone:
			next.State = StateDone
		case AttemptStatusFailed:
			next.State = StateFailed
		default:
			next.State = StateBacklog
		}
	}
	if record.Status == AttemptStatusActive && next.State != StateRunning {
		if w.log != nil {
			w.log.Error("refusing to recover an active attempt with inconsistent item state", slog.String("item", item.ID), slog.String("state", next.State))
		}
		return
	}
	next.Session = record.SessionID
	next.AttemptID = record.AttemptID
	next.ClaimID = record.ClaimID
	if next.ContextHash == "" {
		if recorded && current.ContextHash != "" {
			next.ContextHash = current.ContextHash
		} else if record.Dispatch.Launch != nil {
			hash, err := validatedContextHash(record.Dispatch.Launch.Context)
			if err != nil {
				if w.log != nil {
					w.log.Error("refusing to recover an invalid recorded context hash", slog.String("attempt", record.AttemptID), slog.String("error", err.Error()))
				}
				return
			}
			next.ContextHash = hash
		}
	}
	if stepDef.Name != "" {
		steps := next.Steps
		if recorded && len(current.Steps) > 0 {
			// The foreground workflow view carries the full step list; a
			// durable attempt's sparse state names only its own step. Keep the
			// full list and let finishStepLocked apply the validated outcome.
			steps = cloneItemState(current).Steps
		}
		found := false
		for i := range steps {
			if steps[i].Name != stepDef.Name {
				continue
			}
			if record.Status == AttemptStatusActive {
				steps[i] = StepState{Name: stepDef.Name, State: StepRunning, StartedAt: steps[i].StartedAt}
			}
			found = true
			break
		}
		if !found && record.Status == AttemptStatusActive {
			steps = append(steps, StepState{Name: stepDef.Name, State: StepRunning, StartedAt: time.Now().UTC().Format(time.RFC3339Nano)})
		}
		next.Steps = steps
		next.Step = stepDef.Name
		syncStep(&next)
	} else {
		next.Step = ""
	}
	w.records[item.ID] = next
	if w.store != nil {
		w.saveLocked()
	}
}

// recoverActiveLaunchAttemptLocked finds an existing durable attempt after a
// failed admission and attaches it instead of recording an ordinary launch
// failure. It returns true when the item is now owned by recovery.
func (w *WorkList) recoverActiveLaunchAttemptLocked(item Item, stepDef WorkflowStep) bool {
	if w.attempts == nil {
		return false
	}
	active, err := w.activeAttempts()
	if err != nil {
		return false
	}
	pending, err := pendingAttemptStops(w.attempts)
	if err != nil {
		return false
	}
	records := append(active, pending...)
	var found *AttemptRecord
	seen := make(map[string]bool, len(records))
	for i := range records {
		if records[i].ItemID != item.ID {
			continue
		}
		identity := records[i].ItemID + "\x00" + records[i].AttemptID + "\x00" + records[i].ClaimID
		if seen[identity] {
			continue
		}
		seen[identity] = true
		if found != nil {
			if w.log != nil {
				w.log.Error("refusing to choose between multiple durable attempts during admission", slog.String("item", item.ID))
			}
			return true
		}
		found = &records[i]
	}
	if found == nil {
		return false
	}
	w.recoverLaunchFenceLocked(item, stepDef, *found)
	return true
}

// resumeAttemptWatch reattaches an ambiguous active invocation without a
// second InvokeAgentRuntime call.
func (w *WorkList) resumeAttemptWatch(record AttemptRecord) error {
	w.mu.Lock()
	item, carries := w.itemByIDLocked(record.ItemID)
	st, recorded := w.records[record.ItemID]
	if !carries || !recorded || st.State != StateRunning || st.AttemptID != record.AttemptID || st.ClaimID != record.ClaimID {
		w.mu.Unlock()
		return fmt.Errorf("active attempt %s does not match item %s state during recovery", record.AttemptID, record.ItemID)
	}
	if _, exists := w.inflight[record.ItemID]; exists {
		w.mu.Unlock()
		return nil
	}
	var stepDef WorkflowStep
	if record.Step != "" {
		found := false
		for _, candidate := range w.workflows[w.workflowForAttempt(item, record)] {
			if candidate.Name == record.Step {
				stepDef = candidate
				found = true
				break
			}
		}
		if !found {
			w.mu.Unlock()
			return fmt.Errorf("active attempt %s names undefined workflow step %q", record.AttemptID, record.Step)
		}
	}
	w.mu.Unlock()
	child, err := w.recoveredAttemptChild(item, record, stepDef, attemptRemoteStopRequired(record))
	if err != nil {
		return fmt.Errorf("reattaching attempt %s: %v", record.AttemptID, err)
	}
	attempt := Attempt{AttemptRecord: record}
	fl := &flight{item: item, child: child, done: make(chan struct{}), stepDef: stepDef, attempt: &attempt, recovered: true}
	w.mu.Lock()
	current, recorded := w.records[record.ItemID]
	if !recorded || current.State != StateRunning || current.AttemptID != record.AttemptID || current.ClaimID != record.ClaimID {
		w.mu.Unlock()
		child.Stop()
		return fmt.Errorf("attempt %s changed ownership during recovery", record.AttemptID)
	}
	if _, exists := w.inflight[record.ItemID]; exists {
		w.mu.Unlock()
		child.Stop()
		return nil
	}
	w.inflight[record.ItemID] = fl
	w.mu.Unlock()
	go func() {
		err := child.Wait()
		close(fl.done)
		w.results <- result{id: record.ItemID, flight: fl, err: err}
	}()
	return nil
}

// workflowForAttempt resolves the workflow an existing attempt is resuming.
// Recovery reads the authored backlog item, so an inherited workflow must come
// from the durable launch (or the run default), not from Item.Workflow alone.
func (w *WorkList) workflowForAttempt(item Item, record AttemptRecord) string {
	if workflow := record.Dispatch.workflowOrDefault(w.defaultWorkflow); workflow != "" {
		return workflow
	}
	return item.Workflow
}

// attemptRecoveryItem reconstructs the non-authoritative item view needed to
// reattach a remote watcher after its backlog entry was deleted. The durable
// dispatch is the source of identity and log metadata; no new work is admitted.
func attemptRecoveryItem(record AttemptRecord) (Item, error) {
	if record.ItemID == "" {
		return Item{}, fmt.Errorf("attempt %s has no durable item identity", record.AttemptID)
	}
	if record.Dispatch.Item.ID != "" && record.Dispatch.Item.ID != record.ItemID {
		return Item{}, fmt.Errorf("attempt %s dispatch item %q does not match %q", record.AttemptID, record.Dispatch.Item.ID, record.ItemID)
	}
	if record.Dispatch.Item.Context != nil {
		return Item{}, fmt.Errorf("attempt %s carries context in its authored dispatch", record.AttemptID)
	}
	if record.Dispatch.Launch != nil && record.Dispatch.Launch.ID != "" {
		if record.Dispatch.Launch.ID != record.ItemID {
			return Item{}, fmt.Errorf("attempt %s launch item %q does not match %q", record.AttemptID, record.Dispatch.Launch.ID, record.ItemID)
		}
		if err := validateContextManifest(record.Dispatch.Launch.Context); err != nil {
			return Item{}, fmt.Errorf("attempt %s has an invalid launch context: %v", record.AttemptID, err)
		}
		// The effective launch, not the authored snapshot, is the recovery
		// identity: it retains the exact prompt and resolved context.
		return record.Dispatch.Launch.item(), nil
	}
	if record.Dispatch.Item.ID != "" {
		if record.Dispatch.Item.ID != record.ItemID {
			return Item{}, fmt.Errorf("attempt %s dispatch item %q does not match %q", record.AttemptID, record.Dispatch.Item.ID, record.ItemID)
		}
		if record.Dispatch.Item.Context != nil {
			return Item{}, fmt.Errorf("attempt %s carries context in its authored dispatch without an effective launch", record.AttemptID)
		}
		return record.Dispatch.Item.item(), nil
	}
	// Very old rows may predate the dispatch document. The durable item id is
	// sufficient for a stop watcher; no prompt or workspace are invented.
	return Item{ID: record.ItemID}, nil
}

// resumeAttemptStop reattaches an aborted-but-unconfirmed attempt as a
// stopping flight. The flight is deliberately not in inflight: admission is
// held by stopping and by the durable abort marker until confirmation succeeds.
func (w *WorkList) resumeAttemptStop(record AttemptRecord) error {
	if !attemptRemoteStopPending(record) {
		return fmt.Errorf("attempt %s has no pending remote stop", record.AttemptID)
	}
	w.mu.Lock()
	item, carries := w.itemByIDLocked(record.ItemID)
	if !carries {
		recovered, recoveryErr := attemptRecoveryItem(record)
		if recoveryErr != nil {
			w.mu.Unlock()
			return fmt.Errorf("pending stop for attempt %s has no safe durable recovery identity: %v", record.AttemptID, recoveryErr)
		}
		item = recovered
	}
	if st, recorded := w.records[record.ItemID]; recorded && st.AttemptID != "" && st.AttemptID != record.AttemptID {
		w.mu.Unlock()
		return fmt.Errorf("pending stop for attempt %s does not match item %s owner %s", record.AttemptID, record.ItemID, st.AttemptID)
	}
	if fl, exists := w.inflight[record.ItemID]; exists {
		w.mu.Unlock()
		if fl.attempt != nil && fl.attempt.AttemptID == record.AttemptID && fl.attempt.ClaimID == record.ClaimID {
			return nil
		}
		return fmt.Errorf("item %s has a different active flight while attempt %s awaits stop confirmation", record.ItemID, record.AttemptID)
	}
	if fl, exists := w.stopping[record.ItemID]; exists {
		w.mu.Unlock()
		if fl.attempt != nil && fl.attempt.AttemptID == record.AttemptID && fl.attempt.ClaimID == record.ClaimID {
			return nil
		}
		return fmt.Errorf("item %s already has a different stopping flight", record.ItemID)
	}
	var stepDef WorkflowStep
	if record.Step != "" {
		found := false
		for _, candidate := range w.workflows[w.workflowForAttempt(item, record)] {
			if candidate.Name == record.Step {
				stepDef = candidate
				found = true
				break
			}
		}
		if !found {
			w.mu.Unlock()
			return fmt.Errorf("pending stop for attempt %s names undefined workflow step %q", record.AttemptID, record.Step)
		}
	}
	w.mu.Unlock()
	child, err := w.recoveredAttemptChild(item, record, stepDef, true)
	if err != nil {
		return fmt.Errorf("reattaching remote stop for attempt %s: %v", record.AttemptID, err)
	}
	attempt := Attempt{AttemptRecord: record}
	fl := &flight{item: item, child: child, done: make(chan struct{}), stepDef: stepDef, attempt: &attempt, recovered: true}
	w.mu.Lock()
	if current, exists := w.stopping[record.ItemID]; exists && current != fl {
		w.mu.Unlock()
		child.Stop()
		return fmt.Errorf("item %s gained another stopping flight during recovery", record.ItemID)
	}
	if _, exists := w.inflight[record.ItemID]; exists {
		w.mu.Unlock()
		child.Stop()
		return fmt.Errorf("item %s gained an active flight during recovery", record.ItemID)
	}
	w.stopping[record.ItemID] = fl
	w.mu.Unlock()
	go func() {
		err := child.Wait()
		close(fl.done)
		w.results <- result{id: record.ItemID, flight: fl, err: err}
	}()
	// Start the remote request during recovery as well as on the marker pass.
	// Stop is non-blocking; WaitForStop in consumeAborts joins this same request
	// or retries it after a failure.
	child.Stop()
	return nil
}

// launchAttempt is the attempt-aware counterpart of Launcher.Launch. The
// durable claim is deliberately completed before LaunchAttempt can invoke the
// runtime or acknowledge admission.
func (w *WorkList) launchAttempt(item, launchItem Item, stepDef WorkflowStep, stepIndex int, logPath string) (Child, string, *Attempt, error) {
	launcher, ok := w.dispatch.(AttemptLauncher)
	if !ok || w.attempts == nil {
		return nil, "", nil, fmt.Errorf("the dispatch backend does not support durable asynchronous attempts")
	}
	sessionID := ""
	if st, recorded := w.records[item.ID]; recorded && st.State == StateRunning && st.AttemptID != "" && st.Session != "" {
		existing, getErr := w.getAttempt(st.AttemptID)
		if getErr != nil {
			return nil, "", nil, fmt.Errorf("reading the existing attempt for admission replay: %v", getErr)
		}
		if existing.Status == AttemptStatusActive && existing.ClaimID == st.ClaimID && existing.SessionID == st.Session {
			// Reuse the durable replay key. BeginAttempt will return the same
			// attempt when the work is identical; a different step or launch is
			// refused rather than silently substituting new work.
			sessionID = st.Session
		}
	}
	if sessionID == "" {
		var err error
		sessionID, err = newAgentcoreSessionID()
		if err != nil {
			return nil, "", nil, err
		}
	}
	authored := item
	for _, candidate := range w.items {
		if candidate.ID == item.ID {
			authored = candidate
			break
		}
	}
	authoredModel := authored.Model
	if raw, ok := w.written[item.ID]; ok {
		authoredModel = raw
	}
	request := AttemptRequest{
		Item: authored, Launch: launchItem, AuthoredModel: &authoredModel, Step: stepDef.Name, StepIndex: stepIndex,
		SessionID: sessionID, FactoryAPIURL: w.factoryAPIURL, Workflows: w.workflows, ContextResolver: w.contextResolver,
	}
	attempt, err := w.beginAttempt(request)
	if err != nil {
		return nil, "", nil, err
	}
	// BeginAttempt is the canonical admission boundary. A Dynamo workflow may
	// have replaced the requested launch with its effective step launch; never
	// invoke the original or a substituted item after that canonicalization.
	canonicalLaunch := launchItem
	if attempt.Dispatch.Launch != nil {
		canonicalLaunch = attempt.Dispatch.Launch.item()
	}
	child, returnedSession, err := launcher.LaunchAttempt(canonicalLaunch, logPath, attempt)
	if err != nil {
		if _, ok := w.attempts.(AttemptConditionalFencer); ok {
			if fenceErr := w.failAttemptIfClaimed(attempt, err); fenceErr != nil {
				latest, getErr := w.getAttempt(attempt.AttemptID)
				if getErr == nil && latest.Status == AttemptStatusActive {
					// The launch outcome is ambiguous and the fence could not be
					// written. Reattach through the launcher so an AgentCore
					// watcher retains remote stop confirmation; never admit a
					// replacement or fail another launcher's winner.
					child, childErr := w.recoveredAttemptChild(item, latest, stepDef, false)
					if childErr != nil {
						return nil, "", &attempt, &attemptFenceError{err: fmt.Errorf("launch failed (%v), but the durable attempt could not be reattached: %v", err, childErr)}
					}
					return child, latest.SessionID, &Attempt{AttemptRecord: latest}, nil
				}
				return nil, "", &attempt, &attemptFenceError{err: fmt.Errorf("launch failed (%v), but the durable attempt could not be fenced: %v", err, fenceErr)}
			}
		} else if _, ok := w.attempts.(AttemptFencer); ok {
			// Legacy stores retain their original fence behaviour. New durable
			// stores use the conditional interface above.
			if fenceErr := w.failAttempt(attempt, err); fenceErr != nil {
				return nil, "", &attempt, &attemptFenceError{err: fmt.Errorf("launch failed (%v), but the durable attempt could not be fenced: %v", err, fenceErr)}
			}
		}
		return nil, "", &attempt, err
	}
	if returnedSession == "" {
		returnedSession = attempt.SessionID
	}
	return child, returnedSession, &attempt, nil
}

// fenceRecoveredAttempt uses the expiry-aware fence when recovery decided that
// a claim expired. Other stores retain the ordinary factory-side failure path.
func fenceRecoveredAttempt(ctx context.Context, store AttemptStore, record AttemptRecord, runErr error, expired bool) error {
	if expired {
		if fencer, ok := store.(AttemptExpiryFencer); ok {
			return fencer.FailExpiredAttempt(ctx, record.AttemptID, record.ClaimID, runErr)
		}
	}
	fencer, ok := store.(AttemptFencer)
	if !ok {
		return fmt.Errorf("attempt %s needs recovery but the attempt store cannot fence it", record.AttemptID)
	}
	return fencer.FailAttempt(ctx, record.AttemptID, record.ClaimID, runErr)
}

// fenceAttempt writes the durable abort fence before WorkList removes its
// in-memory running record. Remote termination is deliberately not claimed.
func (w *WorkList) fenceAttempt(fl *flight) error {
	if fl == nil || fl.attempt == nil || w.attempts == nil {
		return nil
	}
	if err := adoptLegacyAbortMarkerForFlight(w.backlog, fl); err != nil {
		return err
	}
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	if err := w.attempts.AbortAttempt(ctx, fl.item.ID, fl.attempt.AttemptID, fl.attempt.ClaimID); err != nil {
		return fmt.Errorf("fencing the asynchronous attempt: %v", err)
	}
	return nil
}

// materializeAttemptLog copies a runtime-written durable object into the
// existing Store log path when the local scratch does not already have it.
// This keeps the current work-list log API and workflow log assembly unchanged.
func (w *WorkList) materializeAttemptLog(fl *flight, durable *AttemptRecord) {
	if fl == nil || fl.attempt == nil || w.attempts == nil || durable == nil || w.store == nil {
		return
	}
	ctx, cancel := attemptOperationContext(context.Background())
	defer cancel()
	body, ok, err := w.attempts.ReadAttemptLog(ctx, *durable)
	if err != nil || !ok || body == "" {
		return
	}
	path := w.store.LogPath(fl.item.ID)
	if fl.stepDef.Name != "" {
		path = w.store.StepLogPath(fl.item.ID, fl.stepDef.Name)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		w.log.Error("creating the runtime log directory", "item", fl.item.ID, "error", err.Error())
		return
	}
	existing, readErr := os.ReadFile(path)
	if readErr == nil && strings.Contains(string(existing), body) {
		return
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		w.log.Error("materialising the runtime log", "item", fl.item.ID, "error", err.Error())
		return
	}
	_, err = file.WriteString(body)
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		w.log.Error("materialising the runtime log", "item", fl.item.ID, "error", err.Error())
		return
	}
	if err := w.store.Sync(); err != nil {
		w.log.Error("mirroring the runtime log", "item", fl.item.ID, "error", err.Error())
	}
}
