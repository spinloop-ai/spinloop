package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/workspace"
)

// The command's help reads per the cli-ux conventions: a lowercase
// imperative, the flags the command's contract is built from, and the
// items file's default in place.
func TestFactoryHelpReadsPerTheCliConventions(t *testing.T) {
	isolateConfig(t)
	// The one-line description is a lowercase imperative phrase.
	short := factoryCmd().Short
	if short == "" || (rune(short[0]) >= 'A' && rune(short[0]) <= 'Z') || strings.HasSuffix(short, ".") {
		t.Errorf("the short description should be a lowercase phrase, got %q", short)
	}
	out := captureStdout(t, func() {
		_ = cmdFactory([]string{"--help"})
	})
	for _, want := range []string{
		"--gateway",
		"--items",
		"./work.yaml",
		"--token-env",
		"OPENAI_API_KEY",
		"-f, --fleet",
		"-H, --harness",
		"--create-item-dirs",
		"--concurrency",
		"--listen",
		"-l, --loopback",
		"--api-token",
		"--api-token-file",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the help should carry %q, got:\n%s", want, out)
		}
	}
}

// Neither a flag nor a file names a gateway: the refusal names both ways to
// give one, before anything is resolved.
func TestCmdFactory_NeitherFlagNorFileNamesBothWays(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	err := cmdFactory(nil)
	if err == nil {
		t.Fatal("a run with no gateway should fail")
	}
	for _, want := range []string{"--gateway", "fleet.yaml"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal should name %q, got %v", want, err)
		}
	}
}

// A fleet file with no gateway section is refused, naming the file.
func TestCmdFactory_AFleetFileWithoutAGatewaySectionNamesIt(t *testing.T) {
	isolateConfig(t)
	node := newRoutableNode(t, "qwen3-27b", true, 300)
	dir := t.TempDir()
	t.Chdir(dir)
	fleetFileIn(t, dir, "nodes:\n"+node.entry("gpu-box"))
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	err := cmdFactory(nil)
	if err == nil || !strings.Contains(err.Error(), "fleet.yaml") || !strings.Contains(err.Error(), "--gateway") {
		t.Errorf("a file without a gateway section should fail naming the file and the flag, got %v", err)
	}
}

// The section's token variable is honoured where the token flag was not
// given, and an explicit flag wins over the section.
func TestCmdFactory_TheSectionsTokenVariableIsHonoured(t *testing.T) {
	isolateConfig(t)
	node := newRoutableNode(t, "qwen3-27b", true, 300)
	dir := t.TempDir()
	t.Chdir(dir)
	fleetFileIn(t, dir, "gateway:\n  name: the-fleet\n  url: http://gw:4000\n  tokenEnv: ORCH_FILE_TOKEN\nnodes:\n"+node.entry("gpu-box"))
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	t.Setenv("ORCH_FILE_TOKEN", "")
	t.Setenv("GW_ORCH_TOKEN", "")
	t.Setenv("OPENAI_API_KEY", "")

	err := cmdFactory(nil)
	if err == nil || !strings.Contains(err.Error(), "ORCH_FILE_TOKEN") {
		t.Errorf("without a token flag the section's variable should be in force, got %v", err)
	}
	err = cmdFactory([]string{"--token-env", "GW_ORCH_TOKEN"})
	if err == nil || !strings.Contains(err.Error(), "GW_ORCH_TOKEN") {
		t.Errorf("an explicit token flag should win over the section, got %v", err)
	}
}

// The fleet file in the working directory names the gateway: with no
// gateway flag, the run works against the section's address, and the banner
// names it. The token sits only in the .env beside the file, the way a
// gateway-routed launch reads it. The item's directory does not exist, so
// its launch fails on the directory alone and no agent is run.
func TestCmdFactory_AFleetFileNamesTheGateway(t *testing.T) {
	isolateConfig(t)
	t.Setenv("ORCH_FILE_TOKEN", "")
	t.Setenv("OPENAI_API_KEY", "")
	node := newRoutableNode(t, "qwen3-27b", true, 300)
	dir := t.TempDir()
	t.Chdir(dir)
	fleetFileIn(t, dir, "nodes:\n"+node.entry("gpu-box"))
	mustWrite(t, filepath.Join(dir, ".env"), "ORCH_FILE_TOKEN=the-token\n")
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: ./nowhere\n  model: org/m\n")

	srv, ln, err := newGatewayServer("", "127.0.0.1:0", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go srv.Serve(ln)
	// The file names the gateway the server just bound, so the command finds
	// it without a flag.
	fleetFileIn(t, dir, "gateway:\n  name: the-fleet\n  url: http://"+ln.Addr().String()+"\n  tokenEnv: ORCH_FILE_TOKEN\nnodes:\n"+node.entry("gpu-box"))

	stdout := filepath.Join(t.TempDir(), "stdout")
	f, err := os.Create(stdout)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = f
	t.Cleanup(func() {
		os.Stdout = old
		f.Close()
	})

	done := make(chan error, 1)
	go func() { done <- cmdFactory([]string{"-l"}) }()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(stdout)
		if strings.Contains(string(data), "in the backlog") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	data, _ := os.ReadFile(stdout)
	if !strings.Contains(string(data), "http://"+ln.Addr().String()) || !strings.Contains(string(data), "in the backlog") {
		t.Fatalf("the banner should name the gateway the fleet file gave, got:\n%s", data)
	}

	interruptSelf(t)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the interrupt should end the run without an error, got %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the interrupt did not end the run")
	}
}

// A token variable set nowhere is refused, naming the gateway and the
// variable, before an item is worked.
func TestCmdFactory_AnUnsetTokenVariableNamesTheGatewayAndTheVariable(t *testing.T) {
	isolateConfig(t)
	t.Setenv("GW_ORCH_TOKEN", "")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	err := cmdFactory([]string{"--gateway", "http://gw:4000", "--token-env", "GW_ORCH_TOKEN"})
	if err == nil {
		t.Fatal("an unset token variable should fail the run")
	}
	for _, want := range []string{"http://gw:4000", "GW_ORCH_TOKEN"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure should name %q, got %v", want, err)
		}
	}
}

