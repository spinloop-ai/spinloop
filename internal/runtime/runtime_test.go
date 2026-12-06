package runtime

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

func TestProjectHarnessExists(t *testing.T) {
	dir := t.TempDir()
	// No registry at all: no harness — the add that follows surfaces the
	// CLI's own error where there is one.
	if ProjectHarnessExists(dir, "strands") {
		t.Error("a project with no registry should read as carrying no harness")
	}
	if err := os.MkdirAll(filepath.Join(dir, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := filepath.Join(dir, "agentcore", "agentcore.json")
	// A registry that does not parse: no harness, for the same reason.
	if err := os.WriteFile(spec, []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ProjectHarnessExists(dir, "strands") {
		t.Error("an unparsable registry should read as carrying no harness")
	}
	// The registry carries the harness.
	if err := os.WriteFile(spec, []byte(`{"name":"p","version":2,"harnesses":[{"name":"strands","path":"app/strands"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if !ProjectHarnessExists(dir, "strands") {
		t.Error("a registry carrying the harness should report it")
	}
	if ProjectHarnessExists(dir, "other") {
		t.Error("a registry not carrying the name should not report it")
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
	args, err := AddHarnessArgs(AddHarnessOptions{Name: "strands", Model: "qwen3.6-27b", GatewayURL: "https://abc123.lambda-url.us-east-1.on.aws", CredentialArn: "arn:aws:bedrock-agentcore:us-east-1:1:token-vault/default/apikeycredentialprovider/strands-gateway"})
	if err != nil {
		t.Fatalf("AddHarnessArgs: %v", err)
	}
	want := []string{"add", "harness", "--name", "strands", "--model", `{"provider":"lite_llm","modelId":"qwen3.6-27b","apiBase":"https://abc123.lambda-url.us-east-1.on.aws","apiKeyArn":"arn:aws:bedrock-agentcore:us-east-1:1:token-vault/default/apikeycredentialprovider/strands-gateway"}`, "--memory", `{"mode":"managed"}`}
	if strings.Join(args, " ") != strings.Join(want, " ") {
		t.Errorf("args = %v, want %v", args, want)
	}
}

func TestAddHarnessArgs_MemoryOff(t *testing.T) {
	args, err := AddHarnessArgs(AddHarnessOptions{Name: "strands", Model: "m", GatewayURL: "https://gateway.example", CredentialArn: "arn:aws:bedrock-agentcore:us-east-1:1:token-vault/default/apikeycredentialprovider/strands-gateway", Memory: "off"})
	if err != nil {
		t.Fatalf("AddHarnessArgs: %v", err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, `--memory {"mode":"disabled"}`) {
		t.Errorf("args should carry the disabled memory config: %s", joined)
	}
	if strings.Contains(joined, `"mode":"managed"`) {
		t.Errorf("args should not carry the managed memory config: %s", joined)
	}
}

func TestAddHarnessArgs_RejectsBadMemory(t *testing.T) {
	_, err := AddHarnessArgs(AddHarnessOptions{Name: "strands", Model: "m", GatewayURL: "https://gateway.example", CredentialArn: "arn:aws:bedrock-agentcore:us-east-1:1:token-vault/default/apikeycredentialprovider/strands-gateway", Memory: "maybe"})
	if err == nil {
		t.Error("AddHarnessArgs with an invalid memory value should fail")
	}
	if !strings.Contains(err.Error(), "--memory") {
		t.Errorf("error should name the flag: %v", err)
	}
}

func TestAddHarnessArgs_Everything(t *testing.T) {
	args, err := AddHarnessArgs(AddHarnessOptions{
		Name:           "strands",
		Model:          "qwen3.6-27b",
		GatewayURL:     "https://abc123.lambda-url.us-east-1.on.aws",
		CredentialArn:  "arn:aws:bedrock-agentcore:us-east-1:1:token-vault/default/apikeycredentialprovider/strands-gateway",
		Memory:         "on",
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
		"--memory {\"mode\":\"managed\"}",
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

func TestMemoryConfigJSON(t *testing.T) {
	for _, memory := range []string{"", "on"} {
		got, err := MemoryConfigJSON(memory)
		if err != nil {
			t.Errorf("MemoryConfigJSON(%q): %v", memory, err)
			continue
		}
		if got != `{"mode":"managed"}` {
			t.Errorf("MemoryConfigJSON(%q) = %q", memory, got)
		}
	}
	got, err := MemoryConfigJSON("off")
	if err != nil {
		t.Errorf("MemoryConfigJSON(off): %v", err)
	}
	if got != `{"mode":"disabled"}` {
		t.Errorf("MemoryConfigJSON(off) = %q", got)
	}
	if _, err := MemoryConfigJSON("maybe"); err == nil {
		t.Error("MemoryConfigJSON with an invalid value should fail")
	}
}

func TestAddHarnessArgs_RequiresNameAndModel(t *testing.T) {
	if _, err := AddHarnessArgs(AddHarnessOptions{Model: "m", GatewayURL: "https://gateway.example"}); err == nil {
		t.Error("AddHarnessArgs without a name should fail")
	}
	if _, err := AddHarnessArgs(AddHarnessOptions{Name: "n", GatewayURL: "https://gateway.example"}); err == nil {
		t.Error("AddHarnessArgs without a model should fail")
	}
	if _, err := AddHarnessArgs(AddHarnessOptions{Name: "n", Model: "m", GatewayURL: "https://gateway.example"}); err == nil {
		t.Error("AddHarnessArgs without a credential provider ARN should fail")
	}
}

func TestAddHarnessArgs_RequiresGateway(t *testing.T) {
	_, err := AddHarnessArgs(AddHarnessOptions{Name: "n", Model: "m"})
	if err == nil {
		t.Error("AddHarnessArgs without a gateway should fail")
	}
	if !strings.Contains(err.Error(), "--fleet") {
		t.Errorf("error should name the flag: %v", err)
	}
}

func TestAddHarnessArgs_RejectsBadSkills(t *testing.T) {
	_, err := AddHarnessArgs(AddHarnessOptions{
		Name:          "strands",
		Model:         "m",
		GatewayURL:    "https://gateway.example",
		CredentialArn: "arn:aws:bedrock-agentcore:us-east-1:1:token-vault/default/apikeycredentialprovider/strands-gateway",
		Skills:        "not json",
	})
	if err == nil {
		t.Error("AddHarnessArgs with a non-JSON skills string should fail")
	}
	if !strings.Contains(err.Error(), "--skills") {
		t.Errorf("error should name the flag: %v", err)
	}
}

func TestAddHarnessArgs_NoKeyIsAnArgument(t *testing.T) {
	args, err := AddHarnessArgs(AddHarnessOptions{Name: "strands", Model: "m", GatewayURL: "https://gateway.example", CredentialArn: "arn:aws:bedrock-agentcore:us-east-1:1:token-vault/default/apikeycredentialprovider/strands-gateway"})
	if err != nil {
		t.Fatalf("AddHarnessArgs: %v", err)
	}
	joined := strings.Join(args, " ")
	// The credential is created ahead of the harness and carried as its ARN —
	// a resource address, never a secret — so no key-shaped argument rides in
	// the invocation at all.
	for _, arg := range args {
		if arg == "--api-key" || strings.Contains(arg, "api-key") {
			t.Errorf("no api-key flag should ride in the invocation: %v", args)
		}
	}
	if strings.Contains(joined, `"apiKey":`) {
		t.Errorf("the model config carries no apiKey field: %s", joined)
	}
}

func TestFindHarnessARN_FindsARN(t *testing.T) {
	doc := map[string]any{
		"harnesses": []any{
			map[string]any{"name": "strands", "arn": "arn:aws:bedrock-agentcore:us-east-1:1:harness/strands-abc123"},
		},
	}
	if got := FindHarnessARN(doc, "strands"); got != "arn:aws:bedrock-agentcore:us-east-1:1:harness/strands-abc123" {
		t.Errorf("ARN = %q", got)
	}
}

func TestFindHarnessARN_SkipsNonMatchingHarness(t *testing.T) {
	doc := map[string]any{
		"harnesses": []any{
			map[string]any{"name": "other", "arn": "arn:aws:bedrock-agentcore:us-east-1:1:harness/other-abc123"},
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

func TestCredentialProviderName_UnderscoresBecomeHyphens(t *testing.T) {
	if got := CredentialProviderName("strands"); got != "strands-gateway" {
		t.Errorf("name = %q", got)
	}
	if got := CredentialProviderName("strands_v2"); got != "strands-v2-gateway" {
		t.Errorf("name = %q", got)
	}
}

func TestParseCredentialProviderArn_ReadsTheARN(t *testing.T) {
	out := `{"name":"strands-gateway","credentialProviderArn":"arn:aws:bedrock-agentcore:us-east-1:1:token-vault/default/apikeycredentialprovider/strands-gateway","apiKeySecretSource":"MANAGED"}`
	got, err := ParseCredentialProviderArn(out)
	if err != nil {
		t.Fatalf("ParseCredentialProviderArn: %v", err)
	}
	if got != "arn:aws:bedrock-agentcore:us-east-1:1:token-vault/default/apikeycredentialprovider/strands-gateway" {
		t.Errorf("ARN = %q", got)
	}
}

func TestParseCredentialProviderArn_NoARN(t *testing.T) {
	if _, err := ParseCredentialProviderArn(`{"name":"strands-gateway"}`); err == nil {
		t.Error("a reply naming no ARN should fail")
	}
}

func TestParseCredentialProviderArn_NotJSON(t *testing.T) {
	if _, err := ParseCredentialProviderArn("not json"); err == nil {
		t.Error("a reply that is not JSON should fail")
	}
}
