package factory

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// The item states an item's record takes. Backlog has no record: an item
// with no entry is waiting — save a workflow item an abort, a clean
// interrupt or a retry has put back in the backlog at its step, whose
// record stands to carry its step progress.
const (
	StateBacklog = "backlog"
	StateRunning = "running"
	StateDone    = "done"
	StateFailed  = "failed"
)

// The states a workflow item's steps take, the way an item's record takes
// the item states: pending for a step not run, running while its agent
// runs, done where it ended successfully, failed where it did not.
const (
	StepPending = "pending"
	StepRunning = "running"
	StepDone    = "done"
	StepFailed  = "failed"
)

// StepState is one workflow step's record: the step's name, its state, the
// times it started and ended, and the reason it failed. A step's record is
// kept in its item's record's steps, in the workflow's order.
type StepState struct {
	Name  string `json:"name"`
	State string `json:"state"`
	// Why is the failed step's reason.
	Why string `json:"why,omitempty"`
	// StartedAt and EndedAt are RFC 3339, set as the step moves.
	StartedAt string `json:"startedAt,omitempty"`
	EndedAt   string `json:"endedAt,omitempty"`
}

// ItemState is one item's record: where it is, and why it is there.
type ItemState struct {
	// State is one of running, done, failed — backlog has no record.
	State string `json:"state"`
	// Why is the record's reason: the failure's text for a failed item.
	Why string `json:"why,omitempty"`
	// StartedAt and EndedAt are RFC 3339, set as the item moves.
	StartedAt string `json:"startedAt,omitempty"`
	EndedAt   string `json:"endedAt,omitempty"`
	// Session is the identity of the agent in flight where the record
	// stands running: the session the agentcore backend invoked the item
	// under. It is persisted at launch so a crash does not take the
	// agent's identity with it — the recovery of an interrupted item
	// names it, and the operator can say where the work that died with
	// the factory host stands. Empty for a backend with no session
	// outside the factory host, and for an item not in flight.
	Session string `json:"session,omitempty"`
	// AttemptID and ClaimID identify the durable asynchronous invocation and
	// its current ownership claim. They are empty for foreground backends and
	// for records between workflow steps.
	AttemptID string `json:"attemptId,omitempty"`
	ClaimID   string `json:"claimId,omitempty"`
	// WorkspaceLocation is the immutable staged snapshot currently owned by
	// the item. WorkspacePointer distinguishes that pointer from legacy
	// fixed-key snapshots, which remain readable for older deployments.
	WorkspaceLocation string `json:"workspaceLocation,omitempty"`
	WorkspacePointer  bool   `json:"workspacePointer,omitempty"`
	// Step is the step a workflow item is on: the step in flight where one
	// runs, the failed step where one stands failed, the next pending step
	// otherwise. Empty for an item that names no workflow, and synced from
	// Steps by syncStep at every change.
	Step string `json:"step,omitempty"`
	// Steps is a workflow item's step progress, in the workflow's order:
	// every step's state and its times. Empty for an
	// item that names no workflow — a record without steps is a plain
	// record, however the item was written.
	Steps []StepState `json:"steps,omitempty"`
	// ContextHash identifies the resolved context used by the recorded
	// workflow progress. Empty for plain items and legacy records.
	ContextHash string `json:"contextHash,omitempty"`
}

// syncStep sets the record's current step from its steps: the step in
// flight where one runs, the failed step where one stands failed, the next
// pending step otherwise, and none where every step stands done or there
// are no steps. Every change to a record's steps goes through this, so the
// two never drift.
func syncStep(st *ItemState) {
	st.Step = ""
	for i := range st.Steps {
		if st.Steps[i].State == StepRunning {
			st.Step = st.Steps[i].Name
			return
		}
	}
	for i := range st.Steps {
		if st.Steps[i].State == StepFailed {
			st.Step = st.Steps[i].Name
			return
		}
	}
	for i := range st.Steps {
		if st.Steps[i].State == StepPending {
			st.Step = st.Steps[i].Name
			return
		}
	}
}