// A harness without a single-task form is refused at startup, naming it,
// rather than as every item it would work.
func TestCmdFactory_AHarnessWithoutASingleTaskFormNamesIt(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	err := cmdFactory([]string{"--gateway", "http://gw:4000", "--harness", "lucinate"})
	if err == nil || !strings.Contains(err.Error(), "lucinate") {
		t.Errorf("a harness without a single-task form should fail naming it, got %v", err)
	}
}

// A file that is not a list of items stops the command, naming the file,
// working no item.
func TestCmdFactory_ANUnparseableItemsFileNamesIt(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "not: [a list\n")
	err := cmdFactory([]string{"--gateway", "http://gw:4000", "--api-token", "tok"})
	if err == nil || !strings.Contains(err.Error(), "work.yaml") {
		t.Errorf("an unparseable items file should fail naming the file, got %v", err)
	}
}

// An items file whose item names a workflow workflows.yaml does not
// define ends the run before it works an item, naming the item and the
// name — the way an unparseable items file ends it. No state is recorded.
func TestCmdFactory_AnItemsFileNamingAnUndefinedWorkflowEndsTheRun(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "workflows.yaml", "design-build:\n  - name: design\n    instructions: design the thing\n")
	mustWrite(t, "work.yaml", "- id: a\n  workflow: missing-workflow\n  dir: .\n  model: org/m\n")
	err := cmdFactory([]string{"--gateway", "http://127.0.0.1:1", "--api-token", "tok"})
	if err == nil {
		t.Fatal("an items file naming an undefined workflow should end the run")
	}
	if !strings.Contains(err.Error(), `"a"`) || !strings.Contains(err.Error(), "missing-workflow") {
		t.Errorf("the failure should name the item and the name, got %v", err)
	}
	if _, err := os.Stat("work.yaml.state.json"); !os.IsNotExist(err) {
		t.Errorf("a run that worked no item records no state, got %v", err)
	}
}

// A definition the validation rejects fails the command naming the
// workflow and the fault, before any item is worked.
func TestCmdFactory_AWorkflowFaultNamesIt(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "workflows.yaml", "design-build:\n  - name: design\n")
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	err := cmdFactory([]string{"--gateway", "http://127.0.0.1:1"})
	if err == nil {
		t.Fatal("a workflow with a fault should end the run")
	}
	if !strings.Contains(err.Error(), "design-build") || !strings.Contains(err.Error(), "design") {
		t.Errorf("the failure should name the workflow and the fault, got %v", err)
	}
}

// An items file whose item names a defined workflow passes the workflow
// checks at startup: the run gets as far as the gateway's own refusal, not
// one step earlier.
func TestCmdFactory_AnItemsFileNamingADefinedWorkflowStartsPastTheChecks(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "workflows.yaml", "design-build:\n  - name: design\n    instructions: design the thing\n")
	mustWrite(t, "work.yaml", "- id: a\n  workflow: design-build\n  dir: .\n  model: org/m\n")
	err := cmdFactory([]string{"--gateway", "http://127.0.0.1:1", "-l", "--gateway-patience", "100ms"})
	if err == nil {
		t.Fatal("the unreachable gateway should still end the run")
	}
	if !strings.Contains(err.Error(), "127.0.0.1:1") {
		t.Errorf("the run should fail on the gateway, not the workflow checks, got %v", err)
	}
	if strings.Contains(err.Error(), "workflow") {
		t.Errorf("the workflow checks passed: %v", err)
	}
}

// A factory.yaml that still carries the moved section is refused before
// an item is worked, naming workflows.yaml as the fix.
func TestCmdFactory_AStaleWorkflowsSectionInFactoryConfigIsRefused(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "factory.yaml", "workflows:\n  design-build:\n    - name: design\n      instructions: design the thing\n")
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	err := cmdFactory([]string{"--gateway", "http://127.0.0.1:1"})
	if err == nil {
		t.Fatal("a stale workflows section should end the run")
	}
	if !strings.Contains(err.Error(), "workflows section") || !strings.Contains(err.Error(), "workflows.yaml") {
		t.Errorf("the failure should name the section and point at workflows.yaml, got %v", err)
	}
	if _, err := os.Stat("work.yaml.state.json"); !os.IsNotExist(err) {
		t.Errorf("a run that worked no item records no state, got %v", err)
	}
}

// --workflows names the definitions file, wherever the factory.yaml and
// the default stand: the run reads the flagged file and no other.
func TestCmdFactory_WorkflowsFlagNamesTheDefinitionsFile(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "flows.yml", "design-build:\n  - name: design\n    instructions: design the thing\n")
	mustWrite(t, "work.yaml", "- id: a\n  workflow: design-build\n  dir: .\n  model: org/m\n")
	err := cmdFactory([]string{"--gateway", "http://127.0.0.1:1", "-l", "--gateway-patience", "100ms", "--workflows", "flows.yml"})
	if err == nil {
		t.Fatal("the unreachable gateway should still end the run")
	}
	if !strings.Contains(err.Error(), "127.0.0.1:1") {
		t.Errorf("the run should reach the gateway, proving the flagged definitions passed the checks, got %v", err)
	}
	if strings.Contains(err.Error(), "workflow") {
		t.Errorf("the flagged file defines the workflow the item names: %v", err)
	}
	// Without the flag the same item names an undefined workflow — the
	// default file, absent, defines nothing.
	err = cmdFactory([]string{"--gateway", "http://127.0.0.1:1", "-l", "--gateway-patience", "100ms"})
	if err == nil || !strings.Contains(err.Error(), "design-build") {
		t.Errorf("without the flag the definitions are not read, got %v", err)
	}
}

