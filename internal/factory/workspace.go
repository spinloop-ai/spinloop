package factory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/spinloop-ai/spinloop/internal/workspace"
)

// sessionSyncedLauncher is a backend that provisions and stores the
// attempt's workspace itself, where the agent actually runs — the
// agentcore launcher, whose scratch lives on the session microVM and
// moves through presigned commands. The bracket still starts the item
// clean and notes the relocation for it; the mirror and the sync-back
// are the launcher's, at the invoke.
type sessionSyncedLauncher interface {
	Launcher
	sessionSyncedWorkspace() bool
}

// workspaceSyncTimeout bounds one sync of a code-sized workspace: long
// enough for a wide mirror over a distant bucket, short enough that a
// wedged transfer fails the attempt rather than parking it.
var workspaceSyncTimeout = 10 * time.Minute

// WithWorkspace wraps a backend's launches in the workspace contract:
// the attempt works a scratch mirrored exactly from the store, and only
// a clean end syncs it back — a failed, stopped or interrupted attempt
// leaves the store untouched and the retry mirrors clean. An item's
// first-ever attempt starts from an empty store; anything already
// standing in its workspace when it is admitted for the first time is
// relocated aside, never deleted, and the move noted in its log.
// createDirs is the run's item-directory policy — the same flag the
// backend carries: where the run creates missing directories the bracket
// provisions them before mirroring; where it does not, a missing
// directory is left to the backend's own refusal, and the workspace
// touches nothing.
func WithWorkspace(inner Launcher, store workspace.Store, baseDir string, createDirs bool) Launcher {
	_, session := inner.(sessionSyncedLauncher)
	launcher := &workspaceLauncher{inner: inner, store: store, baseDir: baseDir, createDirs: createDirs, sessionSynced: session}
	if _, ok := inner.(AttemptWatcher); ok {
		// Keep the optional watcher capability on the decorated launcher. A
		// method on workspaceLauncher itself would make every ordinary backend
		// look watch-capable and could hide the durable fallback.
		return &workspaceAttemptWatcherLauncher{workspaceLauncher: launcher}
	}
	return launcher
}

// workspaceAttemptWatcherLauncher is used only when the wrapped backend can
// reattach an existing invocation. ConfigureAttemptDispatch unwraps this type
// just like workspaceLauncher when it injects the durable attempt store.
type workspaceAttemptWatcherLauncher struct {
	*workspaceLauncher
}

func (l *workspaceAttemptWatcherLauncher) WatchAttempt(item Item, logPath string, record AttemptRecord) (Child, string, error) {
	watcher, ok := l.inner.(AttemptWatcher)
	if !ok {
		return nil, "", fmt.Errorf("the dispatch backend does not support watching durable attempts")
	}
	return watcher.WatchAttempt(item, logPath, record)
}

type workspaceLauncher struct {
	inner         Launcher
	store         workspace.Store
	baseDir       string
	createDirs    bool
	sessionSynced bool
}

// Launch brackets one attempt: relocate-aside and mirror-in before the
// backend's Launch (which runs startup scripts in the scratch, and so
// must not begin before the mirror), and — through the returned Child —
// the sync-back after a clean end.
// LaunchAttempt preserves the optional asynchronous launcher capability through
// the workspace decorator. The custom AgentCore runtime owns its remote
// workspace mirror, so no host-side bracket is inserted between the durable
// claim and InvokeAgentRuntime.
// AttemptCapable reports the inner launcher's capability rather than exposing
// LaunchAttempt on every decorated backend.
func (l *workspaceLauncher) AttemptCapable() bool { return supportsAttemptLauncher(l.inner) }

func (l *workspaceLauncher) LaunchAttempt(item Item, logPath string, attempt Attempt) (Child, string, error) {
	launcher, ok := l.inner.(AttemptLauncher)
	if !ok {
		return nil, "", fmt.Errorf("the dispatch backend does not support durable asynchronous attempts")
	}
	return launcher.LaunchAttempt(item, logPath, attempt)
}

