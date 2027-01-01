package factory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWrapCommand_NoLifecycleRunsTheHarnessDirectly(t *testing.T) {
	bin, args, env := wrapCommand("opencode", []string{"run", "-m", "x"}, FactoryConfig{})
	if bin != "opencode" || len(args) != 3 || env != nil {
		t.Errorf("no startup or shutdown named should run the harness directly, got bin=%q args=%v env=%v", bin, args, env)
	}
}

func TestWrapCommand_ALifecycleScriptWrapsTheHarness(t *testing.T) {
	bin, args, env := wrapCommand("opencode", []string{"run", "-m", "x"}, FactoryConfig{Startup: "echo hi"})
	if bin != "/bin/sh" {
		t.Errorf("a lifecycle script should run the wrapper, got bin=%q", bin)
	}
	found := false
	for _, e := range env {
		if e == "STARTUP=echo hi" {
			found = true
		}
	}
	if !found {
		t.Errorf("STARTUP should carry the script, got env=%v", env)
	}
	// The harness bin and its args trail the wrapper's own -c arguments,
	// unchanged, so "$@" inside the script sees them.
	want := []string{"-c", wrapperScript, "spinloop-wrapper", "opencode", "run", "-m", "x"}
	if len(args) != len(want) {
		t.Fatalf("args = %v, want %v", args, want)
	}
	for i, w := range want {
		if args[i] != w {
			t.Errorf("args[%d] = %q, want %q", i, args[i], w)
		}
	}
}

func TestDispatch_WrapperRunsStartupThenHarnessThenShutdown(t *testing.T) {
	work := t.TempDir()
	record := filepath.Join(work, "record")
	t.Setenv("RECORD_FILE", record)
	t.Setenv("OPENAI_API_KEY", "")
	bin := stubAgent(t)

	h := &fakeHarness{name: "opencode", bin: bin}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false).
		WithFactoryConfig(FactoryConfig{Startup: "echo from-startup", Shutdown: "echo from-shutdown"})

	logPath := filepath.Join(work, "a.log")
	child, _, err := d.Launch(
		Item{ID: "a", Prompt: "fix the parser", Dir: work, Model: "org/model"},
		logPath,
	)
	if err != nil {
		t.Fatalf("the launch should succeed: %v", err)
	}
	if err := child.Wait(); err != nil {
		t.Fatalf("the agent should end cleanly: %v", err)
	}

	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	out := string(log)
	iStart := strings.Index(out, "from-startup")
	iAgent := strings.Index(out, "the agent's output")
	iShutdown := strings.Index(out, "from-shutdown")
	if iStart == -1 || iAgent == -1 || iShutdown == -1 {
		t.Fatalf("all three outputs should be in the log, got:\n%s", out)
	}
	if !(iStart < iAgent && iAgent < iShutdown) {
		t.Errorf("the outputs should be in order startup, harness, shutdown, got:\n%s", out)
	}
}

func TestDispatch_AFailingStartupScriptFailsBeforeTheHarnessRuns(t *testing.T) {
	work := t.TempDir()
	record := filepath.Join(work, "record")
	t.Setenv("RECORD_FILE", record)
	t.Setenv("OPENAI_API_KEY", "")
	bin := stubAgent(t)

	h := &fakeHarness{name: "opencode", bin: bin}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false).
		WithFactoryConfig(FactoryConfig{Startup: "exit 3", Shutdown: "echo from-shutdown"})

	logPath := filepath.Join(work, "a.log")
	child, _, err := d.Launch(
		Item{ID: "a", Prompt: "fix the parser", Dir: work, Model: "org/model"},
		logPath,
	)
	if err != nil {
		t.Fatalf("the launch itself should succeed — the failure is the wrapper's own exit: %v", err)
	}
	if err := child.Wait(); err == nil || !strings.Contains(err.Error(), "startup script") {
		t.Errorf("a failing startup script should fail naming it, got %v", err)
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Error("the harness should never have run")
	}
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "from-shutdown") {
		t.Errorf("shutdown should still run even though startup failed, got:\n%s", log)
	}
}