// The default workflows.yaml follows the factory.yaml the run read: beside
// the --factory-config file, not beside the items file. A decoy by the
// items, holding a fault the run must never see, stands as the proof.
func TestCmdFactory_DefaultWorkflowsFollowTheFactoryConfig(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.MkdirAll("cfg", 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, "cfg/factory.yaml", "# the run's plumbing; its definitions stand beside it\n")
	mustWrite(t, "cfg/workflows.yaml", "design-build:\n  - name: design\n    instructions: design the thing\n")
	mustWrite(t, "workflows.yaml", "design-build:\n  - name: no-instructions-here\n")
	mustWrite(t, "work.yaml", "- id: a\n  workflow: design-build\n  dir: .\n  model: org/m\n")
	err := cmdFactory([]string{"--gateway", "http://127.0.0.1:1", "-l", "--gateway-patience", "100ms", "--factory-config", "cfg/factory.yaml"})
	if err == nil {
		t.Fatal("the unreachable gateway should still end the run")
	}
	if !strings.Contains(err.Error(), "127.0.0.1:1") {
		t.Errorf("the run should reach the gateway, proving the definitions beside factory.yaml passed the checks, got %v", err)
	}
	if strings.Contains(err.Error(), "workflow") {
		t.Errorf("the definitions beside factory.yaml are read, got %v", err)
	}
}

// A gateway that does not answer at startup no longer ends the run: the
// command waits degraded, working no item, until the operator interrupts it
// — and a declared patience ends it instead, naming the gateway.
func TestCmdFactory_AGatewayThatDoesNotAnswerWarnsAndWaits(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")

	done := make(chan error, 1)
	go func() {
		done <- cmdFactory([]string{"--gateway", "http://127.0.0.1:1", "--listen", freeAddr(t)})
	}()

	// The command waits out the silence: no exit, and no item worked.
	select {
	case err := <-done:
		t.Fatalf("a gateway that does not answer should not end the run, got %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if data, err := os.ReadFile("work.yaml.state.json"); err == nil && strings.Contains(string(data), `"a"`) {
		t.Errorf("a run that worked no item records no item, got %s", data)
	}

	interruptSelf(t)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the interrupt should end the run without an error, got %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the interrupt did not end the run")
	}

	// With a patience declared, the same silence ends the run, naming the
	// gateway and how long it was silent.
	err := cmdFactory([]string{"--gateway", "http://127.0.0.1:1", "--listen", freeAddr(t), "--gateway-patience", "100ms"})
	if err == nil {
		t.Fatal("an outage outlasted should end the run")
	}
	if !strings.Contains(err.Error(), "http://127.0.0.1:1") || !strings.Contains(err.Error(), "has not answered for") {
		t.Errorf("the failure should name the gateway and its silence, got %v", err)
	}
}

// A gateway that refuses the token is waited out the same way: the command
// degrades with a warning rather than ending, and a declared patience ends
// it, naming the gateway and its answer.
func TestCmdFactory_AGatewayThatRefusesTheTokenWarnsAndWaits(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-wrong-token")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"missing or invalid bearer token"}}`, http.StatusUnauthorized)
	}))
	defer srv.Close()
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")

	done := make(chan error, 1)
	go func() {
		done <- cmdFactory([]string{"--gateway", srv.URL, "--listen", freeAddr(t)})
	}()
	select {
	case err := <-done:
		t.Fatalf("a gateway that refuses the token should not end the run, got %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	interruptSelf(t)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the interrupt should end the run without an error, got %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the interrupt did not end the run")
	}

	err := cmdFactory([]string{"--gateway", srv.URL, "--listen", freeAddr(t), "--gateway-patience", "100ms"})
	if err == nil {
		t.Fatal("an outage outlasted should end the run")
	}
	if !strings.Contains(err.Error(), srv.URL) || !strings.Contains(err.Error(), "401") {
		t.Errorf("the failure should name the gateway and its answer, got %v", err)
	}
}

// The command works against a real gateway on loopback: the banner names the
// file and the gateway, the loop works the item against the gateway, and the
// interrupt ends it cleanly. The item's directory does not exist, so its
// launch fails on the directory alone and no agent is run.
func TestCmdFactory_WorksAgainstAGatewayOnLoopback(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	node := newRoutableNode(t, "qwen3-27b", true, 300)
	dir := t.TempDir()
	fleetFileIn(t, dir, "nodes:\n"+node.entry("gpu-box"))
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: ./nowhere\n  model: org/m\n")

	srv, ln, err := newGatewayServer("", "127.0.0.1:0", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go srv.Serve(ln)

	// The banner goes to stdout; redirect it the way the gateway test does.
	stdout := filepath.Join(t.TempDir(), "stdout")
	f, err := os.Create(stdout)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = f
	t.Cleanup(func() {
		os.Stdout = old
		f.Close()
	})

	// A free loopback port rather than -l's default, so the test cannot
	// collide with a factory already serving 4010 on this machine.
	apiAddr := freeAddr(t)
	done := make(chan error, 1)
	go func() {
		done <- cmdFactory([]string{"--gateway", "http://" + ln.Addr().String(), "--listen", apiAddr})
	}()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(stdout)
		if strings.Contains(string(data), "in the backlog") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	data, _ := os.ReadFile(stdout)
	if !strings.Contains(string(data), "work.yaml") || !strings.Contains(string(data), "in the backlog") {
		t.Fatalf("the banner should name the items file and the backlog, got:\n%s", data)
	}

	// The loop admits the item: the run works it against the gateway knowing
	// no node, and the launch fails on the missing directory alone.
	worked := time.Now().Add(10 * time.Second)
	for time.Now().Before(worked) {
		if st, err := os.ReadFile("work.yaml.state.json"); err == nil && strings.Contains(string(st), `"failed"`) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	st, err := os.ReadFile("work.yaml.state.json")
	if err != nil || !strings.Contains(string(st), `"failed"`) {
		t.Fatalf("the admitted item should be worked and recorded failed on its missing directory, state:\n%s", string(st))
	}

	interruptSelf(t)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the interrupt should end the run without an error, got %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the interrupt did not end the run")
	}
}

// --loopback and --listen are two answers to one question: the conflict is
// named before anything is resolved or served.
func TestCmdFactory_LoopbackConflictsWithAnExplicitListen(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	err := cmdFactory([]string{"--loopback", "--listen", "127.0.0.1:4010"})
	if err == nil || !strings.Contains(err.Error(), "--loopback") || !strings.Contains(err.Error(), "--listen") {
		t.Errorf("the conflict should name both flags, got %v", err)
	}
}

// A non-loopback bind without a token is refused before serving, naming the
// address and the ways a token may be supplied.
func TestCmdFactory_RefusesATokenlessNonLoopbackBind(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	t.Setenv(factory.TokenEnvVar, "")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	err := cmdFactory([]string{"--gateway", "http://gw:4000", "--listen", "0.0.0.0:4010"})
	if err == nil {
		t.Fatal("a tokenless non-loopback bind should be refused")
	}
	for _, want := range []string{"0.0.0.0:4010", "--api-token-file", factory.TokenEnvVar, "--api-token"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal should name %q, got %v", want, err)
		}
	}
}