func (l *workspaceLauncher) Launch(item Item, logPath string) (Child, string, error) {
	dir := ResolveItemDir(l.baseDir, item.Dir)
	_, statErr := os.Stat(dir)
	switch {
	case statErr == nil:
	case os.IsNotExist(statErr) && !l.createDirs:
		// A missing item directory is the backend's refusal to make,
		// not the workspace's: pass through untouched so the launch
		// fails the way the run's --create-item-dirs policy says.
		return l.inner.Launch(item, logPath)
	case os.IsNotExist(statErr):
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, "", fmt.Errorf("item %q's directory %s: %v", item.ID, dir, err)
		}
	default:
		return nil, "", fmt.Errorf("item %q's directory %s: %v", item.ID, dir, statErr)
	}
	scratch := ItemWorkspaceDir(dir)
	ctx, cancel := context.WithTimeout(context.Background(), workspaceSyncTimeout)
	defer cancel()
	scope := workspace.Scope{ID: item.ID, Dir: dir}

	// The first-ever admission is the one that relocates: after it, the
	// scratch is disposable by contract, and the retry of a failed
	// attempt wipes its wreck in silence.
	first := !isExistingFile(workspaceStartedMarker(dir))
	if err := markWorkspaceStarted(dir); err != nil {
		return nil, "", fmt.Errorf("item %q's workspace marker: %v", item.ID, err)
	}

	has := false
	if !l.sessionSynced {
		// A session-synchronised backend owns the snapshot read as well as the
		// mirror and sync-back. Do not make a host-side AWS call which can fail
		// an attempt before the remote supervisor gets a chance to run.
		var err error
		has, err = l.store.HasSnapshot(ctx, scope)
		if err != nil {
			return nil, "", fmt.Errorf("item %q: workspace: %v", item.ID, err)
		}
	}
	var notes []string
	if first {
		// The item's first durable attempt: whatever stands around is
		// not workspace state, and the contract says it neither seeds
		// the item nor survives silently.
		moved, err := relocateAside(dir, scratch)
		if err != nil {
			return nil, "", fmt.Errorf("item %q: relocating the existing workspace aside: %v", item.ID, err)
		}
		if moved > 0 {
			notes = append(notes, fmt.Sprintf("workspace: item starts clean — moved %d existing entr%s aside", moved, pluralise(moved)))
		}
		retired, err := workspace.RetireStore(scope, func(from, name string) error {
			target, err := relocatedDir(dir)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			return os.Rename(from, filepath.Join(target, name))
		})
		if err != nil {
			return nil, "", fmt.Errorf("item %q: retiring the pre-existing workspace store aside: %v", item.ID, err)
		}
		if retired {
			notes = append(notes, "workspace: retired an unsynced workspace-store directory aside")
		}
	}
	if !l.sessionSynced {
		n, err := l.store.MirrorIn(ctx, scope, scratch)
		if err != nil {
			return nil, "", fmt.Errorf("item %q: workspace mirror-in failed: %v", item.ID, err)
		}
		if has {
			notes = append(notes, fmt.Sprintf("workspace: mirrored %s from the store", workspace.FormatBytes(n)))
		} else {
			notes = append(notes, "workspace: clean start — the store holds no snapshot")
		}
	}
	child, sessionID, err := l.inner.Launch(item, logPath)
	if err != nil {
		return nil, "", err
	}
	return &workspaceChild{
		Child:      child,
		l:          l,
		item:       item,
		logPath:    logPath,
		dir:        dir,
		scratch:    scratch,
		startNotes: notes,
	}, sessionID, nil
}

// workspaceStartedMarker records that an item has been admitted at least
// once: after it the scratch is disposable by contract, and the
// clean-start relocation is over. It sits beside the scratch and the
// store, and Remove takes it with the item.
func workspaceStartedMarker(dir string) string {
	return filepath.Join(dir, ".workspace-started")
}

