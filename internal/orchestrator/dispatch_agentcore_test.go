package orchestrator

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/harness"
)

// agentcoreRunRecorder is the fake `agentcore invoke` seam: it records the
// argv and cwd each launch built, and answers with a fakeChild (or a launch
// failure) a test configures.
type agentcoreRunRecorder struct {
	calls []agentcoreRunCall
	err   error
}

type agentcoreRunCall struct {
	args    []string
	cwd     string
	logPath string
}

func (r *agentcoreRunRecorder) invoke(args []string, cwd, logPath string) (Child, error) {
	r.calls = append(r.calls, agentcoreRunCall{args: args, cwd: cwd, logPath: logPath})
	if r.err != nil {
		return nil, r.err
	}
	return newFakeChild(nil, nil), nil
}

func testAgentcoreLauncher(t *testing.T) (*agentcoreLauncher, *agentcoreRunRecorder, string) {
	t.Helper()
	work := t.TempDir()
	project := filepath.Join(work, "project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	h, ok := harness.Lookup("strands")
	if !ok {
		t.Fatal("strands should be registered")
	}
	l := NewAgentcoreLauncher(h, "http://gateway:4000", "the-token", project, "my-harness", false)
	rec := &agentcoreRunRecorder{}
	l.invoke = rec.invoke
	return l, rec, project
}

func TestAgentcoreLaunch_InvokesTheDeployedHarness(t *testing.T) {
	l, rec, project := testAgentcoreLauncher(t)
	work := filepath.Join(project, "..")
	dir := filepath.Join(work, "item")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	item := Item{ID: "item-1", Instructions: "do the thing", Dir: dir}
	node := runningNode("n", "org/model", nil)
	logPath := filepath.Join(work, "item-1.log")

	child, err := l.Launch(item, node, logPath)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if child == nil {
		t.Fatal("Launch returned no child")
	}
	if len(rec.calls) != 1 {
		t.Fatalf("invoke calls = %d, want 1", len(rec.calls))
	}
	call := rec.calls[0]
	if call.cwd != project {
		t.Errorf("cwd = %q, want the project %q", call.cwd, project)
	}
	want := []string{"invoke", "--harness", "my-harness", "--prompt", "do the thing"}
	if strings.Join(call.args, " ") != strings.Join(want, " ") {
		t.Errorf("args = %v, want %v", call.args, want)
	}
	// The workspace subdirectory is created even though nothing runs there.
	if fi, err := os.Stat(filepath.Join(dir, "workspace")); err != nil || !fi.IsDir() {
		t.Errorf("workspace directory missing: %v", err)
	}
}

func TestAgentcoreLaunch_FailureNamesTheItem(t *testing.T) {
	l, _, _ := testAgentcoreLauncher(t)
	item := Item{ID: "missing", Instructions: "x", Dir: filepath.Join(t.TempDir(), "nope")}
	node := runningNode("n", "org/model", nil)

	if _, err := l.Launch(item, node, filepath.Join(t.TempDir(), "log")); err == nil {
		t.Error("Launch with a missing directory should fail")
	} else if !strings.Contains(err.Error(), "missing") {
		t.Errorf("error should name the item: %v", err)
	}
}

func TestAgentcoreLaunch_InvokeFailureNamesTheItem(t *testing.T) {
	l, rec, _ := testAgentcoreLauncher(t)
	rec.err = errors.New("boom")
	dir := t.TempDir()
	item := Item{ID: "item-1", Instructions: "x", Dir: dir}
	node := runningNode("n", "org/model", nil)

	if _, err := l.Launch(item, node, filepath.Join(t.TempDir(), "log")); err == nil {
		t.Error("Launch with a failing invocation should fail")
	} else if !strings.Contains(err.Error(), "item-1") {
		t.Errorf("error should name the item: %v", err)
	}
}

func TestCheckAgentcoreCLI(t *testing.T) {
	// A missing CLI fails naming the fix; the harness's own test environment
	// has no agentcore on PATH, so the failure branch is the honest one here.
	// (The happy path is exercised by the orchestrator's integration tests.)
	err := CheckAgentcoreCLI()
	if err != nil && strings.Contains(err.Error(), "@aws/agentcore") {
		return
	}
	// If agentcore IS on PATH, the check should pass.
	if err == nil {
		return
	}
	t.Errorf("CheckAgentcoreCLI: %v", err)
}

func TestAgentcoreLauncher_WithBaseDir(t *testing.T) {
	l, _, _ := testAgentcoreLauncher(t)
	base := t.TempDir()
	l.WithBaseDir(base)
	// A relative item dir resolves against the base dir.
	if err := os.MkdirAll(filepath.Join(base, "relative"), 0o755); err != nil {
		t.Fatal(err)
	}
	item := Item{ID: "item-1", Instructions: "x", Dir: "relative"}
	node := runningNode("n", "org/model", nil)
	if _, err := l.Launch(item, node, filepath.Join(t.TempDir(), "log")); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(base, "relative", "workspace")); err != nil || !fi.IsDir() {
		t.Errorf("workspace should resolve against the base dir: %v", err)
	}
}
