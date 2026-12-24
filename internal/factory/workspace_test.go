package factory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/workspace"
)

// fakeBackend stands in for a dispatch backend: each launch mutates the
// scratch the way the attempt's agent would, and its child ends with the
// scripted error — nil standing for a clean end.
type fakeBackend struct {
	mu     sync.Mutex
	t      *testing.T
	calls  int
	errs   []error
	agent  func(t *testing.T, scratch string)
	launch error
}

func (f *fakeBackend) Launch(item Item, logPath string) (Child, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.launch != nil {
		return nil, "", f.launch
	}
	f.calls++
	if f.agent != nil {
		f.agent(f.t, ItemWorkspaceDir(item.Dir))
	}
	i := f.calls - 1
	var err error
	if i < len(f.errs) {
		err = f.errs[i]
	}
	return newFakeChild(err, nil), "", nil
}

// sessionFakeBackend additionally carries the marker the bracket reads
// to leave the workspace to the backend — the agentcore shape.
type sessionFakeBackend struct{ *fakeBackend }

func (*sessionFakeBackend) sessionSyncedWorkspace() bool { return true }

// countingStore counts the host-side syncs a bracket runs, wrapping any
// real store.
type countingStore struct {
	workspace.Store
	mu       sync.Mutex
	mirrors  int
	syncs    int
	hasCalls int
	syncErr  error
	mirrorEr error
	hasErr   error
}

func (c *countingStore) HasSnapshot(ctx context.Context, s workspace.Scope) (bool, error) {
	c.mu.Lock()
	c.hasCalls++
	err := c.hasErr
	c.mu.Unlock()
	if err != nil {
		return false, err
	}
	return c.Store.HasSnapshot(ctx, s)
}

func (c *countingStore) MirrorIn(ctx context.Context, s workspace.Scope, scratch string) (int64, error) {
	c.mu.Lock()
	c.mirrors++
	err := c.mirrorEr
	c.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return c.Store.MirrorIn(ctx, s, scratch)
}

func (c *countingStore) SyncBack(ctx context.Context, s workspace.Scope, scratch string) (int64, error) {
	c.mu.Lock()
	c.syncs++
	err := c.syncErr
	c.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return c.Store.SyncBack(ctx, s, scratch)
}

// bracketHarness is one test's world: an item directory, the local
// store, a backend whose launches a test scripts, and the shared log.
type bracketHarness struct {
	t       *testing.T
	dir     string
	logPath string
	store   *countingStore
	backend *fakeBackend
	l       Launcher
}

func newBracketHarness(t *testing.T) *bracketHarness {
	t.Helper()
	h := &bracketHarness{t: t}
	h.dir = t.TempDir()
	h.logPath = filepath.Join(h.dir, "log")
	h.backend = &fakeBackend{}
	h.store = &countingStore{Store: &workspace.LocalStore{}}
	h.reset()
	return h
}

// reset re-wires the bracket over the same directory and store with the
// current backend script — the shape of a retry: same item, same store,
// new attempt.
func (h *bracketHarness) reset() {
	h.backend.t = h.t
	h.l = WithWorkspace(h.backend, h.store, "", true)
}

func (h *bracketHarness) item() Item {
	return Item{ID: "a", Dir: h.dir}
}

func (h *bracketHarness) scratch() string { return ItemWorkspaceDir(h.dir) }

func (h *bracketHarness) attempt(agent func(*testing.T, string), endErr error) error {
	h.backend.agent = agent
	h.backend.errs = append(h.backend.errs, endErr)
	h.reset()
	child, _, err := h.l.Launch(h.item(), h.logPath)
	if err != nil {
		return err
	}
	return child.Wait()
}

func (h *bracketHarness) log() string { return readFile(h.t, h.logPath) }

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func contains(list []string, s string) bool {
	for _, e := range list {
		if e == s {
			return true
		}
	}
	return false
}