// The API's token is resolved the daemon's way — the environment variable, a
// file, or the literal flag, two of which at once is a conflict — but over the
// work list API's own environment variable, not the daemon's.
func TestCmdFactory_TheAPITokenIsResolvedTheDaemonsWay(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")

	// The environment: a non-loopback bind with it gets past the refusal,
	// and the run ends on the gateway, not the token. Every interface on a
	// free port, so the bind cannot collide with a factory already
	// serving the default port on this machine.
	t.Setenv(factory.TokenEnvVar, "the-api-token")
	err := cmdFactory([]string{"--gateway", "http://127.0.0.1:1", "--listen", ":0", "--gateway-patience", "100ms"})
	if err == nil || !strings.Contains(err.Error(), "http://127.0.0.1:1") {
		t.Fatalf("a token from the environment should get past the refusal, got %v", err)
	}

	// A file: likewise.
	t.Setenv(factory.TokenEnvVar, "")
	tokenFile := filepath.Join(dir, "token")
	mustWrite(t, tokenFile, "the-api-token\n")
	err = cmdFactory([]string{"--gateway", "http://127.0.0.1:1", "--listen", ":0", "--gateway-patience", "100ms", "--api-token-file", tokenFile})
	if err == nil || !strings.Contains(err.Error(), "http://127.0.0.1:1") {
		t.Fatalf("a token from a file should get past the refusal, got %v", err)
	}

	// Two sources at once is a conflict.
	err = cmdFactory([]string{"--gateway", "http://127.0.0.1:1", "-l", "--gateway-patience", "100ms", "--api-token", "a", "--api-token-file", tokenFile})
	if err == nil || !strings.Contains(err.Error(), "--api-token") || !strings.Contains(err.Error(), "--api-token-file") {
		t.Fatalf("two token sources at once should be a conflict, got %v", err)
	}
}

// The .env beside the factory.yaml the run loaded fills the token the way
// the fleet file's does: the bind is past the refusal, and the run ends on
// the gateway. The config lives in a directory of its own, so passing can
// only mean the run read the .env next to factory.yaml — and removing it
// refuses again, because the working directory holds nothing.
func TestCmdFactory_TheEnvBesideFactoryConfigFeedsTheToken(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	t.Setenv(factory.TokenEnvVar, "")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	sub := filepath.Join(dir, "run")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(sub, "factory.yaml"), "harness: opencode\n")

	cfg := filepath.Join(sub, "factory.yaml")
	mustWrite(t, filepath.Join(sub, ".env"), factory.TokenEnvVar+"=from-env-file\n")
	err := cmdFactory([]string{"--gateway", "http://127.0.0.1:1", "--listen", ":0", "--gateway-patience", "100ms", "--factory-config", cfg})
	if err == nil || !strings.Contains(err.Error(), "http://127.0.0.1:1") {
		t.Fatalf("a token from the .env beside factory.yaml should get past the refusal, got %v", err)
	}

	// And it was that .env: without it nothing names a token, and the
	// bind is refused again.
	if err := os.Remove(filepath.Join(sub, ".env")); err != nil {
		t.Fatal(err)
	}
	err = cmdFactory([]string{"--gateway", "http://127.0.0.1:1", "--listen", ":0", "--gateway-patience", "100ms", "--factory-config", cfg})
	if err == nil || !strings.Contains(err.Error(), "refusing to serve") {
		t.Fatalf("with no .env anywhere the refusal should stand, got %v", err)
	}
}

// --loopback binds the work list API on loopback at the default port.
func TestFactoryListenAddr_LoopbackTakesTheDefaultLoopbackAddress(t *testing.T) {
	got, err := factoryListenAddr(factory.DefaultListen, false, true)
	if err != nil || got != factory.LoopbackListen {
		t.Errorf("--loopback should bind %q, got %q, %v", factory.LoopbackListen, got, err)
	}
}

