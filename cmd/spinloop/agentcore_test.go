package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stubAgentcoreSeams wires the deploy seams to hermetic fakes: no AWS, no
// CLI, no network. It returns a pointer to the recorded invocations.
func stubAgentcoreSeams(t *testing.T) *[][]string {
	t.Helper()
	var calls [][]string

	origStep, origCapture := runAgentcoreStep, runAgentcoreCapture
	t.Cleanup(func() {
		runAgentcoreStep, runAgentcoreCapture = origStep, origCapture
	})

	runAgentcoreStep = func(_ string, args []string) error {
		calls = append(calls, args)
		return nil
	}
	runAgentcoreCapture = func(_ string, _ []string) (string, error) {
		return `{"harnesses":[{"name":"strands","arn":"arn:aws:bedrock-agentcore:us-east-1:123456789012:harness/strands-abc123"}]}`, nil
	}
	return &calls
}

// agentcoreProject writes a directory carrying the registry marker, so
// ValidateProject accepts it.
func agentcoreProject(t *testing.T) string {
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

func TestAgentcoreDeploy_HappyPath(t *testing.T) {
	calls := stubAgentcoreSeams(t)
	dir := agentcoreProject(t)

	stdout := captureStdout(t, func() {
		if err := runAgentcoreDeploy(dir, "strands", "global.anthropic.claude-opus-5-5", "", "", 0, 0, 0); err != nil {
			t.Fatalf("runAgentcoreDeploy: %v", err)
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
	if !strings.Contains(stdout, "arn:aws:bedrock-agentcore:us-east-1:123456789012:harness/strands-abc123") {
		t.Errorf("output missing the ARN:\n%s", stdout)
	}
}

func TestAgentcoreDeploy_PassesEverythingThrough(t *testing.T) {
	calls := stubAgentcoreSeams(t)
	dir := agentcoreProject(t)

	captureStdout(t, func() {
		if err := runAgentcoreDeploy(dir, "strands", "global.anthropic.claude-opus-5-5", "You are a helpful assistant.", `[{"url":"https://github.com/anthropics/skills.git","path":"skills/docx"}]`, 15, 20000, 300); err != nil {
			t.Fatalf("runAgentcoreDeploy: %v", err)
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

func TestAgentcoreDeploy_RequiresProject(t *testing.T) {
	if err := runAgentcoreDeploy("", "strands", "m", "", "", 0, 0, 0); err == nil {
		t.Error("deploy with no project should fail")
	}
}

func TestAgentcoreDeploy_RejectsNonProject(t *testing.T) {
	dir := t.TempDir() // no agentcore markers
	err := runAgentcoreDeploy(dir, "strands", "m", "", "", 0, 0, 0)
	if err == nil {
		t.Fatal("deploy into a non-project directory should fail")
	}
	if !strings.Contains(err.Error(), "agentcore/agentcore.json") {
		t.Errorf("error should name the markers: %v", err)
	}
}

func TestAgentcoreDeploy_RejectsBadName(t *testing.T) {
	dir := agentcoreProject(t)
	for _, name := range []string{"", "1bad", "has-dash", "with space"} {
		if err := runAgentcoreDeploy(dir, name, "m", "", "", 0, 0, 0); err == nil {
			t.Errorf("name %q should be rejected", name)
		}
	}
}

func TestAgentcoreDeploy_RequiresModel(t *testing.T) {
	dir := agentcoreProject(t)
	err := runAgentcoreDeploy(dir, "strands", "", "", "", 0, 0, 0)
	if err == nil {
		t.Error("deploy without a model should fail")
	}
	if !strings.Contains(err.Error(), "--model") {
		t.Errorf("error should name the flag: %v", err)
	}
}

func TestAgentcoreDeploy_RejectsBadSkills(t *testing.T) {
	stubAgentcoreSeams(t)
	dir := agentcoreProject(t)
	err := runAgentcoreDeploy(dir, "strands", "m", "", "not json", 0, 0, 0)
	if err == nil {
		t.Error("deploy with a non-JSON skills string should fail")
	}
	if !strings.Contains(err.Error(), "--skills") {
		t.Errorf("error should name the flag: %v", err)
	}
}

func TestAgentcoreDeploy_CLIFailureSurfaces(t *testing.T) {
	origStep := runAgentcoreStep
	t.Cleanup(func() { runAgentcoreStep = origStep })
	runAgentcoreStep = func(_ string, _ []string) error {
		return os.ErrNotExist
	}
	dir := agentcoreProject(t)
	if err := runAgentcoreDeploy(dir, "strands", "m", "", "", 0, 0, 0); err == nil {
		t.Error("deploy with a failing CLI should fail")
	}
}

func TestAgentcoreDeploy_MissingARNIsNotAnError(t *testing.T) {
	origCapture := runAgentcoreCapture
	t.Cleanup(func() { runAgentcoreCapture = origCapture })
	runAgentcoreStep = func(_ string, _ []string) error { return nil }
	runAgentcoreCapture = func(_ string, _ []string) (string, error) {
		return "not json", nil
	}
	dir := agentcoreProject(t)

	stdout := captureStdout(t, func() {
		if err := runAgentcoreDeploy(dir, "strands", "m", "", "", 0, 0, 0); err != nil {
			t.Fatalf("runAgentcoreDeploy: %v", err)
		}
	})
	if strings.Contains(stdout, "ARN:") {
		t.Errorf("no ARN should be reported when status is unreadable:\n%s", stdout)
	}
}

// A bare `agentcore` shows the group's help and deploys nothing; a first
// word that is not a subcommand is the unknown-subcommand error.
func TestAgentcoreGroupDoesNotDeploy(t *testing.T) {
	isolateConfig(t)
	calls := stubAgentcoreSeams(t)

	out, err := rootExec(t, "agentcore")
	if err != nil {
		t.Fatalf("bare agentcore: %v", err)
	}
	if !strings.Contains(out, "Available Commands") {
		t.Errorf("bare agentcore should list its subcommands:\n%s", out)
	}
	if len(*calls) != 0 {
		t.Errorf("a bare agentcore should not invoke the CLI, got %v", *calls)
	}

	if _, err := rootExec(t, "agentcore", "nope"); err == nil ||
		!strings.Contains(err.Error(), `unknown command "nope" for "spinloop agentcore"`) {
		t.Errorf("agentcore nope: error = %v, want the unknown-subcommand error", err)
	}
	if len(*calls) != 0 {
		t.Errorf("an unknown agentcore subcommand should not invoke the CLI, got %v", *calls)
	}
}
