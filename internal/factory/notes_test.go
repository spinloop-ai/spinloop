package factory

// The notes in the kept log: the state changes the run makes while working
// an item are appended as spinloop:-prefixed lines, interleaved with the
// agent's own output — and the item's own directory copy stays in step for
// the notes made while the run works the item.

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// pinNoteClock holds noteClock at a fixed stamp for the test's duration, so
// a test can assert a note's line exactly.
func pinNoteClock(t *testing.T, stamp string) {
	t.Helper()
	old := noteClock
	noteClock = func() string { return stamp }
	t.Cleanup(func() { noteClock = old })
}

// noteWorkList builds a work list over a fresh items file and an in-memory
// store, the dispatcher the recorder's: the loop's pieces under the test's
// hand, no run.
func noteWorkList(t *testing.T, h *fakeHarness, rec *launchRecorder, content string) (*WorkList, *memStore, string) {
	t.Helper()
	path := writeItems(t, content)
	store := newMemStore(t)
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	d.start = rec.start
	wl, err := NewWorkList(path, store, d, "http://gateway:4000", nil)
	if err != nil {
		t.Fatal(err)
	}
	return wl, store, path
}

// waitState polls the work list until the item shows the given state,
// reaping the finished children on the way.
func waitState(t *testing.T, wl *WorkList, id, state string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		wl.reap()
		for _, v := range wl.List() {
			if v.ID == id && v.State == state {
				return
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("item %q never reached %s", id, state)
}

// readNoteLog reads one of the item's kept logs, failing where it does not
// stand: every note in these tests is owed a file to land in.
func readNoteLog(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the item's log should stand: %v", err)
	}
	return string(data)
}

// --- the note itself ---------------------------------------------------------

func TestNoteState_TheLineShape(t *testing.T) {
	pinNoteClock(t, "2026-12-06T12:00:00Z")
	path := filepath.Join(t.TempDir(), "a.log")
	if err := noteState("a", "running against org/m", path); err != nil {
		t.Fatal(err)
	}
	want := "spinloop: 2026-12-06T12:00:00Z a: running against org/m\n"
	if got := readNoteLog(t, path); got != want {
		t.Errorf("the note's line should be %q, got %q", want, got)
	}
}

func TestNoteState_AppendsAfterWhatStands(t *testing.T) {
	pinNoteClock(t, "2026-12-06T12:00:00Z")
	path := filepath.Join(t.TempDir(), "a.log")
	if err := os.WriteFile(path, []byte("the agent's output\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := noteState("a", "done", path); err != nil {
		t.Fatal(err)
	}
	want := "the agent's output\nspinloop: 2026-12-06T12:00:00Z a: done\n"
	if got := readNoteLog(t, path); got != want {
		t.Errorf("the note should follow what stands: want %q, got %q", want, got)
	}
}

func TestNoteState_KeepsTheLogsInStep(t *testing.T) {
	pinNoteClock(t, "2026-12-06T12:00:00Z")
	dir := t.TempDir()
	canonical := filepath.Join(dir, "a.log")
	own := filepath.Join(dir, "log")
	if err := noteState("a", "done", canonical, own); err != nil {
		t.Fatal(err)
	}
	want := "spinloop: 2026-12-06T12:00:00Z a: done\n"
	for _, path := range []string{canonical, own} {
		if got := readNoteLog(t, path); got != want {
			t.Errorf("each log should carry the line %q, got %q", want, got)
		}
	}
}

func TestNoteState_AFailedAppendIsReported(t *testing.T) {
	pinNoteClock(t, "2026-12-06T12:00:00Z")
	good := filepath.Join(t.TempDir(), "a.log")
	bad := filepath.Join(t.TempDir(), "no", "such", "dir", "b.log")
	if err := noteState("a", "done", bad, good); err == nil {
		t.Error("a note that cannot be written should report the failure")
	}
	if got := readNoteLog(t, good); !strings.Contains(got, "spinloop: ") {
		t.Errorf("the paths that can be written should still carry the line, got %q", got)
	}
}

// --- the run's state-change paths ---------------------------------------------

func TestWorkList_TheLaunchIsNoted(t *testing.T) {
	pinNoteClock(t, "2026-12-06T12:00:00Z")
	topo := Topology{Wake: true, Nodes: []Node{runningNode("n", "org/m", nil)}}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	factory, _ := holdingFactory()
	rec := &launchRecorder{factory: factory}
	itemDir := t.TempDir()
	wl, store, _ := noteWorkList(t, h, rec, itemsFile(itemSpec{id: "a", dir: itemDir}))

	wl.pass(topo, nil)
	if rec.launchCount() != 1 {
		t.Fatalf("the item should be in flight, got %d launches", rec.launchCount())
	}
	log := readNoteLog(t, store.LogPath("a"))
	if !strings.HasPrefix(log, "spinloop: 2026-12-06T12:00:00Z a: running on n, session ses_") {
		t.Errorf("the launch should be noted with its node and session, got %q", log)
	}
	// The item's own copy is written when the agent ends, so a launch —
	// made before the first end — finds none to update, and creates none.
	if _, err := os.Stat(ItemLogFile(itemDir)); !os.IsNotExist(err) {
		t.Error("a launch note should not create the item's own copy")
	}
}

func TestWorkList_TheEndIsNotedAfterTheAgentsOutput(t *testing.T) {
	pinNoteClock(t, "2026-12-06T12:00:00Z")
	topo := Topology{Wake: true, Nodes: []Node{runningNode("n", "org/m", nil)}}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	factory, end := holdingFactory()
	rec := &launchRecorder{factory: factory}
	itemDir := t.TempDir()
	wl, store, _ := noteWorkList(t, h, rec, itemsFile(itemSpec{id: "a", dir: itemDir}))

	// The agent's own output stands in the log before anything else does.
	if err := os.WriteFile(store.LogPath("a"), []byte("the agent's output\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wl.pass(topo, nil)
	end(0)
	waitState(t, wl, "a", StateDone)

	lines := strings.Split(strings.TrimRight(readNoteLog(t, store.LogPath("a")), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("the log should carry the agent's output and two notes, got %q", lines)
	}
	if lines[0] != "the agent's output" {
		t.Errorf("the agent's output should stand first, got %q", lines[0])
	}
	if !strings.HasPrefix(lines[1], "spinloop: 2026-12-06T12:00:00Z a: running on n, session ses_") {
		t.Errorf("the launch note should follow the output, got %q", lines[1])
	}
	if lines[2] != "spinloop: 2026-12-06T12:00:00Z a: done" {
		t.Errorf("the end note should follow the launch note, got %q", lines[2])
	}
}

func TestWorkList_AFailedEndIsNotedWithItsWhy(t *testing.T) {
	pinNoteClock(t, "2026-12-06T12:00:00Z")
	topo := Topology{Wake: true, Nodes: []Node{runningNode("n", "org/m", nil)}}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		return newFakeChild(errors.New("the agent ended in error"), nil), nil
	}}
	wl, store, _ := noteWorkList(t, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))

	wl.pass(topo, nil)
	waitState(t, wl, "a", StateFailed)

	want := "spinloop: 2026-12-06T12:00:00Z a: failed: the agent ended in error\n"
	if got := readNoteLog(t, store.LogPath("a")); !strings.HasSuffix(got, want) {
		t.Errorf("the failure should be noted with its why, got %q", got)
	}
}

func TestWorkList_AFailedLaunchIsNotedWithItsCause(t *testing.T) {
	pinNoteClock(t, "2026-12-06T12:00:00Z")
	topo := Topology{Wake: true, Nodes: []Node{runningNode("n", "org/m", nil)}}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		return newFakeChild(nil, nil), nil
	}}
	missing := filepath.Join(t.TempDir(), "missing")
	wl, store, _ := noteWorkList(t, h, rec, itemsFile(itemSpec{id: "a", dir: missing}))

	wl.pass(topo, nil)
	if v := wl.List()[0]; v.State != StateFailed {
		t.Fatalf("the item should be failed, got %+v", v)
	}
	// The note creates the log where the failed launch never wrote one.
	log := readNoteLog(t, store.LogPath("a"))
	if !strings.HasPrefix(log, "spinloop: 2026-12-06T12:00:00Z a: failed to launch: ") {
		t.Errorf("the failed launch should be noted with its cause, got %q", log)
	}
	if !strings.Contains(log, "does not exist") {
		t.Errorf("the cause should name the missing directory, got %q", log)
	}
}

