package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stubRuntimeSeams wires the deploy seams to hermetic fakes: no AWS, no
// CLI, no network. It returns a pointer to the recorded invocations.
func stubRuntimeSeams(t *testing.T) *[][]string {
	t.Helper()
	var calls [][]string

	origStep, origCapture := runRuntimeStep, runRuntimeCapture
	t.Cleanup(func() {
		runRuntimeStep, runRuntimeCapture = origStep, origCapture
	})

	runRuntimeStep = func(_ string, args []string) error {
		calls = append(calls, args)
		return nil
	}
	runRuntimeCapture = func(_ string, _ []string) (string, error) {
		return `{"harnesses":[{"name":"strands","arn":"arn:aws:bedrock-agentcore:us-east-1:1:harness/strands-abc123"}]}`, nil
	}
	return &calls
}

// runtimeProject writes a directory carrying the registry marker, so
// ValidateProject accepts it.
func runtimeProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agentcore", "agentcore.json"), []byte(`{"name":"p"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRuntimeDeploy_HappyPath(t *testing.T) {
	calls := stubRuntimeSeams(t)
	dir := runtimeProject(t)

	stdout := captureStdout(t, func() {
		if err := runRuntimeDeploy(dir, "strands", "global.anthropic.claude-opus-5-5", "", "", 0, 0, 0); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})

	if len(*calls) != 2 {
		t.Fatalf("CLI invocations = %d, want 2 (add harness, deploy): %v", len(*calls), *calls)
	}
	add := strings.Join((*calls)[0], " ")
	if !strings.Contains(add, "add harness --name strands --model") {
		t.Errorf("add invocation = %q", add)
	}
	if !strings.Contains(add, `"provider":"bedrock"`) || !strings.Contains(add, `"modelId":"global.anthropic.claude-opus-5-5"`) {
		t.Errorf("add invocation should carry the bedrock model config: %q", add)
	}
	if (*calls)[1][0] != "deploy" {
		t.Errorf("second invocation = %v, want deploy", (*calls)[1])
	}
	// No key of any kind is passed to the CLI.
	for _, call := range *calls {
		if strings.Contains(strings.Join(call, " "), "api-key") || strings.Contains(strings.Join(call, " "), "apiKey") {
			t.Errorf("invocation carries a key: %v", call)
		}
	}
	if !strings.Contains(stdout, "Deployed harness \"strands\"") {
		t.Errorf("output missing the deployed-harness line:\n%s", stdout)
	}
	if !strings.Contains(stdout, "--dispatch-agentcore-harness strands") {
		t.Errorf("output missing the dispatch guidance:\n%s", stdout)
	}
	if !strings.Contains(stdout, "arn:aws:bedrock-agentcore:us-east-1:1:harness/strands-abc123") {
		t.Errorf("output missing the ARN:\n%s", stdout)
	}
}

