package factory

import (
	"context"
	"errors"
	"fmt"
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

// ConfigureAttemptDispatch injects durable attempt state through workspace and
// other decorators without changing the Launcher interface used by the other
// backends.
func ConfigureAttemptDispatch(dispatch Launcher, store AttemptStore, apiURL string) Launcher {
	if wrapper, ok := dispatch.(*workspaceLauncher); ok {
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
	if !ok || dynamo.objects != nil || hc.State != nil && hc.State.LogsBucket != "" {
		return nil
	}
	if hc.Workspace == nil || hc.Workspace.StoreName() != "s3" || hc.Workspace.Bucket == "" {
		return nil
	}
	objects, err := newLogObjects(context.Background(), hc.Workspace.Bucket, DefaultLogPrefix)
	if err != nil {
		return err
	}
	dynamo.objects = objects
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
	active, err := w.attempts.ActiveAttempts(context.Background())
	if err != nil {
		return err
	}
	seenItems := make(map[string]string, len(active))
	for _, record := range active {
		if previous, exists := seenItems[record.ItemID]; exists {
			return fmt.Errorf("item %s has multiple active attempts %s and %s; refusing to choose one", record.ItemID, previous, record.AttemptID)
		}
		seenItems[record.ItemID] = record.AttemptID
	}
	for _, record := range active {
		// A final transcript is evidence that the agent finished even when its
		// completion response or process did not survive. Finish that delivery
		// before considering any stale-claim policy.
		if recovery, ok := w.attempts.(AttemptRecoveryStore); ok {
			latest, recovered, recoveryErr := recovery.RecoverAttempt(context.Background(), record)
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
					for _, candidate := range w.workflows[item.Workflow] {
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
		// Claimed means the launcher had not reached MarkAttemptInvoking, so
		// no invocation was attempted. Invoking/accepted are ambiguous after a
		// crash: watch them until the lease expires rather than killing a live
		// remote agent and admitting a duplicate.
		if record.InvocationState == AttemptInvocationClaimed || expired {
			reason := "the runtime invocation was not started before factory recovery"
			if expired {
				reason = "the attempt claim expired before completion"
			}
			if err := fenceRecoveredAttempt(context.Background(), w.attempts, record, errors.New(reason), expired); err != nil {
				latest, getErr := w.attempts.GetAttempt(context.Background(), record.AttemptID)
				if getErr != nil || !IsAttemptTerminal(latest.Status) {
					return fmt.Errorf("recovering attempt %s: %v", record.AttemptID, err)
				}
			}
			latest, getErr := w.attempts.GetAttempt(context.Background(), record.AttemptID)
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
			for _, candidate := range w.workflows[item.Workflow] {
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

// launchAttempt is the attempt-aware counterpart of Launcher.Launch. The
// durable claim is deliberately completed before LaunchAttempt can invoke the
// runtime or acknowledge admission.
func (w *WorkList) launchAttempt(item, launchItem Item, stepDef WorkflowStep, stepIndex int, logPath string) (Child, string, *Attempt, error) {
	launcher, ok := w.dispatch.(AttemptLauncher)
	if !ok || w.attempts == nil {
		return nil, "", nil, fmt.Errorf("the dispatch backend does not support durable asynchronous attempts")
	}
	sessionID, err := newAgentcoreSessionID()
	if err != nil {
		return nil, "", nil, err
	}
	request := AttemptRequest{
		Item: item, Launch: launchItem, Step: stepDef.Name, StepIndex: stepIndex,
		SessionID: sessionID, FactoryAPIURL: w.factoryAPIURL, Workflows: w.workflows,
	}
	attempt, err := w.attempts.BeginAttempt(context.Background(), request)
	if err != nil {
		return nil, "", nil, err
	}
	child, returnedSession, err := launcher.LaunchAttempt(launchItem, logPath, attempt)
	if err != nil {
		if fencer, ok := w.attempts.(AttemptFencer); ok {
			if fenceErr := fencer.FailAttempt(context.Background(), attempt.AttemptID, attempt.ClaimID, err); fenceErr != nil {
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
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := w.attempts.AbortAttempt(ctx, fl.item.ID, fl.attempt.AttemptID, fl.attempt.ClaimID); err != nil {
		return fmt.Errorf("fencing the asynchronous attempt: %v", err)
	}
	return nil
}

// materializeAttemptLog copies a runtime-written durable object into the
// existing Store log path when the local scratch does not already have it.
// This keeps the current work-list log API and workflow log assembly unchanged.
func (w *WorkList) materializeAttemptLog(fl *flight) {
	if fl == nil || fl.attempt == nil || w.attempts == nil {
		return
	}
	record, err := w.attempts.GetAttempt(context.Background(), fl.attempt.AttemptID)
	if err != nil {
		return
	}
	body, ok, err := w.attempts.ReadAttemptLog(context.Background(), record)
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