// On loopback the work list API serves without a token: a caller needs
// nothing while the run works, the startup line names the address, and the
// clean interrupt takes the server down with the run, the state saved.
func TestCmdFactory_LoopbackServesTheWorkListWithoutAToken(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	t.Setenv(factory.TokenEnvVar, "")
	node := newRoutableNode(t, "qwen3-27b", true, 300)
	dir := t.TempDir()
	fleetFileIn(t, dir, "nodes:\n"+node.entry("gpu-box"))
	t.Chdir(dir)
	// The item's directory does not exist, so its launch fails on the
	// directory alone and no agent is run.
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: ./nowhere\n  model: org/m\n")

	srv, ln, err := newGatewayServer("", "127.0.0.1:0", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go srv.Serve(ln)

	// The banner goes to stdout; redirect it the way the gateway test does.
	stdout := filepath.Join(t.TempDir(), "stdout")
	f, err := os.Create(stdout)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = f
	t.Cleanup(func() {
		os.Stdout = old
		f.Close()
	})

	// A free loopback port rather than -l's default, so the test cannot
	// collide with a factory already serving 4010 on this machine.
	apiAddr := freeAddr(t)
	done := make(chan error, 1)
	go func() {
		done <- cmdFactory([]string{"--gateway", "http://" + ln.Addr().String(), "--listen", apiAddr})
	}()

	// The startup line names the address the work list answers on.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(stdout)
		if strings.Contains(string(data), "Work list on") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	data, _ := os.ReadFile(stdout)
	if !strings.Contains(string(data), "Work list on "+apiAddr) {
		t.Fatalf("the startup line should name the work list's address, got:\n%s", data)
	}
	// Stdout is redirected to a file, not a terminal, so the startup work
	// list is the plain tab-separated line spinloop work list prints off a
	// pipe: the item's id and its state, backlog before the run's first pass.
	if !strings.Contains(string(data), "a\tbacklog") {
		t.Fatalf("the startup output should carry the work list, item %q backlog, got:\n%s", "a", data)
	}

	// A tokenless caller reads the work list while the run works. By now the
	// run's first pass may have admitted the item — its directory does not
	// exist, so it is recorded failed — so the answer is checked for the
	// item, whatever state it has reached.
	resp, err := http.Get("http://" + apiAddr + "/v1/items")
	if err != nil {
		t.Fatalf("the work list API should answer on loopback: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"a"`) {
		t.Fatalf("a tokenless caller should read the work list, got %d: %s", resp.StatusCode, body)
	}

	interruptSelf(t)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the interrupt should end the run without an error, got %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the interrupt did not end the run")
	}

	// The server is down with the run, the state saved.
	if resp, err := http.Get("http://" + apiAddr + "/health"); err == nil {
		resp.Body.Close()
		t.Error("the interrupt should take the work list API down with the run")
	}
	if _, err := os.Stat("work.yaml.state.json"); err != nil {
		t.Errorf("the interrupt should leave the state saved: %v", err)
	}
}

// A restart's recovered state shows at startup: an item the state beside
// the file already records done shows done in the startup work list, not
// backlog.
func TestCmdFactory_StartupShowsARestartsRecoveredState(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	t.Setenv(factory.TokenEnvVar, "")
	node := newRoutableNode(t, "qwen3-27b", true, 300)
	dir := t.TempDir()
	fleetFileIn(t, dir, "nodes:\n"+node.entry("gpu-box"))
	t.Chdir(dir)
	// Item a is recorded done, so the run does not run it again. Item b is
	// backlog: the run admits it, and its directory does not exist, so its
	// launch fails on the directory alone and no agent is run.
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n"+
		"- id: b\n  instructions: do\n  dir: ./nowhere\n  model: org/m\n")
	if err := factory.SaveStateFile("work.yaml", map[string]factory.ItemState{
		"a": {State: factory.StateDone, EndedAt: "2026-01-01T00:00:00Z"},
	}); err != nil {
		t.Fatal(err)
	}

	srv, ln, err := newGatewayServer("", "127.0.0.1:0", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go srv.Serve(ln)

	stdout := filepath.Join(t.TempDir(), "stdout")
	f, err := os.Create(stdout)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = f
	t.Cleanup(func() {
		os.Stdout = old
		f.Close()
	})

	// A free loopback port rather than -l's default, so the test cannot
	// collide with a factory already serving 4010 on this machine.
	apiAddr := freeAddr(t)
	done := make(chan error, 1)
	go func() {
		done <- cmdFactory([]string{"--gateway", "http://" + ln.Addr().String(), "--listen", apiAddr})
	}()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(stdout)
		if strings.Contains(string(data), "Work list on") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	data, _ := os.ReadFile(stdout)
	if !strings.Contains(string(data), "a\tdone") {
		t.Errorf("the startup work list should show item %q's recorded state done, got:\n%s", "a", data)
	}
	if !strings.Contains(string(data), "b\tbacklog") {
		t.Errorf("the startup work list should show item %q with no record as backlog, got:\n%s", "b", data)
	}

	interruptSelf(t)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the interrupt should end the run without an error, got %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the interrupt did not end the run")
	}
}

// An unrecognised --dispatch stops the command before it works an item,
// naming the flag, the value, and the accepted set.
func TestCmdFactory_AnUnrecognisedDispatchBackendNamesIt(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	err := cmdFactory([]string{"--gateway", "http://gw:4000", "-l", "--dispatch", "vm"})
	if err == nil {
		t.Fatal("an unrecognised --dispatch should stop the command")
	}
	if !strings.Contains(err.Error(), "--dispatch") || !strings.Contains(err.Error(), "vm") ||
		!strings.Contains(err.Error(), "bare") || !strings.Contains(err.Error(), "docker") {
		t.Errorf("the failure should name the flag, the value, and the accepted set, got %v", err)
	}
	if _, err := os.Stat("work.yaml.state.json"); !os.IsNotExist(err) {
		t.Errorf("a run that worked no item records no state, got %v", err)
	}
}

// factory.yaml's dispatch: is the run's choice where --dispatch is not
// given: naming a value the command does not recognise stops it, naming
// factory.yaml's own field rather than the flag.
func TestCmdFactory_FactoryYamlDispatchIsUsedWhenFlagNotGiven(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	mustWrite(t, "factory.yaml", "dispatch: vm\n")
	err := cmdFactory([]string{"--gateway", "http://gw:4000", "-l"})
	if err == nil {
		t.Fatal("an unrecognised factory.yaml dispatch should stop the command")
	}
	if !strings.Contains(err.Error(), "factory.yaml") || !strings.Contains(err.Error(), "vm") {
		t.Errorf("the failure should name factory.yaml's own field and the value, got %v", err)
	}
}

// An explicit --dispatch wins over factory.yaml's dispatch:, even where
// factory.yaml names a value the command would otherwise refuse.
func TestCmdFactory_ExplicitDispatchFlagWinsOverFactoryYaml(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	mustWrite(t, "factory.yaml", "dispatch: vm\n")
	// bare, explicitly, reaches the (unreachable) gateway's own failure —
	// not factory.yaml's unrecognised value, which --dispatch bare never
	// consults.
	err := cmdFactory([]string{"--gateway", "http://127.0.0.1:1", "-l", "--gateway-patience", "100ms", "--dispatch", "bare"})
	if err == nil || !strings.Contains(err.Error(), "http://127.0.0.1:1") {
		t.Errorf("an explicit --dispatch should win over factory.yaml's, got %v", err)
	}
}