// cloneItemState keeps a record transition from mutating the step backing
// array shared with the snapshot or an outbox intent. StepState contains only
// strings, so copying the slice is a deep copy of the record's mutable data.
func cloneItemState(st ItemState) ItemState {
	st.Steps = append([]StepState(nil), st.Steps...)
	return st
}

// stateFile is the state as written beside the items file.
type stateFile struct {
	Items map[string]ItemState `json:"items"`
}

// Store is the state a factory works from: the record of what happened to
// each item, the per-item logs, and the hold that keeps a second factory
// off the state. The file-backed store beside the items file is the
// default implementation, and the store that mirrors logs to S3 keeps the
// launchers' files in scratch and the durable copies in the bucket; the
// run and the work list API both work through this seam, and a test needs
// no state on disk. The launcher paths (LogPath, StepLogPath) are always
// local files a child opens — the durable mirror is the store's own
// concern, pushed at Sync.
type Store interface {
	// Load reads the record: every item's ItemState, keyed by the item's id.
	Load() (map[string]ItemState, error)
	// Save writes the record, the way a torn write must never leave a
	// restart unsure which items were running.
	Save(items map[string]ItemState) error
	// LogPath is where one item's agent output is kept.
	LogPath(id string) string
	// StepLogPath is where one workflow step's agent output is kept: a
	// file of its own under the item's log directory, so a step's re-run
	// stands beside the attempts before it and the item's kept log can
	// read the steps in order.
	StepLogPath(id, step string) string
	// ReadLog is one item's kept output as the store keeps it: the file
	// where the file store stands, the scratch where it is fresh, the
	// durable mirror where the scratch has none — so a state opened
	// on another machine still answers the log. ok false where none was
	// ever kept.
	ReadLog(id string) (string, bool, error)
	// ReadStepLog is one workflow step's kept output, read the same way.
	ReadStepLog(id, step string) (string, bool, error)
	// AppendLog moves bytes to the end of an item's kept output: the
	// file's append, or — where the logs mirror elsewhere — the scratch's,
	// materialising it from the durable copy first.
	AppendLog(id string, data []byte) error
	// DeleteLogs takes an item's kept output and its step logs out of the
	// store: the files, the scratch, and the durable mirrors alike.
	DeleteLogs(id string) error
	// Sync pushes what changed in the scratch to the durable store. The
	// file store has nothing to push and answers nil.
	Sync() error
	// Renew holds the store's lock for another interval: the file store's
	// pid lock needs nothing, a shared lease must be heartbeat or it is
	// lost. A lost lease is an error naming the holder who took the
	// state.
	Renew() error
	// Close releases the store's hold on the state.
	Close()
}

// The files the state keeps beside one items file, named from the items
// path alone, so the run and a command beside the file reach the same ones.

func stateFileFor(itemsPath string) string { return itemsPath + ".state.json" }

func lockFileFor(itemsPath string) string { return itemsPath + ".lock" }

func logDirFor(itemsPath string) string { return itemsPath + ".logs" }

func abortsDirFor(itemsPath string) string { return itemsPath + ".aborts" }

// ResolveItemDir is the directory the factory actually operates on
// for an item: dir unchanged where it is already absolute, or where
// baseDir is empty; otherwise dir resolved against baseDir. baseDir comes
// from factory.yaml's own baseDir, letting an operator keep the items
// file's dir fields short and portable, independent of the directory the
// factory command happens to start from.
func ResolveItemDir(baseDir, dir string) string {
	if baseDir == "" || filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(baseDir, dir)
}

// ItemWorkspaceDir is the harness's own working directory for an item: a
// `workspace` subdirectory of the item's own directory (the `dir` the items
// file names), bind-mounted into the container under the docker backend,
// and the bare backend's own process working directory.
func ItemWorkspaceDir(itemDir string) string {
	return filepath.Join(itemDir, "workspace")
}