func markWorkspaceStarted(dir string) error {
	f, err := os.OpenFile(workspaceStartedMarker(dir), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	return f.Close()
}

// relocateAside moves the scratch's existing entries to a stamped
// directory under the item's own directory, and returns how many it
// moved. Nothing is deleted: an operator's checkout is a different class
// of accident to silently inherit than it is to relocate loudly.
func relocateAside(dir, scratch string) (int, error) {
	entries, err := os.ReadDir(scratch)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	if len(entries) == 0 {
		return 0, nil
	}
	target, err := relocatedDir(dir)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return 0, err
	}
	for _, e := range entries {
		if err := os.Rename(filepath.Join(scratch, e.Name()), filepath.Join(target, e.Name())); err != nil {
			return 0, err
		}
	}
	return len(entries), nil
}

// relocateClock stamps the aside directory. A variable so tests name the
// directory they assert on rather than race the clock.
var relocateClock = func() string { return time.Now().UTC().Format("20060102T150405Z") }

// relocatedDir is the aside directory — stamped, and de-collided within
// the stamp's own second where an item is admitted twice in one breath.
func relocatedDir(dir string) (string, error) {
	base := filepath.Join(dir, "relocated-"+relocateClock())
	target := base
	for i := 1; ; i++ {
		if _, err := os.Stat(target); os.IsNotExist(err) {
			return target, nil
		} else if err != nil {
			return "", err
		}
		target = fmt.Sprintf("%s-%d", base, i)
	}
}

func pluralise(n int) string {
	if n == 1 {
		return "y"
	}
	return "ies"
}

// workspaceChild is the attempt as the work list holds it: when the
// agent ends clean, the scratch syncs back to the store exactly; when
// it does not, the store never hears of the attempt, and the retry
// mirrors clean. The start-of-attempt notes are written once the agent
// has ended — every backend opens its log truncating, so a note made
// before the agent began would not survive it; the note line carries
// the timestamp of the start the log lost.
type workspaceChild struct {
	Child
	mu         sync.Mutex
	l          *workspaceLauncher
	item       Item
	logPath    string
	dir        string
	scratch    string
	startNotes []string
}

func (c *workspaceChild) Unwrap() Child { return c.Child }

func (c *workspaceChild) Wait() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	err := c.Child.Wait()
	for _, note := range c.startNotes {
		c.note(note)
	}
	c.startNotes = nil
	if err == nil && !c.l.sessionSynced {
		if stripErr := stripContextFromWorkspace(c.scratch, c.item.Context); stripErr != nil {
			err = fmt.Errorf("excluding context from workspace sync-back: %v", stripErr)
		}
	}
	if err == nil && !c.l.sessionSynced {
		ctx, cancel := context.WithTimeout(context.Background(), workspaceSyncTimeout)
		defer cancel()
		scope := workspace.Scope{ID: c.item.ID, Dir: c.dir}
		n, serr := c.l.store.SyncBack(ctx, scope, c.scratch)
		switch {
		case serr != nil:
			// Durability is the step's contract: a step whose work
			// cannot be stored did not succeed, whatever the agent
			// thought it ended with.
			c.note("workspace: sync-back failed — the store keeps the last good snapshot")
			err = fmt.Errorf("workspace sync-back failed: %v", serr)
		default:
			c.note(fmt.Sprintf("workspace: synced %s back to the store", workspace.FormatBytes(n)))
		}
	}
	return err
}

// note appends one workspace line to the attempt's kept logs — the
// canonical log always, and the item's own copy where it already
// stands — the way every state-change note is kept.
func (c *workspaceChild) note(message string) {
	paths := []string{c.logPath}
	if cp := ItemLogFile(c.dir); isExistingFile(cp) {
		paths = append(paths, cp)
	}
	_ = noteState(c.item.ID, message, paths...)
}