// --dispatch docker checks the daemon once, at startup: an unreachable one
// stops the command before it works an item, naming the fix.
func TestCmdFactory_DispatchDockerChecksTheDaemonAtStartup(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	// No `docker` on PATH stands in for a daemon that does not answer: both
	// are the docker backend's own reachability check failing before any
	// item is worked.
	t.Setenv("PATH", t.TempDir())
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	err := cmdFactory([]string{"--gateway", "http://gw:4000", "-l", "--dispatch", "docker"})
	if err == nil {
		t.Fatal("an unreachable docker daemon should stop the command")
	}
	if !strings.Contains(err.Error(), "docker") {
		t.Errorf("the failure should name the fix, got %v", err)
	}
	if _, err := os.Stat("work.yaml.state.json"); !os.IsNotExist(err) {
		t.Errorf("a run that worked no item records no state, got %v", err)
	}
}

// A factory.yaml whose env collides with the token's own variable stops
// the command before it works an item, whether the file is the default
// beside the items file or one --factory-config names.
func TestCmdFactory_FactoryYamlEnvCollisionNamesTheVariable(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	mustWrite(t, "factory.yaml", "env:\n  OPENAI_API_KEY: nope\n")
	err := cmdFactory([]string{"--gateway", "http://gw:4000", "-l"})
	if err == nil || !strings.Contains(err.Error(), "OPENAI_API_KEY") {
		t.Errorf("the failure should name the colliding variable, got %v", err)
	}
	if _, err := os.Stat("work.yaml.state.json"); !os.IsNotExist(err) {
		t.Errorf("a run that worked no item records no state, got %v", err)
	}
}

// --factory-config names a file read in preference to factory.yaml beside
// the items file.
func TestCmdFactory_FactoryConfigFlagOverridesTheDefault(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	mustWrite(t, "factory.yaml", "env:\n  OPENAI_API_KEY: nope\n")
	mustWrite(t, "other.yaml", "env:\n  FOO: bar\n")
	err := cmdFactory([]string{"--gateway", "http://127.0.0.1:1", "-l", "--gateway-patience", "100ms", "--factory-config", "other.yaml"})
	// The default factory.yaml's collision would have stopped the command
	// before it ever reached the gateway; reaching the (unreachable)
	// gateway's own failure instead shows the flag's file was the one read.
	if err == nil || !strings.Contains(err.Error(), "http://127.0.0.1:1") {
		t.Errorf("the flag's file should be read instead of the colliding default, got %v", err)
	}
}

// factory.yaml's own harness: is used where --harness is not given.
func TestCmdFactory_FactoryYamlHarnessIsUsedWhenFlagNotGiven(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	mustWrite(t, "factory.yaml", "harness: not-a-real-harness\n")
	err := cmdFactory([]string{"--gateway", "http://gw:4000", "-l"})
	if err == nil {
		t.Fatal("an unrecognised factory.yaml harness should stop the command")
	}
	if !strings.Contains(err.Error(), "not-a-real-harness") {
		t.Errorf("the failure should name factory.yaml's own value, got %v", err)
	}
}

// An explicit --harness wins over factory.yaml's harness:, even where
// factory.yaml names a value the command would otherwise refuse.
func TestCmdFactory_ExplicitHarnessFlagWinsOverFactoryYaml(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	mustWrite(t, "factory.yaml", "harness: not-a-real-harness\n")
	// opencode, explicitly, reaches the (unreachable) gateway's own
	// failure — not factory.yaml's unrecognised value, which an explicit
	// --harness never consults.
	err := cmdFactory([]string{"--gateway", "http://127.0.0.1:1", "-l", "--gateway-patience", "100ms", "--harness", "opencode"})
	if err == nil || !strings.Contains(err.Error(), "http://127.0.0.1:1") {
		t.Errorf("an explicit --harness should win over factory.yaml's, got %v", err)
	}
}

// --dispatch agentcore refuses to start where the project is missing or is not
// an AgentCore project: the check runs at startup, before any item is worked.
func TestCmdFactory_AgentcoreBackendRequiresAProject(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")

	err := cmdFactory([]string{"--gateway", "http://gw:4000", "-l", "--dispatch", "agentcore"})
	if err == nil {
		t.Fatal("an agentcore backend with no project should fail")
	}
	if !strings.Contains(err.Error(), "--dispatch-agentcore-project") {
		t.Errorf("the failure should name the project flag, got %v", err)
	}
	if _, err := os.Stat("work.yaml.state.json"); !os.IsNotExist(err) {
		t.Errorf("a run that worked no item records no state, got %v", err)
	}

	// A project that is not an AgentCore project is refused the same way.
	mustWrite(t, "not-a-project.txt", "x")
	err = cmdFactory([]string{"--gateway", "http://gw:4000", "-l", "--dispatch", "agentcore", "--dispatch-agentcore-project", "."})
	if err == nil {
		t.Fatal("an agentcore backend pointed at a non-project should fail")
	}
	if !strings.Contains(err.Error(), "agentcore/agentcore.json") {
		t.Errorf("the failure should name the markers, got %v", err)
	}
}