// ItemConfigDir is where the docker backend renders one item's scoped,
// per-launch harness config: a `config` subdirectory of the item's own
// directory, alongside `workspace` — the item's own directory is the
// storage location for everything the factory keeps about that one
// item's launch.
func ItemConfigDir(itemDir string) string {
	return filepath.Join(itemDir, "config")
}

// ItemWorkspaceStoreDir is the local workspace store for an item: the
// durable half of its workspace, `workspace-store` beside the
// `workspace` scratch. The factory owns it; Remove takes it with the
// item.
func ItemWorkspaceStoreDir(itemDir string) string {
	return filepath.Join(itemDir, "workspace-store")
}

// ItemLogFile is a second copy of an item's kept output, written under
// the item's own directory alongside workspace/ and config/. LogPathFor
// is the canonical copy, kept beside the items file — `work logs` and the
// work list API both read from that one, live, while the agent runs;
// this one is written once the agent has ended, for an item's own
// directory to carry everything about its launch on its own.
func ItemLogFile(itemDir string) string {
	return filepath.Join(itemDir, "log")
}

// logCopyChild wraps a Child so that once it ends, whatever the outcome,
// its kept log is copied into the item's own directory too. The copy runs
// after Wait returns, not live alongside the agent's own output: the
// canonical log (logPath) is what streams while the agent runs, and by
// the time Wait returns the backend that started the child has already
// finished writing to it, so a plain read-then-write is enough.
type logCopyChild struct {
	Child
	logPath     string
	itemLogPath string
}

func (c logCopyChild) Unwrap() Child { return c.Child }

func (c logCopyChild) Wait() error {
	err := c.Child.Wait()
	// Best-effort: a failure here — the item's own directory gone, a
	// permissions problem — does not change the item's own recorded
	// outcome, the way a failing shutdown script already does not either.
	if data, rerr := os.ReadFile(c.logPath); rerr == nil {
		_ = os.WriteFile(c.itemLogPath, data, 0o600)
	}
	return err
}

// withItemLogCopy wraps child so its kept log is copied into the item's
// own directory once it ends — see logCopyChild.
func withItemLogCopy(child Child, logPath, itemLogPath string) Child {
	return logCopyChild{Child: child, logPath: logPath, itemLogPath: itemLogPath}
}

// LogPathFor is where one item's kept output stands beside the items file.
func LogPathFor(itemsPath, id string) string {
	return filepath.Join(logDirFor(itemsPath), id+".log")
}

// interruptedWhy is what a restart's recovery records for an item the prior
// run left running: the reason the record carries, and the note the item's
// log gains. Where the record names the session the agent was invoked
// under, the reason says where that agent may still be working: the crash
// took the factory's watch, not the session's turn.
const interruptedWhy = "the factory stopped while it was running"

func interruptedWhyFor(st ItemState) string {
	if st.Session != "" {
		return interruptedWhy + " — its agent may still be working session " + st.Session
	}
	return interruptedWhy
}

// noteClock is the time a state-change note is stamped with. A variable so
// tests pin the timestamp rather than depend on the clock.
var noteClock = func() string { return time.Now().UTC().Format(time.RFC3339) }

// noteLine renders one state-change note: the line carries the spinloop:
// prefix, a timestamp, and the item's id, so it interleaves with the
// agent's own output in the same file, is never mistaken for it, and
// names the item even where only a copy of the log survives.
func noteLine(id, message string) string {
	return "spinloop: " + noteClock() + " " + id + ": " + message + "\n"
}

