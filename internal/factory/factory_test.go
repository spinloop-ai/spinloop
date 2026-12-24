package factory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/spinloop-ai/spinloop/internal/catalog"
	"github.com/spinloop-ai/spinloop/internal/config"
	"github.com/spinloop-ai/spinloop/internal/harness"
	"github.com/spinloop-ai/spinloop/internal/spinloop"
)

// TestMain points spinloop's own config directory — where the dispatcher's
// managed gateway token files live — at a temp dir for the whole package run,
// so no test writes to the host's config.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "spinloop-factory-config")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv(config.DirEnvVar, dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// --- fixtures ---------------------------------------------------------------

// itemSpec is one work item for building a file.
type itemSpec struct {
	id    string
	dir   string
	instr string
	// model is the model the item's agent runs against; empty takes the
	// fixtures' default, so a spec that does not care need not name one.
	model string
	// noModel renders the item with no model line at all: an item left
	// to the run's default.
	noModel bool
	// workflow names a workflow the item runs instead of its own
	// instructions: an item carries exactly one of the two.
	workflow string
	// extra are additional field lines, already indented two spaces.
	extra []string
}

func (s itemSpec) render() string {
	if s.instr == "" && s.workflow == "" {
		s.instr = "do"
	}
	if s.model == "" {
		s.model = "org/m"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "- id: %s\n", s.id)
	if s.workflow != "" {
		fmt.Fprintf(&b, "  workflow: %s\n", s.workflow)
	} else {
		fmt.Fprintf(&b, "  instructions: %s\n", s.instr)
	}
	fmt.Fprintf(&b, "  dir: %s", s.dir)
	if !s.noModel {
		fmt.Fprintf(&b, "\n  model: %s", s.model)
	}
	for _, line := range s.extra {
		b.WriteString("\n" + line)
	}
	b.WriteString("\n")
	return b.String()
}

// itemsFile renders a work items file: a top-level list of items.
func itemsFile(specs ...itemSpec) string {
	var b strings.Builder
	for _, s := range specs {
		b.WriteString(s.render())
	}
	return b.String()
}

// writeItems writes the items file to a fresh directory and returns its path.
func writeItems(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "work.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// readState reads the state beside an items file.
func readState(t *testing.T, itemsPath string) stateFile {
	t.Helper()
	data, err := os.ReadFile(itemsPath + ".state.json")
	if err != nil {
		return stateFile{Items: map[string]ItemState{}}
	}
	var sf stateFile
	if err := json.Unmarshal(data, &sf); err != nil {
		t.Fatalf("the state is not a record: %v", err)
	}
	return sf
}

// fakeHealth is a Health whose answer the test holds: healthy by default,
// failing where the test says so.
type fakeHealth struct {
	mu   sync.Mutex
	fail bool
	err  error
}

func (f *fakeHealth) failWith(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = true
	f.err = err
}

// heal answers again: the outage the test held is over.
func (f *fakeHealth) heal() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = false
}

// syncBuffer is a bytes.Buffer a logger can write to from the run's
// goroutine while the test reads it: a plain buffer races under -race.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func (f *fakeHealth) Healthy(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return f.err
	}
	return nil
}

// interruptDuringCheck is a Health that answers the run's first checks and
// lets every later one run until its context ends, reporting the end as a
// failure: the interrupt lands as a check runs while an item is in flight,
// the way a stop that coincides with a gateway failure looks. The run must
// take it as the clean end the interrupt asks for, not as the gateway stopped
// answering.
type interruptDuringCheck struct {
	mu    sync.Mutex
	calls int
}

func (h *interruptDuringCheck) Healthy(ctx context.Context) error {
	h.mu.Lock()
	h.calls++
	// The startup check and the first pass's check answer, so the item is
	// in flight before the check the interrupt lands in.
	first := h.calls <= 2
	h.mu.Unlock()
	if first {
		return nil
	}
	<-ctx.Done()
	return ctx.Err()
}

// appliedRecord is one apply the fake harness was asked to make.
type appliedRecord struct {
	sel        spinloop.Selection
	setDefault bool
	keyEnv     string // what the resolve answered for the plumbing's key variable
}

// fakeHarness is a harness that records its applies and launches nothing:
// Name and Command are what the dispatcher asks, everything else stands in.
type fakeHarness struct {
	mu      sync.Mutex
	name    string
	bin     string
	applied []appliedRecord
}

func (h *fakeHarness) Name() string                { return h.name }
func (h *fakeHarness) Command() string             { return h.bin }
func (h *fakeHarness) ConfigPath() (string, error) { return "fake-config", nil }

func (h *fakeHarness) Apply(p *catalog.Provider, sel spinloop.Selection, contextWindow, outputTokens int, setDefaultModel bool, resolve func(string) string) (harness.Summary, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.applied = append(h.applied, appliedRecord{sel: sel, setDefault: setDefaultModel, keyEnv: resolve(p.APIKeyEnv)})
	return harness.Summary{}, nil
}

func (h *fakeHarness) Remove(providerID string, modelKeys []string) (int, error) {
	return 0, nil
}

func (h *fakeHarness) State() (map[string]harness.ProviderState, string, error) {
	return nil, "", nil
}

func (h *fakeHarness) applyCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.applied)
}

// fakeChild is a launched agent the test controls: Wait blocks on its
// release, Stop and Kill record themselves and end the wait.
type fakeChild struct {
	mu      sync.Mutex
	err     error
	release chan struct{}
	stopped bool
	killed  bool
}

func newFakeChild(err error, release chan struct{}) *fakeChild {
	return &fakeChild{err: err, release: release}
}

func (c *fakeChild) Wait() error {
	if c.release != nil {
		<-c.release
	}
	return c.err
}

func (c *fakeChild) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.stopped {
		c.stopped = true
		if c.release != nil {
			close(c.release)
		}
	}
}

func (c *fakeChild) Kill() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.killed {
		c.killed = true
		if c.release != nil {
			close(c.release)
		}
	}
}

func (c *fakeChild) wasStopped() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stopped
}

// launchRecorder is the start seam the loop tests use: it records every
// launch and its in-flight count, and hands back the child the factory makes.
type launchRecorder struct {
	mu       sync.Mutex
	launched []launch
	inFlight int
	max      int
	factory  func(bin string, args []string, dir, logPath string, env []string) (Child, error)
}

func (r *launchRecorder) start(bin string, args []string, dir, logPath string, env []string) (Child, error) {
	child, err := r.factory(bin, args, dir, logPath, env)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.launched = append(r.launched, launch{bin: bin, dir: dir, args: args})
	r.inFlight++
	if r.inFlight > r.max {
		r.max = r.inFlight
	}
	r.mu.Unlock()
	go func() {
		child.Wait()
		r.mu.Lock()
		r.inFlight--
		r.mu.Unlock()
	}()
	return child, nil
}

// launch is one launch's identity, as recorded.
type launch struct {
	bin  string
	dir  string
	args []string
}

func (r *launchRecorder) launchCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.launched)
}

func (r *launchRecorder) launchArgs() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([][]string, len(r.launched))
	for i, l := range r.launched {
		out[i] = l.args
	}
	return out
}

func (r *launchRecorder) inFlightCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inFlight
}

func (r *launchRecorder) maxInFlight() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.max
}

// holdingFactory returns a start seam whose children each hold on their own
// release — so ending one ends exactly one — and a function that ends the
// child the factory made nth.
func holdingFactory() (
	func(bin string, args []string, dir, logPath string, env []string) (Child, error),
	func(n int),
) {
	var mu sync.Mutex
	var holds []chan struct{}
	factory := func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		release := make(chan struct{})
		mu.Lock()
		holds = append(holds, release)
		mu.Unlock()
		return newFakeChild(nil, release), nil
	}
	end := func(n int) {
		mu.Lock()
		defer mu.Unlock()
		close(holds[n])
	}
	return factory, end
}

// --- 3.1: the work items file ------------------------------------------------