func TestDispatch_ShellRunsMultilineCommandWithMetadataAndNoSecrets(t *testing.T) {
	work := t.TempDir()
	configHome := filepath.Join(work, "config-home")
	t.Setenv("SPINLOOP_CONFIG_DIR", configHome)
	t.Setenv("OPENAI_API_KEY", "host-provider-secret")
	t.Setenv("FACTORY_ENV", "host-factory-secret")
	t.Setenv("HOST_ONLY", "host-only-secret")

	h := &fakeHarness{name: "opencode", bin: "unused"}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "provider-token", false).
		WithFactoryConfig(FactoryConfig{
			Env: map[string]string{
				"FACTORY_ENV":   "factory-secret",
				"OTHER_FACTORY": "other-factory-secret",
			},
			Startup:  "printf 'startup\\n'",
			Shutdown: "printf 'shutdown\\n'",
		})

	workspace := ItemWorkspaceDir(work)
	script := `printf 'first line\n'
{
  printf 'workflow=%s\n' "$SPINLOOP_WORKFLOW"
  printf 'step=%s\n' "$SPINLOOP_STEP"
  printf 'item=%s\n' "$SPINLOOP_ITEM_ID"
  printf 'workspace=%s\n' "$SPINLOOP_WORKSPACE"
  printf 'step.index=%s\n' "$SPINLOOP_STEP_INDEX"
  printf 'step.count=%s\n' "$SPINLOOP_STEP_COUNT"
  printf 'dispatch=%s\n' "$SPINLOOP_DISPATCH"
  printf 'provider=%s\n' "${OPENAI_API_KEY-}"
  printf 'factory=%s\n' "${FACTORY_ENV-}"
  printf 'factory.other=%s\n' "${OTHER_FACTORY-}"
  printf 'host=%s\n' "${HOST_ONLY-}"
} > result.txt
printf 'second line\n'
`
	item := Item{
		ID: "step-item", Run: script, Dir: work,
		Workflow: "release", Step: "build", StepIndex: 2, StepCount: 3,
	}
	logPath := filepath.Join(work, "step.log")
	child, sessionID, err := d.Launch(item, logPath)
	if err != nil {
		t.Fatalf("the shell launch should succeed without a model or provider plan: %v", err)
	}
	if sessionID != "" {
		t.Errorf("a shell launch should not mint a session, got %q", sessionID)
	}
	if got := h.applyCount(); got != 0 {
		t.Errorf("a shell launch should not apply provider config, got %d applies", got)
	}
	if err := child.Wait(); err != nil {
		t.Fatalf("the shell should end cleanly: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(workspace, "result.txt"))
	if err != nil {
		t.Fatalf("the multiline script should run in the workspace: %v", err)
	}
	want := "workflow=release\n" +
		"step=build\n" +
		"item=step-item\n" +
		"workspace=" + workspace + "\n" +
		"step.index=2\n" +
		"step.count=3\n" +
		"dispatch=bare\n" +
		"provider=\n" +
		"factory=\n" +
		"factory.other=\n" +
		"host=\n"
	if string(data) != want {
		t.Errorf("shell metadata and environment =\n%s\nwant:\n%s", data, want)
	}

	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	out := string(log)
	startup := strings.Index(out, "startup")
	first := strings.Index(out, "first line")
	second := strings.Index(out, "second line")
	shutdown := strings.Index(out, "shutdown")
	if startup == -1 || first == -1 || second == -1 || shutdown == -1 {
		t.Fatalf("the lifecycle and both multiline commands should be logged, got:\n%s", out)
	}
	if !(startup < first && first < second && second < shutdown) {
		t.Errorf("the lifecycle and multiline output should be ordered, got:\n%s", out)
	}
	copied, err := os.ReadFile(ItemLogFile(work))
	if err != nil {
		t.Fatalf("the shell log should still be copied to the item directory: %v", err)
	}
	if string(copied) != out {
		t.Errorf("the copied shell log should match the canonical log")
	}
	if _, err := os.Stat(configHome); !os.IsNotExist(err) {
		t.Errorf("a shell launch should not write provider token config, got %v", err)
	}
}

func TestDispatch_AbortRunsShutdownAfterStoppingTheHarness(t *testing.T) {
	work := t.TempDir()
	t.Setenv("OPENAI_API_KEY", "")
	// A harness stand-in that ignores the default TERM disposition, traps
	// it, records that it arrived, and then exits — so the wrapper's
	// forwarded signal, not a default kill, is what ends it.
	bin := filepath.Join(work, "agent")
	script := "#!/bin/sh\n" +
		"trap 'echo got-term; exit 0' TERM\n" +
		"echo started\n" +
		"while true; do sleep 0.05; done\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	h := &fakeHarness{name: "opencode", bin: bin}
	d := NewDispatcher(h, "http://gateway:4000", "gw", "the-token", false).
		WithFactoryConfig(FactoryConfig{Shutdown: "echo from-shutdown"})

	logPath := filepath.Join(work, "a.log")
	child, _, err := d.Launch(
		Item{ID: "a", Prompt: "do", Dir: work, Model: "org/model"},
		logPath,
	)
	if err != nil {
		t.Fatalf("the launch should succeed: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		if data, _ := os.ReadFile(logPath); strings.Contains(string(data), "started") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the harness never started")
		}
		time.Sleep(5 * time.Millisecond)
	}

	child.Stop()
	if err := child.Wait(); err != nil {
		t.Fatalf("a clean stop should not be reported as a failure: %v", err)
	}

	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	out := string(log)
	if !strings.Contains(out, "got-term") {
		t.Errorf("the stop signal should reach the harness, got:\n%s", out)
	}
	if !strings.Contains(out, "from-shutdown") {
		t.Errorf("shutdown should still run after the stop, got:\n%s", out)
	}
}