func relocatedDirs(t *testing.T, dir string) []string {
	t.Helper()
	out, err := filepath.Glob(filepath.Join(dir, "relocated-*"))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestBracket_CleanStartRelocatesExistingWorkspace(t *testing.T) {
	h := newBracketHarness(t)
	writeFile(t, filepath.Join(h.scratch(), "designs", "old.txt"), "an operator's checkout")
	writeFile(t, filepath.Join(h.scratch(), "main.go"), "package main")

	if err := h.attempt(nil, nil); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if got := names(t, h.scratch()); len(got) != 0 {
		t.Fatalf("the agent worked a pre-populated scratch: %v", got)
	}
	relocated := relocatedDirs(t, h.dir)
	if len(relocated) != 1 {
		t.Fatalf("expected one relocated-<stamp> directory, got %v", relocated)
	}
	if got := names(t, relocated[0]); len(got) != 2 {
		t.Fatalf("the aside directory holds %v; want both moved entries", got)
	}
	text := h.log()
	if !strings.Contains(text, "item starts clean") || !strings.Contains(text, "moved 2 existing entries aside") {
		t.Fatalf("the relocation was not noted: %s", text)
	}
	if !strings.Contains(text, "workspace: clean start") {
		t.Fatalf("the clean start was not noted: %s", text)
	}
	// A clean sync of an empty scratch still syncs: the store exists now,
	// and the second attempt mirrors from it, not from the old directory.
	if got := names(t, ItemWorkspaceStoreDir(h.dir)); !contains(got, ".spinloop-synced") {
		t.Fatalf("the store did not gain its marker: %v", got)
	}
}

func TestBracket_RetiresUnsyncedStoreDirectory(t *testing.T) {
	h := newBracketHarness(t)
	writeFile(t, filepath.Join(h.dir, "workspace-store", "inherited"), "never synced")

	if err := h.attempt(nil, nil); err != nil {
		t.Fatal(err)
	}
	relocated, _ := filepath.Glob(filepath.Join(h.dir, "relocated-*", "workspace-store"))
	if len(relocated) != 1 {
		t.Fatalf("the unsynced store directory did not move aside: %v", relocated)
	}
	if text := h.log(); !strings.Contains(text, "retired an unsynced workspace-store") {
		t.Fatalf("the retirement was not noted: %s", text)
	}
}

func TestBracket_RetryWipesTheWreckWithoutRelocating(t *testing.T) {
	h := newBracketHarness(t)

	// Attempt one writes the wreck and dies.
	err := h.attempt(func(t *testing.T, scratch string) {
		writeFile(t, filepath.Join(scratch, "wreck.go"), "half-written")
	}, errors.New("the agent died mid-edit"))
	if err == nil {
		t.Fatal("the wrecking attempt ended clean")
	}
	// The wreck stands in the scratch between attempts — nothing has
	// synced it, nothing has deleted it yet.
	if got := names(t, h.scratch()); !contains(got, "wreck.go") {
		t.Fatalf("the wreck should still stand between attempts: %v", got)
	}

	// The retry wipes it in silence: the scratch is disposable, the
	// store — which never saw it — is the contract.
	err = h.attempt(func(t *testing.T, scratch string) {
		if got := names(t, scratch); contains(got, "wreck.go") {
			t.Errorf("the retry carried the wreck's litter: %v", got)
		}
	}, nil)
	if err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if got := relocatedDirs(t, h.dir); len(got) != 0 {
		t.Fatalf("the retry relocated instead of wiping: %v", got)
	}
	text := h.log()
	if strings.Count(text, "item starts clean") != 0 {
		t.Fatalf("the retry was noted as a relocation: %s", text)
	}
}

func TestBracket_SuccessSyncsTheStoreExactly(t *testing.T) {
	h := newBracketHarness(t)
	store := ItemWorkspaceStoreDir(h.dir)

	if err := h.attempt(func(t *testing.T, scratch string) {
		writeFile(t, filepath.Join(scratch, "a.txt"), "kept")
		writeFile(t, filepath.Join(scratch, "b.txt"), "to be deleted")
	}, nil); err != nil {
		t.Fatal(err)
	}
	got := names(t, store)
	if !contains(got, "a.txt") || !contains(got, "b.txt") {
		t.Fatalf("the first sync did not carry the step's files: %v", got)
	}

	// The next step sees them, deletes one; the sync-back propagates
	// the deletion.
	if err := h.attempt(func(t *testing.T, scratch string) {
		names := names(t, scratch)
		for _, want := range []string{"a.txt", "b.txt"} {
			if !contains(names, want) {
				t.Errorf("the step did not inherit %q: %v", want, names)
			}
		}
		if err := os.Remove(filepath.Join(scratch, "b.txt")); err != nil {
			t.Error(err)
		}
		writeFile(t, filepath.Join(scratch, "c.txt"), "new")
	}, nil); err != nil {
		t.Fatal(err)
	}
	got = names(t, store)
	if !contains(got, "a.txt") || !contains(got, "c.txt") || contains(got, "b.txt") {
		t.Fatalf("the sync-back did not replace the store exactly: %v", got)
	}

	// The kept log tells the workspace's story with sizes.
	text := h.log()
	if !strings.Contains(text, "workspace: mirrored") || !strings.Contains(text, "workspace: synced") {
		t.Fatalf("the syncs were not noted: %s", text)
	}
}

func TestBracket_FailedAttemptSyncsNothing(t *testing.T) {
	h := newBracketHarness(t)
	store := ItemWorkspaceStoreDir(h.dir)
	if err := h.attempt(func(t *testing.T, scratch string) {
		writeFile(t, filepath.Join(scratch, "keep.txt"), "the durable version")
	}, nil); err != nil {
		t.Fatal(err)
	}

	err := h.attempt(func(t *testing.T, scratch string) {
		writeFile(t, filepath.Join(scratch, "keep.txt"), "clobbered")
		writeFile(t, filepath.Join(scratch, "litter"), "x")
	}, errors.New("the run was interrupted"))
	if err == nil {
		t.Fatal("the failed attempt ended clean")
	}
	data, readErr := os.ReadFile(filepath.Join(store, "keep.txt"))
	if readErr != nil || string(data) != "the durable version" {
		t.Fatalf("the failed attempt reached the store: %q %v", data, readErr)
	}
	if got := names(t, store); contains(got, "litter") {
		t.Fatalf("the failed attempt's litter stands in the store: %v", got)
	}
}

func TestBracket_PushFailureFailsTheStepNamingTheSync(t *testing.T) {
	h := newBracketHarness(t)
	if err := h.attempt(func(t *testing.T, scratch string) {
		writeFile(t, filepath.Join(scratch, "a"), "x")
	}, nil); err != nil {
		t.Fatal(err)
	}
	h.store.syncErr = errors.New("disk full")
	err := h.attempt(nil, nil) // the agent ends clean…
	if err == nil || !strings.Contains(err.Error(), "workspace sync-back failed") {
		t.Fatalf("a failed sync-back ended the step clean or unnamed: %v", err)
	}
}

func TestBracket_PullFailureFailsTheAttemptBeforeLaunch(t *testing.T) {
	h := newBracketHarness(t)
	h.store.mirrorEr = errors.New("read denied")
	err := h.attempt(nil, nil)
	if err == nil || !strings.Contains(err.Error(), "workspace mirror-in failed") {
		t.Fatalf("the mirror failure did not fail the attempt: %v", err)
	}
	if h.backend.calls != 0 {
		t.Error("the backend launched after the mirror failed")
	}
}

// The item-directory policy belongs to the backend, not the bracket:
// where the run does not create missing directories, the launch must
// fail exactly as it did without a workspace — the bracket passes
// through, mirrors nothing, and notes nothing.
func TestBracket_MissingDirectoryIsLeftToTheBackend(t *testing.T) {
	h := newBracketHarness(t)
	missing := filepath.Join(h.dir, "nope")
	h.l = WithWorkspace(h.backend, h.store, "", false)
	_, _, err := h.l.Launch(Item{ID: "a", Dir: missing}, h.logPath)
	if err != nil {
		// The backend's own refusal stands; the workspace adds none.
		if strings.Contains(err.Error(), "workspace") {
			t.Fatalf("the refusal is the workspace's, not the backend's: %v", err)
		}
	}
	if h.store.mirrors != 0 || h.store.syncs != 0 {
		t.Fatalf("the bracket synced into a directory the run refuses to create: %d mirrors, %d syncs", h.store.mirrors, h.store.syncs)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("the bracket created the missing directory")
	}
}

func TestBracket_SessionSyncedBackendMovesItsOwnWorkspace(t *testing.T) {
	h := newBracketHarness(t)
	writeFile(t, filepath.Join(h.scratch(), "preexisting"), "an operator's checkout")
	session := &sessionFakeBackend{fakeBackend: h.backend}
	h.l = WithWorkspace(session, h.store, "", true)

	child, _, err := h.l.Launch(h.item(), h.logPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	if h.store.mirrors != 0 || h.store.syncs != 0 {
		t.Fatalf("the bracket ran host-side syncs for a session-synced backend: %d mirrors, %d syncs", h.store.mirrors, h.store.syncs)
	}
	// The clean-start guard still runs: the pre-populated scratch moved
	// aside, and the log says so.
	if got := names(t, h.scratch()); len(got) != 0 {
		t.Fatalf("the pre-existing scratch stood for the session backend: %v", got)
	}
	if text := h.log(); !strings.Contains(text, "item starts clean") {
		t.Fatalf("the relocation was not noted: %s", text)
	}
}