func TestRuntimeDeploy_PassesEverythingThrough(t *testing.T) {
	calls := stubRuntimeSeams(t)
	dir := runtimeProject(t)

	captureStdout(t, func() {
		if err := runRuntimeDeploy(dir, "strands", "global.anthropic.claude-opus-5-5", "You are a helpful assistant.", `[{"url":"https://github.com/anthropics/skills.git","path":"skills/docx"}]`, 15, 20000, 300); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	joined := strings.Join((*calls)[0], " ")
	for _, want := range []string{
		"--system-prompt You are a helpful assistant.",
		"--skills",
		"--max-iterations 15",
		"--max-tokens 20000",
		"--timeout-seconds 300",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("add invocation missing %q:\n%s", want, joined)
		}
	}
}

func TestRuntimeDeploy_RequiresProject(t *testing.T) {
	if err := runRuntimeDeploy("", "strands", "m", "", "", 0, 0, 0); err == nil {
		t.Error("deploy with no project should fail")
	}
}

func TestRuntimeDeploy_RejectsNonProject(t *testing.T) {
	dir := t.TempDir() // no agentcore markers
	err := runRuntimeDeploy(dir, "strands", "m", "", "", 0, 0, 0)
	if err == nil {
		t.Fatal("deploy into a non-project directory should fail")
	}
	if !strings.Contains(err.Error(), "agentcore/agentcore.json") {
		t.Errorf("error should name the markers: %v", err)
	}
}

func TestRuntimeDeploy_RejectsBadName(t *testing.T) {
	dir := runtimeProject(t)
	for _, name := range []string{"", "1bad", "has-dash", "with space"} {
		if err := runRuntimeDeploy(dir, name, "m", "", "", 0, 0, 0); err == nil {
			t.Errorf("name %q should be rejected", name)
		}
	}
}

func TestRuntimeDeploy_RequiresModel(t *testing.T) {
	dir := runtimeProject(t)
	err := runRuntimeDeploy(dir, "strands", "", "", "", 0, 0, 0)
	if err == nil {
		t.Error("deploy without a model should fail")
	}
	if !strings.Contains(err.Error(), "--model") {
		t.Errorf("error should name the flag: %v", err)
	}
}

func TestRuntimeDeploy_RejectsBadSkills(t *testing.T) {
	stubRuntimeSeams(t)
	dir := runtimeProject(t)
	err := runRuntimeDeploy(dir, "strands", "m", "", "not json", 0, 0, 0)
	if err == nil {
		t.Error("deploy with a non-JSON skills string should fail")
	}
	if !strings.Contains(err.Error(), "--skills") {
		t.Errorf("error should name the flag: %v", err)
	}
}

func TestRuntimeDeploy_CLIFailureSurfaces(t *testing.T) {
	origStep := runRuntimeStep
	t.Cleanup(func() { runRuntimeStep = origStep })
	runRuntimeStep = func(_ string, _ []string) error {
		return os.ErrNotExist
	}
	dir := runtimeProject(t)
	if err := runRuntimeDeploy(dir, "strands", "m", "", "", 0, 0, 0); err == nil {
		t.Error("deploy with a failing CLI should fail")
	}
}

func TestRuntimeDeploy_MissingARNIsNotAnError(t *testing.T) {
	origCapture := runRuntimeCapture
	t.Cleanup(func() { runRuntimeCapture = origCapture })
	runRuntimeStep = func(_ string, _ []string) error { return nil }
	runRuntimeCapture = func(_ string, _ []string) (string, error) {
		return "not json", nil
	}
	dir := runtimeProject(t)

	stdout := captureStdout(t, func() {
		if err := runRuntimeDeploy(dir, "strands", "m", "", "", 0, 0, 0); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	if strings.Contains(stdout, "ARN:") {
		t.Errorf("no ARN should be reported when status is unreadable:\n%s", stdout)
	}
}

// A bare `runtime` shows the group's help and deploys nothing; a first
// word that is not a subcommand is the unknown-subcommand error.
func TestRuntimeGroupDoesNotDeploy(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeSeams(t)

	out, err := rootExec(t, "runtime")
	if err != nil {
		t.Fatalf("bare runtime: %v", err)
	}
	if !strings.Contains(out, "Available Commands") {
		t.Errorf("bare runtime should list its subcommands:\n%s", out)
	}
	if len(*calls) != 0 {
		t.Errorf("a bare runtime should not invoke the CLI, got %v", *calls)
	}

	if _, err := rootExec(t, "runtime", "nope"); err == nil ||
		!strings.Contains(err.Error(), `unknown command "nope" for "spinloop runtime"`) {
		t.Errorf("runtime nope: error = %v, want the unknown-subcommand error", err)
	}
	if len(*calls) != 0 {
		t.Errorf("an unknown runtime subcommand should not invoke the CLI, got %v", *calls)
	}
}

// runtime init prints the getting-started instructions and deploys nothing.
func TestRuntimeInit_PrintsInstructions(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeSeams(t)

	out, err := rootExec(t, "runtime", "init")
	if err != nil {
		t.Fatalf("runtime init: %v", err)
	}
	for _, want := range []string{
		"npm install -g @aws/agentcore",
		"agentcore create --name myproject --template empty",
		"spinloop runtime deploy --project . --name strands",
		"agentcore status --json",
		"spinloop orchestrator --dispatch agentcore",
		"--dispatch-agentcore .",
		"--dispatch-agentcore-harness strands",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("runtime init missing %q:\n%s", want, out)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("runtime init should not invoke the CLI, got %v", *calls)
	}
}

func TestRuntimeInit_RejectsPositionalArgs(t *testing.T) {
	isolateConfig(t)
	if _, err := rootExec(t, "runtime", "init", "anything"); err == nil {
		t.Error("runtime init should reject positional arguments")
	}
}
