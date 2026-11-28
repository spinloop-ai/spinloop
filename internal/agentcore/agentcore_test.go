package agentcore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateProject_RequiresDir(t *testing.T) {
	if err := ValidateProject(""); err == nil {
		t.Error("ValidateProject with no dir should fail")
	}
}

func TestValidateProject_MissingDir(t *testing.T) {
	if err := ValidateProject(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Error("ValidateProject with a missing directory should fail")
	}
}

func TestValidateProject_NotADirectory(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateProject(file); err == nil {
		t.Error("ValidateProject with a file should fail")
	}
}

func TestValidateProject_NotAProject(t *testing.T) {
	dir := t.TempDir()
	err := ValidateProject(dir)
	if err == nil {
		t.Fatal("ValidateProject with a non-project directory should fail")
	}
	if !strings.Contains(err.Error(), "agentcore/agentcore.json") {
		t.Errorf("error should name the markers: %v", err)
	}
}

func TestValidateProject_RegistryMarker(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agentcore", "agentcore.json"), []byte(`{"name":"p"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateProject(dir); err != nil {
		t.Errorf("ValidateProject: %v", err)
	}
}

func TestValidateProject_PyprojectMarker(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pyproject.toml"), []byte("[project]\nname = \"p\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateProject(dir); err != nil {
		t.Errorf("ValidateProject: %v", err)
	}
}

func TestAddHarnessArgs_Minimal(t *testing.T) {
	args, err := AddHarnessArgs(AddHarnessOptions{Name: "strands", Model: "global.anthropic.claude-opus-5-5"})
	if err != nil {
		t.Fatalf("AddHarnessArgs: %v", err)
	}
	want := []string{"add", "harness", "--name", "strands", "--model", `{"provider":"bedrock","modelId":"global.anthropic.claude-opus-5-5"}`}
	if strings.Join(args, " ") != strings.Join(want, " ") {
		t.Errorf("args = %v, want %v", args, want)
	}
}

func TestAddHarnessArgs_Everything(t *testing.T) {
	args, err := AddHarnessArgs(AddHarnessOptions{
		Name:           "strands",
		Model:          "global.anthropic.claude-opus-5-5",
		Instructions:   "You are a helpful assistant.",
		Skills:         `[{"url":"https://github.com/anthropics/skills.git","path":"skills/docx"}]`,
		MaxIterations:  15,
		MaxTokens:      20000,
		TimeoutSeconds: 300,
	})
	if err != nil {
		t.Fatalf("AddHarnessArgs: %v", err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--name strands",
		"--system-prompt You are a helpful assistant.",
		"--skills",
		"--max-iterations 15",
		"--max-tokens 20000",
		"--timeout-seconds 300",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("args missing %q:\n%s", want, joined)
		}
	}
}

func TestAddHarnessArgs_RequiresNameAndModel(t *testing.T) {
	if _, err := AddHarnessArgs(AddHarnessOptions{Model: "m"}); err == nil {
		t.Error("AddHarnessArgs without a name should fail")
	}
	if _, err := AddHarnessArgs(AddHarnessOptions{Name: "n"}); err == nil {
		t.Error("AddHarnessArgs without a model should fail")
	}
}

func TestAddHarnessArgs_RejectsBadSkills(t *testing.T) {
	_, err := AddHarnessArgs(AddHarnessOptions{
		Name:   "strands",
		Model:  "m",
		Skills: "not json",
	})
	if err == nil {
		t.Error("AddHarnessArgs with a non-JSON skills string should fail")
	}
	if !strings.Contains(err.Error(), "--skills") {
		t.Errorf("error should name the flag: %v", err)
	}
}

func TestAddHarnessArgs_NoKeyInModelConfig(t *testing.T) {
	args, err := AddHarnessArgs(AddHarnessOptions{Name: "strands", Model: "m"})
	if err != nil {
		t.Fatalf("AddHarnessArgs: %v", err)
	}
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "apiKey") || strings.Contains(joined, "api-key") {
		t.Errorf("the deploy never carries a key: %s", joined)
	}
}

func TestFindHarnessARN_FindsARN(t *testing.T) {
	doc := map[string]any{
		"harnesses": []any{
			map[string]any{"name": "strands", "arn": "arn:aws:bedrock-agentcore:us-east-1:123456789012:harness/strands-abc123"},
		},
	}
	if got := FindHarnessARN(doc, "strands"); got != "arn:aws:bedrock-agentcore:us-east-1:123456789012:harness/strands-abc123" {
		t.Errorf("ARN = %q", got)
	}
}

func TestFindHarnessARN_SkipsNonMatchingHarness(t *testing.T) {
	doc := map[string]any{
		"harnesses": []any{
			map[string]any{"name": "other", "arn": "arn:aws:bedrock-agentcore:us-east-1:123456789012:harness/other-abc123"},
		},
	}
	if got := FindHarnessARN(doc, "strands"); got != "" {
		t.Errorf("ARN = %q, want empty (no matching harness)", got)
	}
}

func TestFindHarnessARN_EmptyDocument(t *testing.T) {
	if got := FindHarnessARN(map[string]any{}, "strands"); got != "" {
		t.Errorf("ARN = %q, want empty", got)
	}
}