func TestParseItems_MinimalItem(t *testing.T) {
	items, err := ParseItems([]byte(itemsFile(itemSpec{id: "a", instr: "do a", dir: "./a"})))
	if err != nil {
		t.Fatalf("a minimal item should parse: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("one item should parse, got %d", len(items))
	}
	it := items[0]
	if it.ID != "a" || it.Instructions != "do a" || it.Dir != "./a" || it.Model != "org/m" {
		t.Errorf("the item's fields should be the file's, got %+v", it)
	}
	if len(it.Tags) != 0 || it.Priority != 0 {
		t.Errorf("a minimal item carries no tags, at the lowest priority, got %+v", it)
	}
}

// The file no longer demands a model: it is the run's to resolve, from
// factory.yaml where the item stays silent (see the model tests).
func TestParseItems_ModelIsTheRunsToResolve(t *testing.T) {
	items, err := ParseItems([]byte("- id: a\n  instructions: do a\n  dir: ./a\n"))
	if err != nil {
		t.Fatalf("an item with no model parses; the run resolves it: %v", err)
	}
	if items[0].Model != "" {
		t.Errorf("the file's silence stays silent in the parse, got %q", items[0].Model)
	}
}

func TestParseItems_DuplicateIDFailsNamingTheID(t *testing.T) {
	_, err := ParseItems([]byte(itemsFile(
		itemSpec{id: "a", instr: "one", dir: "./a"},
		itemSpec{id: "a", instr: "two", dir: "./b"},
	)))
	if err == nil {
		t.Fatal("a duplicate id should be refused")
	}
	if !strings.Contains(err.Error(), `id "a"`) {
		t.Errorf("the refusal should name the duplicated id, got %v", err)
	}
}

func TestParseItems_MissingFieldsNameTheItem(t *testing.T) {
	_, err := ParseItems([]byte("- id: a\n  dir: ./a\n"))
	if err == nil || !strings.Contains(err.Error(), `item "a"`) || !strings.Contains(err.Error(), "instructions") {
		t.Errorf("a missing instructions should fail naming the item, got %v", err)
	}
	_, err = ParseItems([]byte("- id: a\n  instructions: do a\n"))
	if err == nil || !strings.Contains(err.Error(), `item "a"`) || !strings.Contains(err.Error(), "working directory") {
		t.Errorf("a missing working directory should fail naming the item, got %v", err)
	}
}

func TestParseItems_UnsafeIDFails(t *testing.T) {
	for _, id := range []string{"..", "../escape", "nested/item", `nested\\item`} {
		_, err := ParseItems([]byte(itemsFile(itemSpec{id: id, instr: "do", dir: "./a"})))
		if err == nil || !strings.Contains(err.Error(), "unsafe id") {
			t.Errorf("unsafe id %q was not refused: %v", id, err)
		}
	}
}

func TestParseItems_UnparseableFileFails(t *testing.T) {
	if _, err := ParseItems([]byte("not: [a list\n")); err == nil {
		t.Error("a file that is not a list of items should fail")
	}
	if _, err := LoadItems("/nonexistent/work.yaml"); err == nil {
		t.Error("an unreadable file should fail")
	}
}

func TestParseItems_Tags(t *testing.T) {
	items, err := ParseItems([]byte(itemsFile(itemSpec{
		id: "a", dir: "./a",
		extra: []string{"  tags:", "    - gpu=a100", "    - os=linux"},
	})))
	if err != nil {
		t.Fatalf("tagged items should parse: %v", err)
	}
	if len(items[0].Tags) != 2 || items[0].Tags[0] != "gpu=a100" || items[0].Tags[1] != "os=linux" {
		t.Errorf("the tags should ride on the item, got %v", items[0].Tags)
	}
	_, err = ParseItems([]byte(itemsFile(itemSpec{
		id: "a", dir: "./a", extra: []string{"  tags:", "    - notatag"},
	})))
	if err == nil || !strings.Contains(err.Error(), `item "a"`) || !strings.Contains(err.Error(), `notatag`) {
		t.Errorf("a malformed tag should fail naming the item and the tag, got %v", err)
	}
	_, err = ParseItems([]byte(itemsFile(itemSpec{
		id: "a", dir: "./a", extra: []string{"  tags:", "    - gpu=a100", "    - gpu=h100"},
	})))
	if err == nil || !strings.Contains(err.Error(), `item "a"`) {
		t.Errorf("a repeated tag key should fail naming the item, got %v", err)
	}
}

func TestLoadItems_PriorityAndFileOrder(t *testing.T) {
	items, err := LoadItems(writeItems(t, itemsFile(
		itemSpec{id: "low", dir: "./low"},
		itemSpec{id: "high", dir: "./high", extra: []string{"  priority: 10"}},
		itemSpec{id: "mid", dir: "./mid", extra: []string{"  priority: 1"}},
	)))
	if err != nil {
		t.Fatal(err)
	}
	if items[0].Priority != 0 || items[1].Priority != 10 || items[2].Priority != 1 {
		t.Errorf("the priorities should be the file's, got %+v", items)
	}
	sorted := sortedForAdmission(items)
	want := []string{"high", "mid", "low"}
	for i, id := range want {
		if sorted[i].ID != id {
			t.Fatalf("admission order should be priority then file order, got %v", sorted)
		}
	}
}

func TestLoadItems_ZeroPriorityIsStated(t *testing.T) {
	items, err := LoadItems(writeItems(t, itemsFile(itemSpec{
		id: "a", dir: "./a", extra: []string{"  priority: 0"},
	})))
	if err != nil {
		t.Fatal(err)
	}
	if items[0].Priority != 0 {
		t.Errorf("a stated zero is the lowest rank, got %d", items[0].Priority)
	}
}

// --- 3.2: admission -----------------------------------------------------------

func total(n int) *int { return &n }

func TestAdmits_TotalBoundsTheInFlight(t *testing.T) {
	c := &Concurrency{Total: total(3)}
	three := []Item{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	if Admits(c, three, Item{ID: "d"}) {
		t.Error("at the total, no further item is admitted, whatever its tags")
	}
	if !Admits(c, three[:2], Item{ID: "d"}) {
		t.Error("below the total, an item is admitted")
	}
}

func TestAdmits_TagLimitBoundsItsOwnItems(t *testing.T) {
	c := &Concurrency{
		Total: total(10),
		Tags:  map[string]int{"gpu=a100": 2},
	}
	carrying := []Item{
		{ID: "a", Tags: []string{"gpu=a100"}},
		{ID: "b", Tags: []string{"gpu=a100"}},
	}
	if Admits(c, carrying, Item{ID: "c", Tags: []string{"gpu=a100"}}) {
		t.Error("at its tag limit, a further item carrying the tag waits")
	}
	if !Admits(c, carrying, Item{ID: "d", Tags: []string{"cpu=big"}}) {
		t.Error("an item carrying no such tag may still be admitted")
	}
	if !Admits(c, carrying, Item{ID: "e"}) {
		t.Error("an untagged item counts against no tag limit")
	}
}

func TestAdmits_AnItemCountsAgainstEveryTagItCarries(t *testing.T) {
	c := &Concurrency{Tags: map[string]int{"gpu=a100": 1, "os=linux": 1}}
	inflight := []Item{{ID: "a", Tags: []string{"gpu=a100", "os=linux"}}}
	if Admits(c, inflight, Item{ID: "b", Tags: []string{"os=linux"}}) {
		t.Error("an in-flight item counts against every tag it carries")
	}
}

func TestAdmits_NoLimitsNoBounding(t *testing.T) {
	many := make([]Item, 50)
	for i := range many {
		many[i] = Item{ID: fmt.Sprintf("a%d", i)}
	}
	if !Admits(nil, many, Item{ID: "next"}) {
		t.Error("where the run declares no limits, every item is admitted")
	}
}

// --- 3.3: state beside the items file ---------------------------------------

func writeState(t *testing.T, itemsPath string, sf stateFile) {
	t.Helper()
	data, err := json.Marshal(sf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(itemsPath+".state.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestStore_RestartRecordsARunningItemFailed(t *testing.T) {
	path := writeItems(t, itemsFile(itemSpec{id: "a", dir: "./a"}))
	writeState(t, path, stateFile{Items: map[string]ItemState{
		"a":  {State: StateRunning},
		"ok": {State: StateDone},
		"no": {State: StateFailed, Why: "the agent ended in error"},
	}})

	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sf := readState(t, path)
	if sf.Items["a"].State != StateFailed {
		t.Errorf("an item left running is recorded failed, got %+v", sf.Items["a"])
	}
	if !strings.Contains(sf.Items["a"].Why, "stopped while it was running") {
		t.Errorf("the record should name the interruption, got %q", sf.Items["a"].Why)
	}
	if sf.Items["ok"].State != StateDone || sf.Items["no"].State != StateFailed {
		t.Errorf("a recorded end stands across a restart, got %+v", sf.Items)
	}
}

func TestStore_ASecondFactoryForTheSameFileIsRefused(t *testing.T) {
	path := writeItems(t, itemsFile(itemSpec{id: "a", dir: "./a"}))
	first, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if _, err := OpenStore(path); err == nil {
		t.Fatal("a second factory for the same items file should be refused")
	} else if !strings.Contains(err.Error(), fmt.Sprintf("pid %d", os.Getpid())) {
		t.Errorf("the refusal should name the first, got %v", err)
	}
}

func TestStore_AStaleLockIsTakenOver(t *testing.T) {
	// A process that has already exited, so its lock is stale.
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	dead := cmd.Process.Pid
	cmd.Wait()

	path := writeItems(t, itemsFile(itemSpec{id: "a", dir: "./a"}))
	if err := os.WriteFile(path+".lock", []byte(fmt.Sprintf("%d", dead)), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(path)
	if err != nil {
		t.Fatalf("a lock whose process is gone is taken over, not fatal: %v", err)
	}
	store.Close()
	if _, err := os.Stat(path + ".lock"); !os.IsNotExist(err) {
		t.Error("a closed store leaves no lock")
	}
}

// --- 3.4: dispatch ------------------------------------------------------------

// stubAgent is the stub harness executable: it records where it was told to
// work, what it was told, and what it was given, then says its piece.
func stubAgent(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "agent")
	script := `#!/bin/sh
{
  # pwd honours the PWD variable, so take the physical directory for the
  # record's working directory and the variable's own value separately.
  echo "cwd:$(pwd -P)"
  echo "pwd:$(printenv PWD)"
  for a in "$@"; do echo "arg:$a"; done
  echo "key:$OPENAI_API_KEY"
} > "$RECORD_FILE"
echo "the agent's output"
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func readRecord(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the stub wrote no record: %v", err)
	}
	return string(data)
}

func TestDispatch_RunsTheAgentOneShotInTheItemsWorkspaceDirectory(t *testing.T) {
	work := t.TempDir()
	record := filepath.Join(work, "record")
	t.Setenv("RECORD_FILE", record)
	t.Setenv("OPENAI_API_KEY", "")
	bin := stubAgent(t)

	h := &fakeHarness{name: "opencode", bin: bin}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	child, _, err := d.Launch(
		Item{ID: "a", Instructions: "fix the parser", Dir: work, Model: "org/model"},
		filepath.Join(work, "a.log"),
	)
	if err != nil {
		t.Fatalf("the launch should succeed: %v", err)
	}
	if err := child.Wait(); err != nil {
		t.Fatalf("the agent should end cleanly: %v", err)
	}

	// The kernel resolves the item's workspace directory for the child, so
	// the reported working directory is the resolved one.
	workspace := ItemWorkspaceDir(work)
	canonical := workspace
	if resolved, err := filepath.EvalSymlinks(workspace); err == nil {
		canonical = resolved
	}
	rec := readRecord(t, record)
	for _, want := range []string{
		"cwd:" + canonical,
		"arg:run",
		"arg:-m",
		"arg:gateway-gw/org/model",
		"arg:--auto",
		"arg:fix the parser",
		"key:the-token",
	} {
		if !strings.Contains(rec, want) {
			t.Errorf("the agent should have been given %q, record:\n%s", want, rec)
		}
	}
	log, err := os.ReadFile(filepath.Join(work, "a.log"))
	if err != nil || !strings.Contains(string(log), "the agent's output") {
		t.Errorf("the agent's output should be kept per item beside the items file, got %q", log)
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.applied) != 1 {
		t.Fatalf("one apply per launch, got %d", len(h.applied))
	}
	ap := h.applied[0]
	if ap.sel.Provider != "gateway-gw" {
		t.Errorf("the provider block is keyed by the gateway, got %q", ap.sel.Provider)
	}
	if ap.sel.DisplayName != "Gateway (gw)" {
		t.Errorf("the provider block is named for the gateway, got %q", ap.sel.DisplayName)
	}
	if ap.sel.APIKeyFile == "" {
		t.Error("the selection should carry the managed token file's path")
	} else {
		data, err := os.ReadFile(ap.sel.APIKeyFile)
		if err != nil {
			t.Errorf("the token file should be on disk: %v", err)
		} else if string(data) != "the-token" {
			t.Errorf("the token file holds %q, want the gateway's token", data)
		}
	}
	if ap.sel.Model != "org/model" || ap.sel.BaseURL != "http://gateway:4000/v1" {
		t.Errorf("the selection names the item's model and the gateway's OpenAI-compatible address, got %+v", ap.sel)
	}
	if ap.setDefault {
		t.Error("a dispatch does not make its model the harness's default")
	}
	if ap.keyEnv != "the-token" {
		t.Errorf("the config's key variable resolves to the gateway's token, got %q", ap.keyEnv)
	}
}

func TestDispatch_TheKeptLogIsAlsoCopiedToTheItemsOwnDirectory(t *testing.T) {
	work := t.TempDir()
	t.Setenv("OPENAI_API_KEY", "")
	bin := stubAgent(t)

	h := &fakeHarness{name: "opencode", bin: bin}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	logPath := filepath.Join(work, "a.log")
	child, _, err := d.Launch(
		Item{ID: "a", Instructions: "fix the parser", Dir: work, Model: "org/model"},
		logPath,
	)
	if err != nil {
		t.Fatalf("the launch should succeed: %v", err)
	}
	if err := child.Wait(); err != nil {
		t.Fatalf("the agent should end cleanly: %v", err)
	}

	canonical, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	copied, err := os.ReadFile(ItemLogFile(work))
	if err != nil {
		t.Fatalf("the item's own directory should carry a copy of the log: %v", err)
	}
	if string(copied) != string(canonical) {
		t.Errorf("the item directory's copy should match the canonical log, got %q, want %q", copied, canonical)
	}
}

func TestDispatch_ABaseDirResolvesTheItemsRelativeDirectory(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "parser"), 0o755); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	record := filepath.Join(work, "record")
	t.Setenv("RECORD_FILE", record)
	t.Setenv("OPENAI_API_KEY", "")
	bin := stubAgent(t)

	h := &fakeHarness{name: "opencode", bin: bin}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false).WithBaseDir(base)
	child, _, err := d.Launch(
		Item{ID: "a", Instructions: "fix the parser", Dir: "parser", Model: "org/model"},
		filepath.Join(work, "a.log"),
	)
	if err != nil {
		t.Fatalf("the launch should succeed: %v", err)
	}
	if err := child.Wait(); err != nil {
		t.Fatalf("the agent should end cleanly: %v", err)
	}

	workspace := ItemWorkspaceDir(filepath.Join(base, "parser"))
	canonical := workspace
	if resolved, err := filepath.EvalSymlinks(workspace); err == nil {
		canonical = resolved
	}
	rec := readRecord(t, record)
	if !strings.Contains(rec, "cwd:"+canonical) {
		t.Errorf("a relative item dir should resolve against baseDir, record:\n%s", rec)
	}
}

func TestDispatch_ABaseDirLeavesAnAbsoluteItemDirUnaffected(t *testing.T) {
	base := t.TempDir()
	work := t.TempDir()
	record := filepath.Join(work, "record")
	t.Setenv("RECORD_FILE", record)
	t.Setenv("OPENAI_API_KEY", "")
	bin := stubAgent(t)

	h := &fakeHarness{name: "opencode", bin: bin}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false).WithBaseDir(base)
	child, _, err := d.Launch(
		Item{ID: "a", Instructions: "fix the parser", Dir: work, Model: "org/model"},
		filepath.Join(work, "a.log"),
	)
	if err != nil {
		t.Fatalf("the launch should succeed: %v", err)
	}
	if err := child.Wait(); err != nil {
		t.Fatalf("the agent should end cleanly: %v", err)
	}

	workspace := ItemWorkspaceDir(work)
	canonical := workspace
	if resolved, err := filepath.EvalSymlinks(workspace); err == nil {
		canonical = resolved
	}
	rec := readRecord(t, record)
	if !strings.Contains(rec, "cwd:"+canonical) {
		t.Errorf("an absolute item dir should ignore baseDir, record:\n%s", rec)
	}
}

func TestDispatch_TheChildsPWDVariableCarriesTheItemsWorkspaceDirectory(t *testing.T) {
	work := t.TempDir()
	itemDir := filepath.Join(work, "item")
	if err := os.MkdirAll(itemDir, 0o755); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(work, "record")
	t.Setenv("RECORD_FILE", record)
	t.Setenv("OPENAI_API_KEY", "")
	// The variable the factory's own environment carries points at a
	// different directory: a launch that merely inherited the environment
	// would hand the agent that directory instead of the item's.
	t.Setenv("PWD", work)
	bin := stubAgent(t)

	h := &fakeHarness{name: "opencode", bin: bin}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	child, _, err := d.Launch(
		Item{ID: "a", Instructions: "fix the parser", Dir: itemDir, Model: "org/model"},
		filepath.Join(work, "a.log"),
	)
	if err != nil {
		t.Fatalf("the launch should succeed: %v", err)
	}
	if err := child.Wait(); err != nil {
		t.Fatalf("the agent should end cleanly: %v", err)
	}

	// The variable carries the directory resolved the way filepath.Abs
	// gives it — the symlinked form, not the kernel's resolved cwd.
	rec := readRecord(t, record)
	if !strings.Contains(rec, "pwd:"+ItemWorkspaceDir(itemDir)) {
		t.Errorf("the child's PWD variable should carry the item's workspace directory, record:\n%s", rec)
	}
}

func TestDispatch_MissingDirectoryFailsNamingTheItem(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: stubAgent(t)}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	_, _, err := d.Launch(
		Item{ID: "ghost", Instructions: "do", Dir: "/nonexistent/dir", Model: "org/m"},
		filepath.Join(t.TempDir(), "ghost.log"),
	)
	if err == nil {
		t.Fatal("a missing directory should fail the launch")
	}
	if !strings.Contains(err.Error(), `item "ghost"`) || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("the failure should name the item, got %v", err)
	}
	if h.applyCount() != 0 {
		t.Error("a failed launch applies nothing")
	}
}

func TestDispatch_AMissingDirectoryIsCreatedWhereTheCommandSaysTo(t *testing.T) {
	work := t.TempDir()
	missing := filepath.Join(work, "new", "dir")
	record := filepath.Join(work, "record")
	t.Setenv("RECORD_FILE", record)
	t.Setenv("OPENAI_API_KEY", "")
	bin := stubAgent(t)

	h := &fakeHarness{name: "opencode", bin: bin}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", true)
	child, _, err := d.Launch(
		Item{ID: "a", Instructions: "do", Dir: missing, Model: "org/m"},
		filepath.Join(work, "a.log"),
	)
	if err != nil {
		t.Fatalf("the launch should create the missing directory: %v", err)
	}
	if err := child.Wait(); err != nil {
		t.Fatalf("the agent should end cleanly: %v", err)
	}
	if fi, err := os.Stat(missing); err != nil || !fi.IsDir() {
		t.Fatalf("the directory should have been created: %v", err)
	}
	rec := readRecord(t, record)
	workspace := ItemWorkspaceDir(missing)
	canonical := workspace
	if resolved, err := filepath.EvalSymlinks(workspace); err == nil {
		canonical = resolved
	}
	if !strings.Contains(rec, "cwd:"+canonical) {
		t.Errorf("the agent should have worked in the created directory's workspace, record:\n%s", rec)
	}
}

func TestDispatch_ADirectoryItCannotCreateFailsNamingTheItem(t *testing.T) {
	work := t.TempDir()
	takeThePath := filepath.Join(work, "blocked")
	if err := os.WriteFile(takeThePath, []byte("a file"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := stubAgent(t)

	h := &fakeHarness{name: "opencode", bin: bin}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", true)
	_, _, err := d.Launch(
		Item{ID: "a", Instructions: "do", Dir: filepath.Join(takeThePath, "dir"), Model: "org/m"},
		filepath.Join(work, "a.log"),
	)
	if err == nil {
		t.Fatal("a directory it cannot create should fail the launch")
	}
	if !strings.Contains(err.Error(), `item "a"`) || !strings.Contains(err.Error(), "creating it") {
		t.Errorf("the failure should name the item and the cause, got %v", err)
	}
}

func TestDispatch_AHarnessWithoutASingleTaskFormFailsNamingIt(t *testing.T) {
	h := &fakeHarness{name: "lucinate", bin: stubAgent(t)}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	_, _, err := d.Launch(
		Item{ID: "a", Instructions: "do", Dir: t.TempDir(), Model: "org/m"},
		filepath.Join(t.TempDir(), "a.log"),
	)
	if err == nil {
		t.Fatal("a harness without a single-task form should fail the launch")
	}
	if !strings.Contains(err.Error(), `lucinate`) {
		t.Errorf("the failure should name the harness, got %v", err)
	}
}

func TestDispatch_AnItemWithNoModelFailsNamingIt(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: stubAgent(t)}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	_, _, err := d.Launch(
		Item{ID: "a", Instructions: "do", Dir: t.TempDir()},
		filepath.Join(t.TempDir(), "a.log"),
	)
	if err == nil || !strings.Contains(err.Error(), `item "a"`) {
		t.Errorf("an item with no model to run against should fail naming it, got %v", err)
	}
}

// argsSeam is the start seam that records the args a launch runs with: what
// the dispatch asked the harness for, in order.
type argsSeam struct {
	mu   sync.Mutex
	args []string
}

func (s *argsSeam) start(bin string, args []string, dir, logPath string, env []string) (Child, error) {
	s.mu.Lock()
	s.args = args
	s.mu.Unlock()
	return newFakeChild(nil, nil), nil
}

func (s *argsSeam) joined() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.args, " ")
}

func TestDispatch_OpencodeRunsUnderTheSessionTheRunMints(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	seam := &argsSeam{}
	d.start = seam.start

	_, sessionID, err := d.Launch(
		Item{ID: "a", Instructions: "do a", Dir: t.TempDir(), Model: "org/m"},
		filepath.Join(t.TempDir(), "a.log"),
	)
	if err != nil {
		t.Fatalf("the launch should succeed: %v", err)
	}
	if !strings.HasPrefix(sessionID, "ses_") {
		t.Errorf("the launch should run under a ses_ session, got %q", sessionID)
	}
	if joined := seam.joined(); !strings.Contains(joined, "--session "+sessionID) {
		t.Errorf("the launch should carry --session %q, got:\n%s", sessionID, joined)
	}
}

func TestDispatch_PiLaunchesCarryNoSession(t *testing.T) {
	h := &fakeHarness{name: "pi", bin: "unused"}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	seam := &argsSeam{}
	d.start = seam.start

	_, sessionID, err := d.Launch(
		Item{ID: "a", Instructions: "do a", Dir: t.TempDir(), Model: "org/m"},
		filepath.Join(t.TempDir(), "a.log"),
	)
	if err != nil {
		t.Fatalf("the launch should succeed: %v", err)
	}
	if sessionID != "" {
		t.Errorf("Pi's form takes no session, got %q", sessionID)
	}
	if joined := seam.joined(); strings.Contains(joined, "--session") {
		t.Errorf("Pi's launch should carry no session, got:\n%s", joined)
	}
}

func TestDispatch_StrandsRunsUnderTheSessionTheRunMints(t *testing.T) {
	t.Setenv("SPINLOOP_CONFIG_DIR", t.TempDir())
	h := &fakeHarness{name: "strands", bin: "unused"}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	seam := &argsSeam{}
	d.start = seam.start

	_, sessionID, err := d.Launch(
		Item{ID: "a", Instructions: "do a", Dir: t.TempDir(), Model: "org/m"},
		filepath.Join(t.TempDir(), "a.log"),
	)
	if err != nil {
		t.Fatalf("the launch should succeed: %v", err)
	}
	if !strings.HasPrefix(sessionID, "ses_") {
		t.Errorf("the launch should run under a ses_ session, got %q", sessionID)
	}
	if joined := seam.joined(); !strings.Contains(joined, "--session-id "+sessionID) {
		t.Errorf("the launch should carry --session-id %q, got:\n%s", sessionID, joined)
	}
}

func TestDispatch_EachLaunchRunsAsItsOwnSession(t *testing.T) {
	h := &fakeHarness{name: "opencode", bin: "unused"}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	d.start = (&argsSeam{}).start

	item := Item{ID: "a", Instructions: "do a", Dir: t.TempDir(), Model: "org/m"}
	logPath := filepath.Join(t.TempDir(), "a.log")
	_, first, err := d.Launch(item, logPath)
	if err != nil {
		t.Fatalf("the first launch should succeed: %v", err)
	}
	_, second, err := d.Launch(item, logPath)
	if err != nil {
		t.Fatalf("the second launch should succeed: %v", err)
	}
	if first == "" || second == "" {
		t.Errorf("every opencode launch runs under a session, got %q and %q", first, second)
	}
	if first == second {
		t.Errorf("a retry should run as a new session, both launches ran as %q", first)
	}
}

// --- 3.5: the loop ------------------------------------------------------------

// loopRun runs the loop in a goroutine and polls the state until cond holds
// or the deadline passes, then cancels and reports the loop's own error.
func loopRun(t *testing.T, cfg Config, cond func(stateFile) bool) error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond(readState(t, cfg.ItemsPath)) {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("the loop ended before the condition: %v", err)
		default:
		}
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	return <-done
}

// testConfig builds a loop config over the fixtures, with the items file at
// path. The returned config's ItemsPath is the file's path.
func testConfig(t *testing.T, health Health, h *fakeHarness, rec *launchRecorder, content string) (Config, string) {
	t.Helper()
	path := writeItems(t, content)
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	d.start = rec.start
	return Config{
		Gateway:    "http://gateway:4000",
		ItemsPath:  path,
		Health:     health,
		Dispatcher: d,
		Tick:       2 * time.Millisecond,
	}, path
}

func TestLoop_ItemsFlowBacklogRunningDone(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		return newFakeChild(nil, nil), nil
	}}
	cfg, _ := testConfig(t, health, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))

	err := loopRun(t, cfg, func(sf stateFile) bool {
		return sf.Items["a"].State == StateDone
	})
	if err != nil {
		t.Fatalf("the loop should end on the cancel, not an error: %v", err)
	}
	sf := readState(t, cfg.ItemsPath)
	if sf.Items["a"].State != StateDone {
		t.Errorf("the item should be recorded done, got %+v", sf.Items["a"])
	}
	if rec.launchCount() != 1 {
		t.Errorf("one item, one launch, got %d", rec.launchCount())
	}
}

func TestLoop_TheTotalHoldsTheLine(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	factory, end := holdingFactory()
	rec := &launchRecorder{factory: factory}
	var specs []itemSpec
	for i := 0; i < 5; i++ {
		specs = append(specs, itemSpec{id: fmt.Sprintf("a%d", i), dir: t.TempDir()})
	}
	cfg, _ := testConfig(t, health, h, rec, itemsFile(specs...))
	cfg.Concurrency = &Concurrency{Total: total(2)}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()

	// Wait until the total is in flight — and, within a few passes, no more.
	deadline := time.Now().Add(10 * time.Second)
	for rec.launchCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // a few passes at the 2ms tick
	if got := rec.launchCount(); got != 2 {
		t.Fatalf("at the total of two, no further item is admitted, got %d launches", got)
	}
	if got := rec.maxInFlight(); got > 2 {
		t.Fatalf("in-flight never exceeds the total, got %d", got)
	}

	// End the first agent: exactly one more launch, and no further.
	end(0)
	deadline = time.Now().Add(10 * time.Second)
	for rec.launchCount() < 3 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if got := rec.launchCount(); got != 3 {
		t.Fatalf("a finished item frees its slot, got %d launches", got)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("the loop should end on the cancel: %v", err)
	}
}

func TestLoop_ATagLimitHoldsItsOwnItems(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	factory, _ := holdingFactory()
	rec := &launchRecorder{factory: factory}
	items := itemsFile(
		itemSpec{id: "g1", dir: t.TempDir(), extra: []string{"  tags:", "    - gpu=a100"}},
		itemSpec{id: "g2", dir: t.TempDir(), extra: []string{"  tags:", "    - gpu=a100"}},
		itemSpec{id: "c1", dir: t.TempDir()},
	)
	cfg, _ := testConfig(t, health, h, rec, items)
	cfg.Concurrency = &Concurrency{Tags: map[string]int{"gpu=a100": 1}}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()

	// The tagged items hold their limit; the untagged one takes the rest.
	deadline := time.Now().Add(10 * time.Second)
	for rec.launchCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if got := rec.launchCount(); got != 2 {
		t.Fatalf("the tag limit bounds its own items, the untagged is admitted, got %d launches", got)
	}
	sf := readState(t, cfg.ItemsPath)
	if sf.Items["g1"].State != StateRunning || sf.Items["c1"].State != StateRunning {
		t.Errorf("the first tagged and the untagged are in flight, got %+v", sf.Items)
	}
	if sf.Items["g2"].State != "" {
		t.Errorf("the second tagged item waits, got %+v", sf.Items["g2"])
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("the loop should end on the cancel: %v", err)
	}
}

func TestLoop_AdmitsByPriorityFirst(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	factory, _ := holdingFactory()
	rec := &launchRecorder{factory: factory}
	items := itemsFile(
		itemSpec{id: "low", instr: "low work", dir: t.TempDir()},
		itemSpec{id: "high", instr: "high work", dir: t.TempDir(), extra: []string{"  priority: 10"}},
	)
	cfg, _ := testConfig(t, health, h, rec, items)
	cfg.Concurrency = &Concurrency{Total: total(1)}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()
	deadline := time.Now().Add(10 * time.Second)
	for rec.launchCount() < 1 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	args := rec.launchArgs()
	if len(args) != 1 || len(args[0]) == 0 || args[0][len(args[0])-1] != "high work" {
		t.Fatalf("at a total of one, the higher priority goes first, got %v", args)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("the loop should end on the cancel: %v", err)
	}
}

func TestLoop_NoLimitsAdmitsWithoutABound(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	factory, _ := holdingFactory()
	rec := &launchRecorder{factory: factory}
	var specs []itemSpec
	for i := 0; i < 4; i++ {
		specs = append(specs, itemSpec{id: fmt.Sprintf("a%d", i), dir: t.TempDir()})
	}
	cfg, _ := testConfig(t, health, h, rec, itemsFile(specs...))

	// No limits declared: every item is admitted, whatever its tags — the
	// gateway routes by the model the item names, so there is nothing for
	// the run to hold an item back for.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()
	deadline := time.Now().Add(10 * time.Second)
	for rec.launchCount() < 4 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if got := rec.launchCount(); got != 4 {
		t.Fatalf("without a declared limit the whole backlog is admitted, got %d launches", got)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("the loop should end on the cancel: %v", err)
	}
}

func TestLoop_AGatewaySilentAtStartupWarnsAndWaits(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		return newFakeChild(nil, nil), nil
	}}
	cfg, _ := testConfig(t, health, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))
	var logs syncBuffer
	cfg.Log = slog.New(slog.NewTextHandler(&logs, nil))

	health.failWith(errors.New("connection refused"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()

	// The run waits out the silence: no launch, no exit, and a warning
	// naming the gateway and the check's error.
	time.Sleep(30 * time.Millisecond) // several passes at the 2ms tick
	select {
	case err := <-done:
		t.Fatalf("a gateway silent at startup should not end the run, got %v", err)
	default:
	}
	if rec.launchCount() != 0 {
		t.Errorf("no item is launched into a gateway that does not answer, got %d", rec.launchCount())
	}
	if !strings.Contains(logs.String(), "gateway stopped answering") || !strings.Contains(logs.String(), "http://gateway:4000") {
		t.Errorf("the warning names the gateway and the outage, got %q", logs.String())
	}

	// The gateway answers: the backlog is worked by itself.
	health.heal()
	deadline := time.Now().Add(10 * time.Second)
	for rec.launchCount() < 1 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if rec.launchCount() != 1 {
		t.Fatalf("the recovered run admits the backlog by itself, got %d launches", rec.launchCount())
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("the run ends on the cancel without an error: %v", err)
	}
}

func TestLoop_AMidRunGatewayFailurePausesAndRecovers(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	var mu sync.Mutex
	var releases []chan struct{}
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		release := make(chan struct{})
		mu.Lock()
		releases = append(releases, release)
		mu.Unlock()
		return newFakeChild(nil, release), nil
	}}
	cfg, path := testConfig(t, health, h, rec, itemsFile(
		itemSpec{id: "a", dir: t.TempDir()},
		itemSpec{id: "b", dir: t.TempDir()},
	))
	cfg.Concurrency = &Concurrency{Total: total(1)}
	var logs syncBuffer
	cfg.Log = slog.New(slog.NewTextHandler(&logs, nil))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()

	deadline := time.Now().Add(10 * time.Second)
	for rec.launchCount() < 1 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if err := waitForState(t, path, "a", StateRunning); err != nil {
		t.Fatal(err)
	}

	// The gateway stops answering: the run pauses, and says so.
	health.failWith(errors.New("connection refused"))
	deadline = time.Now().Add(10 * time.Second)
	for !strings.Contains(logs.String(), "gateway stopped answering") && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // several passes while down

	select {
	case err := <-done:
		t.Fatalf("a gateway that stops answering should not end the run, got %v", err)
	default:
	}
	if got := rec.launchCount(); got != 1 {
		t.Errorf("no new item is admitted while the gateway is down, got %d launches", got)
	}
	if got := strings.Count(logs.String(), "gateway stopped answering"); got != 1 {
		t.Errorf("the outage is warned once, not on every pass, got %d warnings", got)
	}
	if st := readState(t, path).Items["a"]; st.State != StateRunning {
		t.Errorf("the running agent is left alone, got %+v", st)
	}

	// The gateway answers again: once the running item's slot frees, the
	// waiting backlog is admitted by itself.
	health.heal()
	mu.Lock()
	r := releases[0]
	mu.Unlock()
	close(r)
	deadline = time.Now().Add(10 * time.Second)
	for rec.launchCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if rec.launchCount() != 2 {
		t.Fatalf("the recovered run resumes admission by itself, got %d launches", rec.launchCount())
	}
	if !strings.Contains(logs.String(), "gateway answered again") {
		t.Errorf("the recovery is logged, got %q", logs.String())
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("the interrupt ends the run cleanly: %v", err)
	}
	sf := readState(t, path)
	if sf.Items["a"].State != StateDone {
		t.Errorf("the first item ended done, got %+v", sf.Items["a"])
	}
	if _, ok := sf.Items["b"]; ok {
		t.Errorf("the interrupted second item is back in the backlog: no record stands, got %+v", sf.Items)
	}
}

func TestLoop_AGatewayOutageOutlastedEndsTheRun(t *testing.T) {
	t.Run("at startup", func(t *testing.T) {
		health := &fakeHealth{}
		h := &fakeHarness{name: "opencode", bin: "unused"}
		rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
			return newFakeChild(nil, nil), nil
		}}
		cfg, _ := testConfig(t, health, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))
		cfg.GatewayPatience = 20 * time.Millisecond

		health.failWith(errors.New("connection refused"))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		err := Run(ctx, cfg)
		if err == nil {
			t.Fatal("an outage outlasted should end the run")
		}
		if !strings.Contains(err.Error(), "http://gateway:4000") {
			t.Errorf("the failure names the gateway, got %v", err)
		}
		if !strings.Contains(err.Error(), "has not answered for") {
			t.Errorf("the failure says how long the gateway was silent, got %v", err)
		}
		if rec.launchCount() != 0 {
			t.Errorf("no item is launched into a gateway that does not answer, got %d", rec.launchCount())
		}
	})

	t.Run("mid-run", func(t *testing.T) {
		health := &fakeHealth{}
		h := &fakeHarness{name: "opencode", bin: "unused"}
		var launched *fakeChild
		rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
			c := newFakeChild(nil, make(chan struct{}))
			launched = c
			return c, nil
		}}
		cfg, path := testConfig(t, health, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))
		cfg.GatewayPatience = 20 * time.Millisecond

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- Run(ctx, cfg) }()
		deadline := time.Now().Add(10 * time.Second)
		for rec.launchCount() < 1 && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
		}

		// The gateway stops answering, and the patience is outlasted: the
		// run ends the clean way — agents stopped, items back in the
		// backlog — naming the gateway and its silence.
		health.failWith(errors.New("connection refused"))
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "has not answered for") {
				t.Errorf("the failure says how long the gateway was silent, got %v", err)
			}
			if !strings.Contains(err.Error(), "http://gateway:4000") {
				t.Errorf("the failure names the gateway, got %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the outage outlasted should end the run")
		}
		if launched == nil || !launched.wasStopped() {
			t.Error("the run stops the agents it launched when the patience is outlasted")
		}
		if sf := readState(t, path); len(sf.Items) != 0 {
			t.Errorf("the in-flight item is back in the backlog: no record stands, got %+v", sf.Items)
		}
	})
}

func TestLoop_AnAgentThatDiesInTheOutageReturnsToTheBacklog(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	release := make(chan struct{})
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		return newFakeChild(errors.New("agent died"), release), nil
	}}
	cfg, path := testConfig(t, health, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))
	var logs syncBuffer
	cfg.Log = slog.New(slog.NewTextHandler(&logs, nil))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()

	deadline := time.Now().Add(10 * time.Second)
	for rec.launchCount() < 1 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if err := waitForState(t, path, "a", StateRunning); err != nil {
		t.Fatal(err)
	}

	// The gateway goes down; wait for the run to say so.
	health.failWith(errors.New("connection refused"))
	deadline = time.Now().Add(10 * time.Second)
	for !strings.Contains(logs.String(), "gateway stopped answering") && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}

	// The agent dies in the outage: the item returns to the backlog rather
	// than standing failed.
	close(release)
	if err := waitForState(t, path, "a", ""); err != nil {
		t.Fatalf("the outage-blamed death should leave no record: %v", err)
	}
	if rec.launchCount() != 1 {
		t.Errorf("nothing is re-admitted while the gateway is down, got %d launches", rec.launchCount())
	}
	data, err := os.ReadFile(LogPathFor(path, "a"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "gateway down, back in the backlog") {
		t.Errorf("the item's log notes the outage's return, got %q", string(data))
	}

	// The gateway answers: the recovered run works the item again by
	// itself, and this time the agent's death is an ordinary failure.
	health.heal()
	deadline = time.Now().Add(10 * time.Second)
	for rec.launchCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if rec.launchCount() != 2 {
		t.Fatalf("the recovered run re-admits the item by itself, got %d launches", rec.launchCount())
	}
	if err := waitForState(t, path, "a", StateFailed); err != nil {
		t.Fatalf("an error while the gateway answers still stands failed: %v", err)
	}
	if st := readState(t, path).Items["a"]; !strings.Contains(st.Why, "agent died") {
		t.Errorf("the failure keeps its reason, got %+v", st)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("the interrupt ends the run cleanly: %v", err)
	}
}

func TestLoop_AWorkflowStepThatDiesInTheOutageKeepsItsProgress(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	var mu sync.Mutex
	var releases []chan struct{}
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		release := make(chan struct{})
		mu.Lock()
		releases = append(releases, release)
		n := len(releases)
		mu.Unlock()
		var err error
		if n == 2 {
			err = errors.New("agent died")
		}
		return newFakeChild(err, release), nil
	}}
	cfg, path := testConfig(t, health, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir(), workflow: "design-build"}))
	cfg.Workflows = twoStepWorkflows()
	var logs syncBuffer
	cfg.Log = slog.New(slog.NewTextHandler(&logs, nil))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()

	end := func(n int) {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			if len(releases) >= n {
				r := releases[n-1]
				mu.Unlock()
				close(r)
				return
			}
			mu.Unlock()
			time.Sleep(2 * time.Millisecond)
		}
		t.Fatalf("launch %d never happened", n)
	}

	// The design step runs and ends done; the implement step goes in
	// flight.
	end(1)
	if err := waitForState(t, path, "a", StateRunning); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for rec.launchCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if rec.launchCount() != 2 {
		t.Fatalf("the second step is admitted after the first ends, got %d launches", rec.launchCount())
	}

	// The gateway goes down, and the implement step's agent dies in the
	// outage.
	health.failWith(errors.New("connection refused"))
	deadline = time.Now().Add(10 * time.Second)
	for !strings.Contains(logs.String(), "gateway stopped answering") && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	end(2)

	// The item is back in the backlog at the died-on step: the completed
	// step stands done, the step pending.
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		st := readState(t, path).Items["a"]
		if st.State == StateBacklog && len(st.Steps) == 2 &&
			st.Steps[0].State == StepDone && st.Steps[1].State == StepPending {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	st := readState(t, path).Items["a"]
	if st.State != StateBacklog || len(st.Steps) != 2 || st.Steps[0].State != StepDone || st.Steps[1].State != StepPending {
		t.Errorf("the item returns to the backlog at the died-on step, got %+v", st)
	}
	data, err := os.ReadFile(LogPathFor(path, "a"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "gateway down, back in the backlog at step") {
		t.Errorf("the item's log notes the outage's return, got %q", string(data))
	}

	// The recovered run resumes at the step it died on.
	health.heal()
	deadline = time.Now().Add(10 * time.Second)
	for rec.launchCount() < 3 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if rec.launchCount() != 3 {
		t.Fatalf("the recovered run resumes the item at its pending step, got %d launches", rec.launchCount())
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("the interrupt ends the run cleanly: %v", err)
	}
}

func TestLoop_AFailureArrivingWithTheOutageReturnsToTheBacklog(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	release := make(chan struct{})
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		return newFakeChild(errors.New("agent died"), release), nil
	}}
	cfg, path := testConfig(t, health, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))
	cfg.Tick = 50 * time.Millisecond // a wide tick: the failure lands mid-sleep

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()

	deadline := time.Now().Add(10 * time.Second)
	for rec.launchCount() < 1 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if err := waitForState(t, path, "a", StateRunning); err != nil {
		t.Fatal(err)
	}

	// The gateway goes down and the agent dies with an error before the
	// next pass's health check: the death belongs to the outage, so the
	// item returns to the backlog rather than standing failed.
	time.Sleep(10 * time.Millisecond) // inside the tick's sleep
	health.failWith(errors.New("connection refused"))
	close(release)
	if err := waitForState(t, path, "a", ""); err != nil {
		t.Fatalf("the outage-blamed death should leave no record: %v", err)
	}
	if st := readState(t, path).Items["a"]; st.State == StateFailed {
		t.Fatalf("the death must not be recorded failed: %+v", st)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("the interrupt ends the run cleanly: %v", err)
	}
}

func TestLoop_AGatewayThatRecoversAfterPatienceStillEndsTheRun(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		return newFakeChild(nil, nil), nil
	}}
	cfg, _ := testConfig(t, health, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))
	cfg.Tick = 200 * time.Millisecond
	cfg.GatewayPatience = 50 * time.Millisecond

	health.failWith(errors.New("connection refused"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()

	// The gateway answers again after the patience has already been
	// outlasted: the recovery does not rescue the run.
	time.Sleep(100 * time.Millisecond)
	health.heal()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "has not answered for") {
			t.Fatalf("the outlasted patience should end the run, got %v", err)
		}
		if strings.Contains(err.Error(), "for 0s") {
			t.Errorf("the silence is named, not rounded to zero: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the outlasted patience should end the run even when the gateway answers")
	}
	cancel()
}

func TestLoop_ARefreshFailureStopsTheAgents(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	var launched *fakeChild
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		c := newFakeChild(nil, make(chan struct{}))
		launched = c
		return c, nil
	}}
	cfg, path := testConfig(t, health, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))
	cfg.Tick = 20 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()
	deadline := time.Now().Add(10 * time.Second)
	for rec.launchCount() < 1 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if err := waitForState(t, path, "a", StateRunning); err != nil {
		t.Fatal(err)
	}

	// The items file goes away mid-run: the refresh fails, and the run
	// ends by stopping its agents rather than leaving them behind.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a refresh failure should end the run")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the refresh failure should end the run")
	}
	if launched == nil || !launched.wasStopped() {
		t.Error("the run stops its agents when it ends on a refresh failure")
	}
}

func TestShutdown_ReapsAFinishedChildBeforeRequeueing(t *testing.T) {
	wl, _, _ := testWorkList(t, itemsFile(itemSpec{id: "a", instr: "do a", dir: "./a"}), nil)
	wl.mu.Lock()
	it := wl.items[0]
	wl.mu.Unlock()
	wl.results = make(chan result, 1)
	wl.inflight["a"] = &flight{item: it, child: newFakeChild(nil, nil), done: make(chan struct{})}
	wl.records["a"] = ItemState{State: StateRunning}
	// The child has ended successfully and its result is waiting: shutdown
	// records it done rather than putting the item back in the backlog to
	// run twice.
	wl.results <- result{id: "a", err: nil}
	if err := wl.shutdown(); err != nil {
		t.Fatal(err)
	}
	wl.mu.Lock()
	st := wl.records["a"]
	wl.mu.Unlock()
	if st.State != StateDone {
		t.Errorf("shutdown records the finished child done, got %+v", st)
	}
}

func TestShutdown_FinishesAnEndedChildWhoseResultIsStillWaiting(t *testing.T) {
	wl, _, _ := testWorkList(t, itemsFile(itemSpec{id: "a", instr: "do a", dir: "./a"}), nil)
	wl.mu.Lock()
	it := wl.items[0]
	wl.mu.Unlock()
	done := make(chan struct{})
	close(done) // the waiter has ended and closed done; its result is next
	wl.results = make(chan result, 1)
	wl.inflight["a"] = &flight{item: it, child: newFakeChild(nil, nil), done: done}
	wl.records["a"] = ItemState{State: StateRunning}
	wl.results <- result{id: "a", err: nil}
	if err := wl.shutdown(); err != nil {
		t.Fatal(err)
	}
	wl.mu.Lock()
	st := wl.records["a"]
	wl.mu.Unlock()
	if st.State != StateDone {
		t.Errorf("shutdown finishes the ended child's waiting result, got %+v", st)
	}
}

func TestLoop_AnInterruptDuringTheCheckIsNotTheFaultOfTheGateway(t *testing.T) {
	health := &interruptDuringCheck{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	var launched *fakeChild
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		c := newFakeChild(nil, make(chan struct{}))
		launched = c
		return c, nil
	}}
	cfg, path := testConfig(t, health, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()
	// Let the item go in flight, then interrupt: the health check running
	// as the run ends fails with the interrupt's own end, which is not the
	// gateway's fault to report.
	deadline := time.Now().Add(10 * time.Second)
	for rec.launchCount() < 1 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("the run takes the clean end the interrupt asks for, got %v", err)
	}
	if launched == nil || !launched.wasStopped() {
		t.Error("the interrupt stops the agents it launched")
	}
	if sf := readState(t, path); len(sf.Items) != 0 {
		t.Errorf("re-queued items have no record: back in the backlog, got %+v", sf.Items)
	}
}

func TestLoop_TheLogsNameTheModelAndNoNode(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		return newFakeChild(nil, nil), nil
	}}
	cfg, _ := testConfig(t, health, h, rec, itemsFile(itemSpec{
		id: "a", dir: t.TempDir(), model: "org/model",
	}))
	var buf lockedBuffer
	cfg.Log = slog.New(slog.NewTextHandler(&buf, nil))

	err := loopRun(t, cfg, func(sf stateFile) bool {
		return sf.Items["a"].State == StateDone
	})
	if err != nil {
		t.Fatalf("the loop should end on the cancel: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, `msg="item launched"`) || !strings.Contains(out, `item=a`) ||
		!strings.Contains(out, `model=org/model`) {
		t.Errorf("the launch line should name the item's model, got:\n%s", out)
	}
	if strings.Contains(out, "node=") {
		t.Errorf("the run's lines name no node, got:\n%s", out)
	}
}

// lockedBuffer is a bytes.Buffer safe for the loop's logging goroutine and
// the test's read to share.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestLoop_AMissingDirectoryFailsOneItemAlone(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		return newFakeChild(nil, nil), nil
	}}
	items := itemsFile(
		itemSpec{id: "ghost", dir: "/nonexistent/dir"},
		itemSpec{id: "live", dir: t.TempDir()},
	)
	cfg, _ := testConfig(t, health, h, rec, items)

	err := loopRun(t, cfg, func(sf stateFile) bool {
		return sf.Items["live"].State == StateDone && sf.Items["ghost"].State == StateFailed
	})
	if err != nil {
		t.Fatalf("the loop should end on the cancel: %v", err)
	}
	sf := readState(t, cfg.ItemsPath)
	if sf.Items["ghost"].State != StateFailed || !strings.Contains(sf.Items["ghost"].Why, `item "ghost"`) {
		t.Errorf("the missing directory fails the item, naming it, got %+v", sf.Items["ghost"])
	}
	if sf.Items["live"].State != StateDone {
		t.Errorf("the rest of the backlog goes on, got %+v", sf.Items["live"])
	}
}

func TestLoop_ANAgentThatEndsInErrorIsRecordedFailed(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		return newFakeChild(errors.New("exit status 1"), nil), nil
	}}
	cfg, _ := testConfig(t, health, h, rec, itemsFile(itemSpec{id: "a", dir: t.TempDir()}))

	err := loopRun(t, cfg, func(sf stateFile) bool {
		return sf.Items["a"].State == StateFailed
	})
	if err != nil {
		t.Fatalf("the loop should end on the cancel: %v", err)
	}
	if st := readState(t, cfg.ItemsPath).Items["a"]; st.State != StateFailed || st.Why == "" {
		t.Errorf("an agent that ends in error is recorded failed, naming why, got %+v", st)
	}
}

func TestLoop_ACleanInterruptRequeuesItsItems(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	var launched *fakeChild
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		c := newFakeChild(nil, make(chan struct{}))
		launched = c
		return c, nil
	}}
	items := itemsFile(
		itemSpec{id: "a", dir: t.TempDir()},
		itemSpec{id: "b", dir: t.TempDir()},
	)
	cfg, path := testConfig(t, health, h, rec, items)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()
	// Both items in flight, then the interrupt.
	deadline := time.Now().Add(10 * time.Second)
	for rec.launchCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("a clean interrupt ends the run without an error, got %v", err)
	}
	if !launched.wasStopped() {
		t.Error("the interrupt stops the agents it launched")
	}
	if sf := readState(t, path); len(sf.Items) != 0 {
		t.Errorf("re-queued items have no record: back in the backlog, got %+v", sf.Items)
	}

	// The next start picks the items up again.
	rec2 := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		return newFakeChild(nil, nil), nil
	}}
	d2 := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	d2.start = rec2.start
	cfg2 := Config{
		Gateway:    cfg.Gateway,
		ItemsPath:  path,
		Health:     health,
		Dispatcher: d2,
		Tick:       2 * time.Millisecond,
	}
	err := loopRun(t, cfg2, func(sf stateFile) bool {
		return sf.Items["a"].State == StateDone && sf.Items["b"].State == StateDone
	})
	if err != nil {
		t.Fatalf("the next start should work the re-queued items: %v", err)
	}
	if rec2.launchCount() != 2 {
		t.Errorf("the next start picks both items up, got %d launches", rec2.launchCount())
	}
}

func TestLoop_ARestartDoesNotRerunACrashedItem(t *testing.T) {
	health := &fakeHealth{}
	items := itemsFile(itemSpec{id: "a", dir: t.TempDir()})
	path := writeItems(t, items)
	// The state a crash left: the item running when the process died.
	writeState(t, path, stateFile{Items: map[string]ItemState{
		"a": {State: StateRunning},
	}})

	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		return newFakeChild(nil, nil), nil
	}}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false)
	d.start = rec.start
	cfg := Config{
		Gateway:    "http://gateway:4000",
		ItemsPath:  path,
		Health:     health,
		Dispatcher: d,
		Tick:       2 * time.Millisecond,
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()
	time.Sleep(30 * time.Millisecond) // a few passes
	if rec.launchCount() != 0 {
		t.Fatalf("a crashed item is not re-run, got %d launches", rec.launchCount())
	}
	sf := readState(t, path)
	if sf.Items["a"].State != StateFailed || !strings.Contains(sf.Items["a"].Why, "stopped while it was running") {
		t.Errorf("the crashed item is recorded failed, naming the interruption, got %+v", sf.Items["a"])
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("the loop should end on the cancel: %v", err)
	}
}

func TestLoop_ANewItemInTheFileEntersTheBacklog(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		return newFakeChild(nil, nil), nil
	}}
	dir := t.TempDir()
	items := itemsFile(itemSpec{id: "a", dir: dir})
	cfg, path := testConfig(t, health, h, rec, items)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()
	// Let the first item finish, then the file gains an item.
	deadline := time.Now().Add(10 * time.Second)
	for readState(t, path).Items["a"].State != StateDone && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	// A write that advances the mtime.
	time.Sleep(20 * time.Millisecond)
	os.WriteFile(path, []byte(items+itemsFile(itemSpec{id: "b", dir: dir})), 0o600)
	deadline = time.Now().Add(10 * time.Second)
	for readState(t, path).Items["b"].State != StateDone && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if st := readState(t, path).Items["b"]; st.State != StateDone {
		t.Errorf("a new item in the file enters the backlog and runs, got %+v", st)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("the loop should end on the cancel: %v", err)
	}
}

func TestLoop_ANUnparseableFileStopsTheRunNamingTheFile(t *testing.T) {
	health := &fakeHealth{}
	h := &fakeHarness{name: "opencode", bin: "unused"}
	rec := &launchRecorder{factory: func(bin string, args []string, dir, logPath string, env []string) (Child, error) {
		return newFakeChild(nil, make(chan struct{})), nil
	}}
	dir := t.TempDir()
	items := itemsFile(itemSpec{id: "a", dir: dir})
	cfg, path := testConfig(t, health, h, rec, items)

	go func() {
		time.Sleep(10 * time.Millisecond)
		os.WriteFile(path, []byte("not: [a list\n"), 0o600)
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := Run(ctx, cfg)
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("a file the factory cannot parse stops the run, naming the file, got %v", err)
	}
}

// the process-group plumbing a clean interrupt relies on
func TestStopGroup_ReachesTheProcessGroup(t *testing.T) {
	// A sleep in its own process group: the polite signal ends it.
	cmd := exec.Command("sleep", "30")
	setProcAttr(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	child := &procChild{cmd: cmd}
	child.Stop()
	err := cmd.Wait()
	if err == nil {
		t.Fatal("the sleep should have ended")
	}
	ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || ws.Signal() != syscall.SIGTERM {
		t.Errorf("the group's lead process should end on the signal, got %v", err)
	}
}