func TestWorkList_AnAbortIsNotedAfterTheAgentsOutput(t *testing.T) {
	pinNoteClock(t, "2026-12-06T12:00:00Z")
	topo := Topology{Wake: true, Nodes: []Node{runningNode("n", "org/m", nil)}}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	factory, _ := holdingFactory()
	rec := &launchRecorder{factory: factory}
	itemDir := t.TempDir()
	wl, store, path := noteWorkList(t, h, rec, itemsFile(itemSpec{id: "a", dir: itemDir}))

	// The agent's own output stands in the log before anything else does.
	if err := os.WriteFile(store.LogPath("a"), []byte("the agent's output\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wl.pass(topo, nil)
	if err := RequestAbort(path, "a"); err != nil {
		t.Fatal(err)
	}
	suppressed := wl.consumeAborts()
	if !suppressed["a"] {
		t.Fatal("the marker should be taken up")
	}

	lines := strings.Split(strings.TrimRight(readNoteLog(t, store.LogPath("a")), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("the log should carry the agent's output and two notes, got %q", lines)
	}
	if lines[0] != "the agent's output" {
		t.Errorf("the agent's output should stand first, got %q", lines[0])
	}
	if lines[2] != "spinloop: 2026-12-06T12:00:00Z a: aborted, back in the backlog" {
		t.Errorf("the abort should follow the agent's final output, got %q", lines[2])
	}
}

func TestWorkList_ARetryIsNoted(t *testing.T) {
	pinNoteClock(t, "2026-12-06T12:00:00Z")
	path := writeItems(t, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))
	store := newMemStore(t)
	store.seedRecord("a", ItemState{State: StateFailed, Why: "the agent ended in error"})
	d := NewDispatcher(&fakeHarness{name: "opencode", bin: "unused"}, "http://gateway:4000", "gw", "the-token", false)
	wl, err := NewWorkList(path, store, d, "http://gateway:4000", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := wl.Retry("a"); err != nil {
		t.Fatal(err)
	}
	want := "spinloop: 2026-12-06T12:00:00Z a: retried, back in the backlog\n"
	if got := readNoteLog(t, store.LogPath("a")); got != want {
		t.Errorf("the retry should be noted, got %q", got)
	}
}

func TestWorkList_AnInterruptIsNoted(t *testing.T) {
	pinNoteClock(t, "2026-12-06T12:00:00Z")
	topo := Topology{Wake: true, Nodes: []Node{runningNode("n", "org/m", nil)}}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	factory, _ := holdingFactory()
	rec := &launchRecorder{factory: factory}
	wl, store, _ := noteWorkList(t, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))

	wl.pass(topo, nil)
	if err := wl.shutdown(); err != nil {
		t.Fatal(err)
	}
	want := "spinloop: 2026-12-06T12:00:00Z a: interrupted, back in the backlog\n"
	if got := readNoteLog(t, store.LogPath("a")); !strings.HasSuffix(got, want) {
		t.Errorf("the clean interrupt should be noted, got %q", got)
	}
	if v := wl.List()[0]; v.State != StateBacklog {
		t.Errorf("the item should be back in the backlog, got %+v", v)
	}
}

func TestWorkList_TheItemCopyStaysInStep(t *testing.T) {
	pinNoteClock(t, "2026-12-06T12:00:00Z")
	topo := Topology{Wake: true, Nodes: []Node{runningNode("n", "org/m", nil)}}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	factory, end := holdingFactory()
	rec := &launchRecorder{factory: factory}
	itemDir := t.TempDir()
	wl, store, _ := noteWorkList(t, h, rec, itemsFile(itemSpec{id: "a", dir: itemDir}))

	wl.pass(topo, nil)
	// The agent ends and its kept output is copied into the item's own
	// directory, the way logCopyChild writes it.
	data, err := os.ReadFile(store.LogPath("a"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ItemLogFile(itemDir), data, 0o600); err != nil {
		t.Fatal(err)
	}
	end(0)
	waitState(t, wl, "a", StateDone)

	// The end note reaches both copies of the log.
	for _, path := range []string{store.LogPath("a"), ItemLogFile(itemDir)} {
		if got := readNoteLog(t, path); !strings.Contains(got, "spinloop: 2026-12-06T12:00:00Z a: done\n") {
			t.Errorf("the copy at %s should carry the end note, got %q", path, got)
		}
	}
}

// --- the restart's recovery ----------------------------------------------------

func TestStore_TheRecoveryIsNotedInTheItemsLog(t *testing.T) {
	pinNoteClock(t, "2026-12-06T12:00:00Z")
	path := writeItems(t, itemsFile(itemSpec{id: "a", dir: "./a"}))
	writeState(t, path, stateFile{Items: map[string]ItemState{
		"a": {State: StateRunning, Node: "n1"},
	}})

	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	want := "spinloop: 2026-12-06T12:00:00Z a: failed: the factory stopped while it was running\n"
	if got := readNoteLog(t, LogPathFor(path, "a")); got != want {
		t.Errorf("the recovery should be noted in the item's log, got %q", got)
	}
}

func TestANoteLandsBesideTheAgentsOwnOutput(t *testing.T) {
	pinNoteClock(t, "2026-12-07T09:50:47Z")
	// The agent writes a line, pauses while the run notes the launch, then
	// writes the rest: a note appended while the agent still holds the log
	// must not land over the agent's next byte. The log is opened append-only
	// for the agent, so both writers append in the order they write — the
	// note stands between the agent's two lines, and nothing is lost.
	dir := t.TempDir()
	logPath := filepath.Join(dir, "a.log")
	bin, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	child, err := startChild(bin,
		[]string{"-c", "printf 'the first line\\n'; sleep 1; printf 'the second line\\n'"},
		dir, logPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(logPath)
		if strings.Contains(string(data), "the first line") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := noteState("a", "running against org/m", logPath); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("the log should carry the agent's two lines and the note, got %q", lines)
	}
	if lines[0] != "the first line" {
		t.Errorf("the agent's first line should stand first, got %q", lines[0])
	}
	if lines[1] != "spinloop: 2026-12-07T09:50:47Z a: running against org/m" {
		t.Errorf("the note should stand between the agent's lines, got %q", lines[1])
	}
	if lines[2] != "the second line" {
		t.Errorf("the agent's second line should follow the note, got %q", lines[2])
	}
}