// noteState appends one state-change note about an item to each of the
// given file paths: see noteLine for the line. The append is best-effort
// by design: the error from the first path that fails is returned for the
// caller's own log line, and no caller lets it change an item's outcome.
func noteState(id, message string, paths ...string) error {
	line := noteLine(id, message)
	var firstErr error
	for _, path := range paths {
		if err := appendNoteLine(path, line); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// appendNoteLine appends one line to a log, creating it where none stands:
// a note is owed even where the agent never wrote — a launch that failed
// before its exec, a recovery of a left-running item.
func appendNoteLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(line)
	return err
}

// isExistingFile reports whether a file stands at path.
func isExistingFile(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// fileStore is the state beside one items file: the state file, the log
// directory, and the lock.
type fileStore struct {
	statePath string
	logsDir   string
	lockPath  string
	pid       int
}

// recoverRecords performs the recovery a restart owes on the loaded record:
// an item a prior run left running is recorded failed, naming the
// interruption (and, where the record names it, the session its agent may
// still be working), and is not re-run; a workflow item resumes where the
// work stopped — the step it left running back to pending, the steps before
// it standing done. It reports whether the record changed and what it
// touched, so the caller can save the record and note each log. The file
// store and the shared state owe the same recovery; this is the
// one place it is stated.
func recoverRecords(items map[string]ItemState) (changed bool, recovered []string, resumed []struct{ id, step string }) {
	now := time.Now().UTC().Format(time.RFC3339)
	for id, st := range items {
		if st.State != StateRunning {
			continue
		}
		if len(st.Steps) > 0 {
			// A workflow item resumes where the work stopped: the step it
			// left running goes back to pending, the steps before it stand
			// done, and the item is back in the backlog at its first step
			// not done — the interrupted step runs again. It is not recorded
			// failed.
			for i := range st.Steps {
				if st.Steps[i].State == StepRunning {
					st.Steps[i] = StepState{Name: st.Steps[i].Name, State: StepPending}
				}
			}
			st.Why = ""
			st.EndedAt = ""
			syncStep(&st)
			items[id] = st
			changed = true
			resumed = append(resumed, struct{ id, step string }{id, st.Step})
			continue
		}
		st.State = StateFailed
		st.Why = interruptedWhyFor(st)
		st.EndedAt = now
		items[id] = st
		changed = true
		recovered = append(recovered, id)
	}
	return changed, recovered, resumed
}

// noteRecovery notes each touched item's kept log — the recovered ones
// failed, the resumed ones back at their step — best-effort, the way the
// recovery always has: at a store's open the item's own directory is not
// resolved, and a note that cannot be written must not fail the recovery,
// and the run's own log does not stand yet. The note goes through the
// store, so a state whose logs mirror from elsewhere carries the note
// onto the durable copy rather than over it.
func noteRecovery(s Store, items map[string]ItemState, recovered []string, resumed []struct{ id, step string }) {
	for _, id := range recovered {
		_ = s.AppendLog(id, []byte(noteLine(id, "failed: "+items[id].Why)))
	}
	for _, r := range resumed {
		_ = s.AppendLog(r.id, []byte(noteLine(r.id, "resumed at step "+r.step+": "+interruptedWhy)))
	}
}

// OpenStore opens the state beside the items file: it takes the file's
// lock, refusing a second factory for the same file, and performs the
// recovery a restart owes.
func OpenStore(itemsPath string) (Store, error) {
	s, err := openFileStore(itemsPath)
	if err != nil {
		return nil, err
	}
	if err := recoverStore(s); err != nil {
		s.dropLock()
		return nil, err
	}
	return s, nil
}

// recoverStore loads a store's record, performs the recovery a restart
// owes, and saves and notes it where it changed. Every state backend
// opens through here, so a restart recovers the same way wherever the work
// stands.
func recoverStore(s Store) error {
	items, err := s.Load()
	if err != nil {
		return err
	}
	// A custom runtime attempt may still be running after the factory host
	// went away. Do not run the foreground recovery over those records: the
	// attempt store owns their recovery and WorkList resumes the same claim
	// rather than starting a second agent.
	protected := map[string]ItemState{}
	if provider, ok := s.(AttemptStoreProvider); ok && provider.AttemptStore() != nil {
		if recovering, ok := provider.AttemptStore().(interface{ RecoverPending(context.Context) error }); ok {
			if err := recovering.RecoverPending(context.Background()); err != nil {
				return err
			}
		}
		active, activeErr := provider.AttemptStore().ActiveAttempts(context.Background())
		if activeErr != nil {
			return activeErr
		}
		byItem := make(map[string][]AttemptRecord, len(active))
		for _, record := range active {
			byItem[record.ItemID] = append(byItem[record.ItemID], record)
		}
		for id, st := range items {
			records := byItem[id]
			if len(records) == 0 {
				continue
			}
			if st.State != StateRunning {
				return fmt.Errorf("active attempt %s belongs to item %s, but its state is %s", records[0].AttemptID, id, st.State)
			}
			for _, record := range records {
				if st.AttemptID != record.AttemptID || st.ClaimID != "" && st.ClaimID != record.ClaimID {
					return fmt.Errorf("active attempt %s does not match item %s state (attempt %s, claim %s)", record.AttemptID, id, st.AttemptID, st.ClaimID)
				}
			}
			protected[id] = st
			delete(items, id)
		}

	}
	changed, recovered, resumed := recoverRecords(items)
	for id, st := range protected {
		items[id] = st
	}
	if !changed {
		return nil
	}
	if err := s.Save(items); err != nil {
		return err
	}
	noteRecovery(s, items, recovered, resumed)
	return nil
}

// openFileStore takes the file's lock and prepares the log directory,
// without the recovery OpenStore performs.
func openFileStore(itemsPath string) (*fileStore, error) {
	statePath := stateFileFor(itemsPath)
	lockPath := lockFileFor(itemsPath)

	pid, err := takeLock(lockPath)
	if err != nil {
		return nil, err
	}
	s := &fileStore{
		statePath: statePath,
		logsDir:   logDirFor(itemsPath),
		lockPath:  lockPath,
		pid:       pid,
	}
	if err := os.MkdirAll(s.logsDir, 0o700); err != nil {
		s.dropLock()
		return nil, fmt.Errorf("opening the log directory beside %s: %v", itemsPath, err)
	}
	return s, nil
}

// Close releases the file's lock.
func (s *fileStore) Close() { s.dropLock() }

// takeLock claims the lock file for this process. A lock held by a live
// process is refused, naming the holder; a lock whose process is gone is
// taken over.
func takeLock(path string) (int, error) {
	pid := os.Getpid()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err == nil {
		f.WriteString(fmt.Sprintf("%d", pid))
		f.Close()
		return pid, nil
	}
	if !os.IsExist(err) {
		return 0, fmt.Errorf("taking the lock beside the work items file: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, fmt.Errorf("reading the lock held beside the work items file: %v", err)
	}
	var holder int
	if _, err := fmt.Sscanf(string(data), "%d", &holder); err == nil && alive(holder) {
		return 0, fmt.Errorf("another factory (pid %d) is working this items file", holder)
	}
	if err := os.Remove(path); err != nil {
		return 0, fmt.Errorf("taking over a stale lock beside the work items file: %v", err)
	}
	f, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, fmt.Errorf("taking over the lock beside the work items file: %v", err)
	}
	f.WriteString(fmt.Sprintf("%d", pid))
	f.Close()
	return pid, nil
}

// dropLock releases the lock file, the way a clean exit leaves it: gone.
func (s *fileStore) dropLock() {
	os.Remove(s.lockPath)
}

// LoadStateFile reads the record beside the items file without taking the
// lock and without the recovery a start performs: a command beside the file
// reads what is there, and a record left running stands until a start makes
// it failed. An absent file is an empty record.
func LoadStateFile(itemsPath string) (map[string]ItemState, error) {
	return readStateFile(stateFileFor(itemsPath))
}

// SaveStateFile writes the record beside the items file, atomically, without
// taking the lock: the command's write, the way the run's save is one — a
// torn write must never leave a restart unsure which items were running.
func SaveStateFile(itemsPath string, items map[string]ItemState) error {
	if items == nil {
		items = map[string]ItemState{}
	}
	return writeStateFile(stateFileFor(itemsPath), stateFile{Items: items})
}

// LockStatus reports the lock's holder and whether the holder is alive, an
// absent lock being no holder: the read-only check a command beside the file
// makes before it waits on a run, the liveness the run's takeover judges by.
func LockStatus(itemsPath string) (pid int, live bool, err error) {
	data, err := os.ReadFile(lockFileFor(itemsPath))
	if err != nil {
		if os.IsNotExist(err) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("reading the lock beside the work items file: %v", err)
	}
	if _, err := fmt.Sscanf(string(data), "%d", &pid); err != nil {
		return 0, false, fmt.Errorf("the lock beside the work items file is not a pid: %v", err)
	}
	return pid, alive(pid), nil
}

// Load reads the record, an absent file being an empty one.
func (s *fileStore) Load() (map[string]ItemState, error) {
	return readStateFile(s.statePath)
}

// save writes the record as the file's state, atomically.
func (s *fileStore) save(sf stateFile) error {
	return writeStateFile(s.statePath, sf)
}

// readStateFile reads the record at the state's path, an absent file being
// an empty one.
func readStateFile(path string) (map[string]ItemState, error) {
	var sf stateFile
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]ItemState{}, nil
		}
		return nil, fmt.Errorf("reading the state beside the work items file: %v", err)
	}
	if err := json.Unmarshal(data, &sf); err != nil {
		return nil, fmt.Errorf("the state beside the work items file is not a record: %v", err)
	}
	if sf.Items == nil {
		sf.Items = map[string]ItemState{}
	}
	return sf.Items, nil
}