// --dispatch agentcore refuses to start where the harness to invoke is
// missing: the check runs at startup, before any item is worked.
func TestCmdFactory_AgentcoreBackendRequiresAHarnessName(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	if err := os.MkdirAll(filepath.Join(dir, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, "agentcore/agentcore.json", `{"name":"p"}`)

	err := cmdFactory([]string{"--gateway", "http://gw:4000", "-l", "--dispatch", "agentcore", "--dispatch-agentcore-project", "."})
	if err == nil {
		t.Fatal("an agentcore backend with no harness name should fail")
	}
	if !strings.Contains(err.Error(), "--dispatch-agentcore-harness") {
		t.Errorf("the failure should name the harness flag, got %v", err)
	}
}

// --dispatch agentcore with the local workspace store is refused at
// startup: the session cannot reach a directory on the factory host,
// and the refusal names the field and the fix — whether the local store
// was stated or merely defaulted.
func TestCmdFactory_AgentcoreBackendRefusesTheLocalWorkspaceStore(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	if err := os.MkdirAll(filepath.Join(dir, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, "agentcore/agentcore.json", `{"name":"p"}`)
	if err := os.MkdirAll(filepath.Join(dir, "agentcore", ".cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, "agentcore/.cli/deployed-state.json", `{"targets":{"default":{"stackArn":"arn:aws:cloudformation:us-east-1:123456789012:stack/AgentCore-p-default/abc"}}}`)

	for _, tc := range []struct{ name, factory string }{
		{"the defaulted local store", ""},
		{"the explicit local store", "workspace:\n  store: local\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.factory == "" {
				if err := os.Remove("factory.yaml"); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			} else {
				mustWrite(t, "factory.yaml", tc.factory)
			}
			err := cmdFactory([]string{"--gateway", "http://gw:4000", "-l", "--dispatch", "agentcore",
				"--dispatch-agentcore-project", ".", "--dispatch-agentcore-harness", "my-harness"})
			if err == nil {
				t.Fatal("an agentcore backend on the local store should be refused")
			}
			for _, want := range []string{"workspace.store", "workspace.bucket", "s3"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal %v does not name %q", err, want)
				}
			}
		})
	}
}

// factory.yaml's dispatch-agentcore-project and dispatch-agentcore-harness are the
// run's choice where the flags are not given: a run pointed at a valid, deployed
// project gets past the backend's own checks and stops at the gateway instead.
func TestCmdFactory_FactoryYamlAgentcoreFieldsAreUsedWhenFlagsNotGiven(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	if err := os.MkdirAll(filepath.Join(dir, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, "agentcore/agentcore.json", `{"name":"p"}`)
	// A recorded deployment: the backend's startup check reads the project's
	// deployed state before any item is worked.
	if err := os.MkdirAll(filepath.Join(dir, "agentcore", ".cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, "agentcore/.cli/deployed-state.json", `{"targets":{"default":{"stackArn":"arn:aws:cloudformation:us-east-1:123456789012:stack/AgentCore-p-default/abc"}}}`)
	mustWrite(t, "factory.yaml", "dispatch: agentcore\ndispatch-agentcore-project: .\ndispatch-agentcore-harness: my-harness\n")

	// The backend's own checks pass (project exists and is an AgentCore
	// project; the harness name is set; the project is deployed), so the run
	// stops at the unreachable gateway — naming it, not the backend.
	err := cmdFactory([]string{"--gateway", "http://127.0.0.1:1", "-l", "--gateway-patience", "100ms"})
	if err == nil {
		t.Fatal("an unreachable gateway should stop the run")
	}
	if strings.Contains(err.Error(), "--dispatch-agentcore-project") || strings.Contains(err.Error(), "agentcore/agentcore.json") {
		t.Errorf("the failure should not come from the backend's own checks, got %v", err)
	}
}

// --dispatch agentcore refuses to start where the project has never been
// deployed: the check runs at startup, before any item is worked, naming the
// deploy that puts one there.
func TestCmdFactory_AgentcoreBackendRequiresADeployedProject(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	if err := os.MkdirAll(filepath.Join(dir, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, "agentcore/agentcore.json", `{"name":"p"}`)

	err := cmdFactory([]string{"--gateway", "http://gw:4000", "-l", "--dispatch", "agentcore", "--dispatch-agentcore-project", ".", "--dispatch-agentcore-harness", "strands"})
	if err == nil {
		t.Fatal("an agentcore backend pointed at an undeployed project should fail")
	}
	if !strings.Contains(err.Error(), "deployed-state.json") || !strings.Contains(err.Error(), "agentcore deploy") {
		t.Errorf("the failure should name the deployed state and the deploy, got %v", err)
	}
}

// An explicit --dispatch-agentcore-project wins over factory.yaml's, the way an
// explicit --dispatch wins over factory.yaml's dispatch:.
func TestCmdFactory_ExplicitAgentcoreFlagWinsOverFactoryYaml(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	if err := os.MkdirAll(filepath.Join(dir, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, "agentcore/agentcore.json", `{"name":"p"}`)
	mustWrite(t, "factory.yaml", "dispatch: agentcore\ndispatch-agentcore-project: .\ndispatch-agentcore-harness: my-harness\n")

	// An explicit --dispatch-agentcore-project pointing at a non-project wins
	// over factory.yaml's — and refuses at the backend's own check.
	err := cmdFactory([]string{"--gateway", "http://gw:4000", "-l", "--dispatch-agentcore-project", "not-a-project"})
	if err == nil {
		t.Fatal("an explicit --dispatch-agentcore-project pointing at a non-project should fail")
	}
	if !strings.Contains(err.Error(), "not-a-project") && !strings.Contains(err.Error(), "agentcore/agentcore.json") {
		t.Errorf("the failure should come from the explicit project, got %v", err)
	}
}

// The run's pace: --concurrency's total wins over harness.yaml's
// concurrency total the way --harness and --dispatch win over their fields,
// and the section's per-tag limits stand whatever the flag says.
func TestResolveConcurrency_TheFlagWinsOverTheSectionsTotal(t *testing.T) {
	limits, err := resolveConcurrency(factory.FactoryConfig{
		Concurrency: &factory.Concurrency{
			Total: intPtr(5),
			Tags:  map[string]int{"gpu=a100": 2},
		},
	}, 2, true)
	if err != nil {
		t.Fatal(err)
	}
	if limits == nil || limits.Total == nil || *limits.Total != 2 {
		t.Errorf("the flag's total should win, got %+v", limits)
	}
	if limits.Tags["gpu=a100"] != 2 {
		t.Errorf("the section's per-tag limits should stand, got %+v", limits.Tags)
	}
}

// Where the flag is absent, harness.yaml's concurrency total stands.
func TestResolveConcurrency_TheSectionsTotalStandsWhereTheFlagIsAbsent(t *testing.T) {
	limits, err := resolveConcurrency(factory.FactoryConfig{
		Concurrency: &factory.Concurrency{Total: intPtr(5)},
	}, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if limits == nil || limits.Total == nil || *limits.Total != 5 {
		t.Errorf("the section's total should stand, got %+v", limits)
	}
}

// The flag with no section is the whole limit; no section and no flag is no
// limit at all.
func TestResolveConcurrency_TheFlagAloneAndNothing(t *testing.T) {
	limits, err := resolveConcurrency(factory.FactoryConfig{}, 3, true)
	if err != nil || limits == nil || limits.Total == nil || *limits.Total != 3 {
		t.Errorf("the flag alone is the limit, got %+v (%v)", limits, err)
	}
	limits, err = resolveConcurrency(factory.FactoryConfig{}, 0, false)
	if err != nil || limits != nil {
		t.Errorf("no section and no flag is no limit, got %+v (%v)", limits, err)
	}
}

// A total the run cannot honour is refused, naming the flag, before an item
// is worked.
func TestResolveConcurrency_ARefusedTotalIsNamed(t *testing.T) {
	_, err := resolveConcurrency(factory.FactoryConfig{}, 0, true)
	if err == nil || !strings.Contains(err.Error(), "--concurrency") {
		t.Errorf("a non-positive total should be refused naming the flag, got %v", err)
	}
}

// The run's patience with an outage: the flag wins over factory.yaml's
// field, the field stands where the flag is absent, neither declares one
// means wait indefinitely, and a negative flag is refused naming it.
func TestResolveGatewayPatience_TheFlagWinsOverTheFile(t *testing.T) {
	hc := factory.FactoryConfig{GatewayPatience: "10m"}
	if got, err := resolveGatewayPatience(hc, 30*time.Second, true); err != nil || got != 30*time.Second {
		t.Errorf("the flag wins, got %v (%v)", got, err)
	}
	if got, err := resolveGatewayPatience(hc, 0, false); err != nil || got != 10*time.Minute {
		t.Errorf("the file's patience stands where the flag is absent, got %v (%v)", got, err)
	}
	if got, err := resolveGatewayPatience(factory.FactoryConfig{}, 0, false); err != nil || got != 0 {
		t.Errorf("neither declares a patience: wait indefinitely, got %v (%v)", got, err)
	}
	if _, err := resolveGatewayPatience(factory.FactoryConfig{}, -time.Second, true); err == nil || !strings.Contains(err.Error(), "--gateway-patience") {
		t.Errorf("a negative flag is refused naming it, got %v", err)
	}
}

func intPtr(n int) *int { return &n }

// The factory verifies a bucket, it does not raise one: an s3 store the
// identity cannot work — here a denied s3:GetObject on the items'
// prefix — refuses at startup with the missing grant named, before an
// item is admitted to a run that could only fail it. Creation is
// 'runtime deploy's under create-if-not-exists, never a backlog's.
func TestCmdFactory_S3StoreRefusedWhenAccessCannotBeProven(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	mustWrite(t, "factory.yaml", "workspace:\n  store: s3\n  bucket: ws-bucket\n")

	orig := verifyWorkspaceStore
	t.Cleanup(func() { verifyWorkspaceStore = orig })
	asked := false
	verifyWorkspaceStore = func(store workspace.Store) error {
		asked = true
		if _, ok := store.(*workspace.S3Store); !ok {
			return errors.New("the probe should have been asked of the s3 store")
		}
		return errors.New(`the workspace bucket "ws-bucket" refuses reads: the factory's identity needs s3:GetObject on arn:aws:s3:::ws-bucket/workspaces/*`)
	}
	err := cmdFactory([]string{"--gateway", "http://gw:4000", "-l"})
	if err == nil {
		t.Fatal("an unworkable s3 store should refuse the run at startup")
	}
	if !asked {
		t.Error("the store was never asked whether it was ready")
	}
	for _, want := range []string{"s3:GetObject", "ws-bucket"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal should name %q: %v", want, err)
		}
	}
}

// The agentcore harness asks for the one model it was deployed with,
// and factory.yaml's model is the run's only word on which that is: a
// run without it is refused at startup rather than guessing per item —
// the guess is a silent misroute.
func TestCmdFactory_AgentcoreBackendRequiresTheHarnessModel(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n  model: org/m\n")
	mustWrite(t, "factory.yaml", "workspace:\n  store: s3\n  bucket: ws\n")
	if err := os.MkdirAll(filepath.Join(dir, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, "agentcore/agentcore.json", `{"name":"p"}`)
	if err := os.MkdirAll(filepath.Join(dir, "agentcore", ".cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, "agentcore/.cli/deployed-state.json", `{"targets":{"default":{"stackArn":"arn:aws:cloudformation:us-east-1:123456789012:stack/AgentCore-p-default/abc"}}}`)

	err := cmdFactory([]string{"--gateway", "http://gw:4000", "-l", "--dispatch", "agentcore",
		"--dispatch-agentcore-project", ".", "--dispatch-agentcore-harness", "my-harness"})
	if err == nil {
		t.Fatal("an agentcore run with no model in factory.yaml should be refused")
	}
	for _, want := range []string{"model", "factory.yaml"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal should name %q: %v", want, err)
		}
	}
}

// An item that names no model runs the run's default — and names none
// with the file naming none is refused at the gate, the refusal naming
// both places the operator can fix it.
func TestCmdFactory_ModellessItemNeedsAModelSomewhere(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "the-token")
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  instructions: do\n  dir: .\n")

	// No default: the gate refuses, naming the item and the fix.
	err := cmdFactory([]string{"--gateway", "http://gw:4000", "-l"})
	if err == nil {
		t.Fatal("an item with no model and no default should be refused at startup")
	}
	for _, want := range []string{`"a"`, "model", "factory.yaml"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal should name %q: %v", want, err)
		}
	}
}
