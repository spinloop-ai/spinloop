package factory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	workspacecontract "github.com/spinloop-ai/spinloop/internal/workspace"
)

func newBareShellWorkflowWorkList(t *testing.T, dir string, h *fakeHarness, workflows map[string][]WorkflowStep) *WorkList {
	t.Helper()
	path := writeItems(t, itemsFile(itemSpec{
		id: "wf", dir: dir, workflow: "mixed",
		extra: []string{"  prompt: brief"},
	}))
	dispatcher := NewDispatcher(h, "http://gateway:4000", "gw", "token", false)
	launcher := WithWorkspace(dispatcher, &workspacecontract.LocalStore{}, "", true)
	wl, err := NewWorkList(&fileBacklog{path: path}, newMemStore(t), launcher, "http://gateway:4000", workflows, nil)
	if err != nil {
		t.Fatal(err)
	}
	return wl
}

func writeShellTestAgent(t *testing.T, dir, body string) *fakeHarness {
	t.Helper()
	path := filepath.Join(dir, "agent.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return &fakeHarness{name: "pi", bin: path}
}

func TestWorkflowShellThenAgentHandsOffWorkspaceAndPrompt(t *testing.T) {
	dir := t.TempDir()
	h := writeShellTestAgent(t, dir, `test -f shell.txt
printf '%s\n' "$@" > agent-args.txt
printf 'agent saw shell\n' > agent.txt
`)
	workflows := map[string][]WorkflowStep{
		"mixed": {
			{Name: "prepare", Run: `set -eu
printf 'shell\n' > shell.txt
printf '%s|%s|%s|%s|%s|%s|%s\n' "$SPINLOOP_WORKFLOW" "$SPINLOOP_STEP" "$SPINLOOP_ITEM_ID" "$SPINLOOP_WORKSPACE" "$SPINLOOP_STEP_INDEX" "$SPINLOOP_STEP_COUNT" "$SPINLOOP_DISPATCH" > metadata.txt
`},
			{Name: "agent", Prompt: "do agent"},
		},
	}
	wl := newBareShellWorkflowWorkList(t, dir, h, workflows)
	wl.pass(nil)
	awaitRecord(t, wl, "wf", func(st ItemState) bool {
		return len(st.Steps) == 2 && st.Steps[0].State == StepDone && st.Step == "agent"
	})

	workspace := ItemWorkspaceDir(dir)
	metadata, err := os.ReadFile(filepath.Join(workspace, "metadata.txt"))
	if err != nil {
		t.Fatal(err)
	}
	wantMetadata := strings.Join([]string{"mixed", "prepare", "wf", workspace, "1", "2", "bare"}, "|") + "\n"
	if string(metadata) != wantMetadata {
		t.Errorf("shell metadata = %q, want %q", metadata, wantMetadata)
	}

	wl.pass(nil)
	awaitRecord(t, wl, "wf", func(st ItemState) bool { return st.State == StateDone })
	args, err := os.ReadFile(filepath.Join(workspace, "agent-args.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "do agent\n\nbrief") {
		t.Errorf("the first subsequent agent did not receive the item brief: %q", args)
	}
	if _, err := os.Stat(filepath.Join(workspace, "agent.txt")); err != nil {
		t.Errorf("the agent did not see the shell step's file: %v", err)
	}
	log, ok, err := wl.store.ReadLog("wf")
	if err != nil || !ok {
		t.Fatalf("reading the workflow log: ok=%v err=%v", ok, err)
	}
	if !strings.Contains(log, "running shell command") || strings.Contains(log, `step "prepare" running against`) {
		t.Errorf("the shell launch note claims model use or omits the command: %s", log)
	}
}

func TestWorkflowShellRetryMirrorsCleanAndContinues(t *testing.T) {
	dir := t.TempDir()
	h := writeShellTestAgent(t, dir, `test -f clean.txt
printf 'agent ran\n' > agent-ran.txt
`)
	workflows := map[string][]WorkflowStep{
		"mixed": {
			{Name: "prepare", Run: `count=0
if [ -f ../attempt-count ]; then count=$(cat ../attempt-count); fi
count=$((count + 1))
printf '%s\n' "$count" > ../attempt-count
if [ "$count" -eq 1 ]; then
  printf 'partial\n' > partial.txt
  exit 7
fi
printf 'clean\n' > clean.txt
`},
			{Name: "agent", Prompt: "do agent"},
		},
	}
	wl := newBareShellWorkflowWorkList(t, dir, h, workflows)
	wl.pass(nil)
	awaitRecord(t, wl, "wf", func(st ItemState) bool { return st.State == StateFailed })
	if err := wl.Retry("wf"); err != nil {
		t.Fatalf("retrying the failed shell step: %v", err)
	}
	wl.pass(nil)
	awaitRecord(t, wl, "wf", func(st ItemState) bool {
		return len(st.Steps) == 2 && st.Steps[0].State == StepDone && st.Step == "agent"
	})
	wl.pass(nil)
	awaitRecord(t, wl, "wf", func(st ItemState) bool { return st.State == StateDone })
	if _, err := os.Stat(filepath.Join(dir, "workspace-store", "clean.txt")); err != nil {
		t.Errorf("the successful retry did not sync its clean file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "workspace-store", "partial.txt")); !os.IsNotExist(err) {
		t.Errorf("the failed attempt's partial file survived the clean retry: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ItemWorkspaceDir(dir), "agent-ran.txt")); err != nil {
		t.Errorf("the agent did not run after the clean retry: %v", err)
	}
}

func TestWorkflowShellAbortStopsProcessAndDoesNotSync(t *testing.T) {
	dir := t.TempDir()
	h := writeShellTestAgent(t, dir, `printf 'agent ran\n' > agent-ran.txt
`)
	workflows := map[string][]WorkflowStep{
		"mixed": {
			{Name: "prepare", Run: "printf 'started\\n' > started.txt\nsleep 30"},
			{Name: "agent", Prompt: "do agent"},
		},
	}
	wl := newBareShellWorkflowWorkList(t, dir, h, workflows)
	wl.pass(nil)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(ItemWorkspaceDir(dir), "started.txt")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the shell step did not start")
		}
		time.Sleep(time.Millisecond)
	}
	if err := wl.Abort("wf"); err != nil {
		t.Fatalf("aborting the shell step: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "workspace-store", "started.txt")); !os.IsNotExist(err) {
		t.Errorf("the aborted shell attempt synced partial work: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ItemWorkspaceDir(dir), "agent-ran.txt")); !os.IsNotExist(err) {
		t.Errorf("the agent ran after the aborted shell step: %v", err)
	}
}

func TestWorkflowShellFailureDuringGatewayOutageDoesNotSyncOrRequeue(t *testing.T) {
	dir := t.TempDir()
	h := writeShellTestAgent(t, dir, `printf 'agent ran\n' > agent-ran.txt
`)
	workflows := map[string][]WorkflowStep{
		"mixed": {
			{Name: "prepare", Run: "printf 'partial\\n' > partial.txt\nexit 7"},
			{Name: "agent", Prompt: "do agent"},
		},
	}
	wl := newBareShellWorkflowWorkList(t, dir, h, workflows)
	wl.degrade(errors.New("gateway down"))
	wl.pass(nil)
	st := awaitRecord(t, wl, "wf", func(st ItemState) bool { return st.State == StateFailed })
	if !strings.Contains(st.Why, "prepare") || !strings.Contains(st.Why, "exit status 7") {
		t.Errorf("the shell failure was not recorded at its step: %+v", st)
	}
	// A failed pass must not admit the following agent step.
	wl.pass(nil)
	if _, err := os.Stat(filepath.Join(ItemWorkspaceDir(dir), "agent-ran.txt")); !os.IsNotExist(err) {
		t.Errorf("the agent ran after the failed shell step: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "workspace-store", "partial.txt")); !os.IsNotExist(err) {
		t.Errorf("the failed shell attempt synced partial work: %v", err)
	}
	log, ok, err := wl.store.ReadLog("wf")
	if err != nil || !ok {
		t.Fatalf("reading the failed workflow log: ok=%v err=%v", ok, err)
	}
	if strings.Contains(log, "gateway down, back in the backlog") {
		t.Errorf("a shell failure was incorrectly blamed on the gateway: %s", log)
	}
}