// writeStateFile writes the record to the state's path, atomically: a torn
// write must never leave a restart unsure which items were running.
func writeStateFile(path string, sf stateFile) error {
	data, err := json.MarshalIndent(sf, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// Save writes the record, atomically.
func (s *fileStore) Save(items map[string]ItemState) error {
	if items == nil {
		items = map[string]ItemState{}
	}
	return s.save(stateFile{Items: items})
}

// LogPath is where one item's agent output is kept, beside the items file.
func (s *fileStore) LogPath(id string) string {
	return filepath.Join(s.logsDir, id+".log")
}

// StepLogPath is where one workflow step's agent output is kept: a file of
// the step's name under the item's own log directory beside the items file.
func (s *fileStore) StepLogPath(id, step string) string {
	return filepath.Join(s.logsDir, id, step+".log")
}

// ReadLog is the item's kept file: the file beside the items file is the
// durable copy, so the read is the file's own.
func (s *fileStore) ReadLog(id string) (string, bool, error) {
	data, err := os.ReadFile(s.LogPath(id))
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("reading the output kept for item %q: %v", id, err)
	}
	return string(data), true, nil
}

// ReadStepLog is one step's kept file.
func (s *fileStore) ReadStepLog(id, step string) (string, bool, error) {
	data, err := os.ReadFile(s.StepLogPath(id, step))
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("reading the output kept for item %q's step %q: %v", id, step, err)
	}
	return string(data), true, nil
}

// AppendLog appends to the item's kept file, standing it up where the
// agent has written none yet.
func (s *fileStore) AppendLog(id string, data []byte) error {
	f, err := os.OpenFile(s.LogPath(id), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(data)
	return err
}

// DeleteLogs removes the item's kept file and its step-log directory.
func (s *fileStore) DeleteLogs(id string) error {
	if err := os.Remove(s.LogPath(id)); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.RemoveAll(filepath.Join(s.logsDir, id)); err != nil {
		return err
	}
	return nil
}

// Sync has nothing to push: the file beside the items file is already
// where the logs stand.
func (s *fileStore) Sync() error { return nil }

// Renew has nothing to heartbeat: a live process holds the pid lock for
// as long as it runs.
func (s *fileStore) Renew() error { return nil }
