package strands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/catalog"
	"github.com/spinloop-ai/spinloop/internal/spinloop"
)

// testConfigDir isolates the config directory the wrappers resolve under.
func testConfigDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("SPINLOOP_CONFIG_DIR", dir)
	return dir
}

func customEndpointProvider() *catalog.Provider {
	return &catalog.Provider{
		Name:      "OpenAI-compatible",
		APIKeyEnv: "OPENAI_API_KEY",
		Options:   map[string]any{"baseURL": "http://localhost:11434/v1"},
	}
}

func keylessProvider() *catalog.Provider {
	return &catalog.Provider{
		Name:    "llama.cpp",
		Options: map[string]any{"baseURL": "http://localhost:8080/v1"},
	}
}

func bedrockProvider() *catalog.Provider {
	return &catalog.Provider{
		Name:    "Bedrock",
		Options: map[string]any{},
	}
}

func TestRender_CustomEndpoint(t *testing.T) {
	p := customEndpointProvider()
	sel := spinloop.Selection{Provider: "openai-compatible", Model: "my-model", BaseURL: "http://gw:4000/v1"}

	source, err := Render(sel, p, func(string) string { return "" })
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	text := string(source)

	for _, want := range []string{
		"import { createHarness } from '@strands-agents/harness'",
		"import { OpenAIModel } from '@strands-agents/sdk/models/openai'",
		"new OpenAIModel({",
		"api: 'chat'",
		"async () => process.env.OPENAI_API_KEY || ''",
		`baseURL: "http://gw:4000/v1"`,
		`modelId: "my-model"`,
		"export const agent = await createHarness({",
		"  model,",
		"const skills = process.env." + SkillsDirEnv + " ? [process.env." + SkillsDirEnv + "] : true",
		"  skills,",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("wrapper missing %q:\n%s", want, text)
		}
	}
	// No credential of any kind is written to the file.
	if strings.Contains(text, "sk-") || strings.Contains(text, "token") {
		t.Errorf("wrapper carries a credential:\n%s", text)
	}
}

func TestRender_KeylessProviderGetsPlaceholder(t *testing.T) {
	p := keylessProvider()
	sel := spinloop.Selection{Provider: "llama.cpp", Model: "llama3.2", BaseURL: "http://localhost:8080/v1"}

	source, err := Render(sel, p, func(string) string { return "" })
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	text := string(source)
	if !strings.Contains(text, "apiKey: 'local'") {
		t.Errorf("keyless provider should get the static placeholder:\n%s", text)
	}
}

func TestRender_Bedrock(t *testing.T) {
	p := bedrockProvider()
	sel := spinloop.Selection{Provider: "bedrock", Model: "global.anthropic.claude-opus-5-5"}

	source, err := Render(sel, p, func(string) string { return "" })
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	text := string(source)
	for _, want := range []string{
		"import { createHarness } from '@strands-agents/harness'",
		`model: "bedrock/global.anthropic.claude-opus-5-5"`,
		"export const agent = await createHarness({",
		"const skills = process.env." + SkillsDirEnv + " ? [process.env." + SkillsDirEnv + "] : true",
		"  skills,",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("wrapper missing %q:\n%s", want, text)
		}
	}
	// No OpenAIModel import — a bare Bedrock id carries the default provider.
	if strings.Contains(text, "OpenAIModel") {
		t.Errorf("Bedrock wrapper should not carry an OpenAIModel:\n%s", text)
	}
}

func TestRender_RequiresModel(t *testing.T) {
	p := customEndpointProvider()
	sel := spinloop.Selection{Provider: "openai-compatible", BaseURL: "http://gw:4000/v1"}
	if _, err := Render(sel, p, func(string) string { return "" }); err == nil {
		t.Error("Render without a model should fail")
	}
}

func TestRender_NoModelCarriesNoBaseURL(t *testing.T) {
	// A selection whose provider declares no baseURL resolves to Bedrock.
	p := bedrockProvider()
	sel := spinloop.Selection{Provider: "bedrock", Model: "my-model"}
	source, err := Render(sel, p, func(string) string { return "" })
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if strings.Contains(string(source), "OpenAIModel") {
		t.Errorf("a selection with no base URL should render the Bedrock wrapper:\n%s", source)
	}
}

func TestValidate_RejectsMissingAgent(t *testing.T) {
	if err := Validate("const x = 1\n"); err == nil {
		t.Error("Validate should reject a wrapper with no agent declaration")
	}
	if err := Validate("const agent = createHarness({\n  model,\n})\nconst agent = createHarness({\n  model,\n})\n"); err == nil {
		t.Error("Validate should reject a wrapper with two createHarness calls")
	}
	if err := Validate("const agent = await createHarness({\n  model,\n})\n"); err != nil {
		t.Errorf("Validate should accept a well-formed wrapper: %v", err)
	}
}

func TestWrite_WritesWrapper0600(t *testing.T) {
	dir := testConfigDir(t)
	p := customEndpointProvider()
	sel := spinloop.Selection{Provider: "openai-compatible", Model: "my-model", BaseURL: "http://gw:4000/v1"}

	path, err := Write(sel, p, func(string) string { return "" })
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if path != filepath.Join(dir, "strands", "openai-compatible.agent.ts") {
		t.Errorf("path = %q", path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "createHarness") {
		t.Errorf("wrapper file is not the generated wrapper:\n%s", data)
	}
}

func TestRemove_RemovesWrapper(t *testing.T) {
	testConfigDir(t)
	p := customEndpointProvider()
	sel := spinloop.Selection{Provider: "openai-compatible", Model: "my-model", BaseURL: "http://gw:4000/v1"}
	if _, err := Write(sel, p, func(string) string { return "" }); err != nil {
		t.Fatalf("Write: %v", err)
	}
	removed, err := Remove("openai-compatible")
	if err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if !removed {
		t.Error("Remove should report the wrapper was removed")
	}
	// Removing twice reports the second as a no-op.
	removed, err = Remove("openai-compatible")
	if err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if removed {
		t.Error("Remove should report false when the wrapper is absent")
	}
	// The directory is left empty.
	names, err := Names()
	if err != nil {
		t.Fatalf("Names: %v", err)
	}
	if len(names) != 0 {
		t.Errorf("names = %v, want none", names)
	}
}

func TestState_ReadsBackModels(t *testing.T) {
	testConfigDir(t)
	p := customEndpointProvider()
	sel := spinloop.Selection{Provider: "openai-compatible", Model: "my-model", BaseURL: "http://gw:4000/v1"}
	if _, err := Write(sel, p, func(string) string { return "" }); err != nil {
		t.Fatalf("Write: %v", err)
	}

	states, err := State()
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	st, ok := states["openai-compatible"]
	if !ok {
		t.Fatalf("states = %v, want openai-compatible", states)
	}
	if len(st.ModelKeys) != 1 || st.ModelKeys[0] != "my-model" {
		t.Errorf("model keys = %v, want [my-model]", st.ModelKeys)
	}
	if st.BaseURL != "http://gw:4000/v1" {
		t.Errorf("base URL = %q", st.BaseURL)
	}
}

func TestNames_StableOrder(t *testing.T) {
	testConfigDir(t)
	p := customEndpointProvider()
	for _, providerID := range []string{"zeta", "alpha", "mid"} {
		sel := spinloop.Selection{Provider: providerID, Model: "m", BaseURL: "http://gw:4000/v1"}
		if _, err := Write(sel, p, func(string) string { return "" }); err != nil {
			t.Fatalf("Write %s: %v", providerID, err)
		}
	}
	names, err := Names()
	if err != nil {
		t.Fatalf("Names: %v", err)
	}
	if strings.Join(names, ",") != "alpha,mid,zeta" {
		t.Errorf("names = %v, want [alpha mid zeta]", names)
	}
}

func TestAgentArgs_AndWithAgentPath(t *testing.T) {
	args := AgentArgs("/host/wrapper.agent.ts", "ses_test123", "do the thing")
	want := []string{"--print", "--agent", "/host/wrapper.agent.ts", "--session-id", "ses_test123", "do the thing"}
	if strings.Join(args, " ") != strings.Join(want, " ") {
		t.Errorf("args = %v, want %v", args, want)
	}

	rewritten := WithAgentPath(args, "/item/config/agent.ts")
	if rewritten[2] != "/item/config/agent.ts" {
		t.Errorf("--agent path = %q, want the container path", rewritten[2])
	}
	if rewritten[1] != "--agent" {
		t.Errorf("--agent flag = %q", rewritten[1])
	}
	if rewritten[5] != "do the thing" {
		t.Errorf("instructions = %q", rewritten[5])
	}
}

func TestResolveBaseURL_PrefersSelection(t *testing.T) {
	p := customEndpointProvider()
	sel := spinloop.Selection{Provider: "openai-compatible", Model: "m", BaseURL: "http://override/v1"}
	if got := ResolveBaseURL(sel, p, func(string) string { return "" }); got != "http://override/v1" {
		t.Errorf("base URL = %q, want the selection's", got)
	}
	sel.BaseURL = ""
	if got := ResolveBaseURL(sel, p, func(string) string { return "" }); got != "http://localhost:11434/v1" {
		t.Errorf("base URL = %q, want the provider's", got)
	}
}

func TestResolveBaseURL_EnvOverrides(t *testing.T) {
	t.Setenv("SPINLOOP_BASE_URL", "http://env-override/v1")
	p := customEndpointProvider()
	sel := spinloop.Selection{Provider: "openai-compatible", Model: "m"}
	resolve := func(k string) string { return os.Getenv(k) }
	if got := ResolveBaseURL(sel, p, resolve); got != "http://env-override/v1" {
		t.Errorf("base URL = %q, want the SPINLOOP_BASE_URL override", got)
	}
}

func TestResolveBaseURL_PerProviderEndpointVariable(t *testing.T) {
	p := &catalog.Provider{
		Name:           "Ollama",
		OptionsFromEnv: map[string]string{"baseURL": "OLLAMA_BASE_URL"},
	}
	sel := spinloop.Selection{Provider: "ollama", Model: "llama3.2"}
	resolve := func(k string) string {
		if k == "OLLAMA_BASE_URL" {
			return "http://my-host:11434/v1"
		}
		return ""
	}
	if got := ResolveBaseURL(sel, p, resolve); got != "http://my-host:11434/v1" {
		t.Errorf("base URL = %q, want the per-provider endpoint variable", got)
	}
}

func TestResolveBaseURL_CatalogueEndpointBlocks(t *testing.T) {
	// The pi block's baseUrl is the catalogue's endpoint for the
	// OpenAI-compatible harnesses.
	p := &catalog.Provider{
		Name: "OpenRouter",
		Pi:   &catalog.PiConfig{API: "openai-completions", BaseURL: "https://openrouter.ai/api/v1"},
	}
	sel := spinloop.Selection{Provider: "openrouter", Model: "m"}
	if got := ResolveBaseURL(sel, p, func(string) string { return "" }); got != "https://openrouter.ai/api/v1" {
		t.Errorf("base URL = %q, want the pi block's", got)
	}
	// With no pi block, the lucinate block carries the same endpoint.
	p2 := &catalog.Provider{
		Name:     "OpenRouter",
		Lucinate: &catalog.LucinateConfig{BaseURL: "https://openrouter.ai/api/v1"},
	}
	if got := ResolveBaseURL(sel, p2, func(string) string { return "" }); got != "https://openrouter.ai/api/v1" {
		t.Errorf("base URL = %q, want the lucinate block's", got)
	}
}

func TestValidate_Unbalanced(t *testing.T) {
	if err := Validate("const agent = await createHarness({\n  model,\n"); err == nil {
		t.Error("Validate should reject unbalanced braces")
	}
	if err := Validate("const agent = await createHarness({\n  model,\n})\n"); err != nil {
		t.Errorf("Validate should accept a balanced wrapper: %v", err)
	}
}

func TestState_BedrockWrapperAndSkipsNonWrapperFiles(t *testing.T) {
	dir := testConfigDir(t)
	p := bedrockProvider()
	sel := spinloop.Selection{Provider: "amazon-bedrock", Model: "global.anthropic.claude-opus-5-5"}
	if _, err := Write(sel, p, func(string) string { return "" }); err != nil {
		t.Fatalf("Write: %v", err)
	}
	// A non-wrapper file and a subdirectory are skipped.
	if err := os.WriteFile(filepath.Join(dir, "strands", "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "strands", "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	states, err := State()
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	st, ok := states["amazon-bedrock"]
	if !ok {
		t.Fatalf("states = %+v, want amazon-bedrock", states)
	}
	if len(st.ModelKeys) != 1 || st.ModelKeys[0] != "global.anthropic.claude-opus-5-5" {
		t.Errorf("model keys = %v", st.ModelKeys)
	}
	if st.BaseURL != "" {
		t.Errorf("base URL = %q, want empty for Bedrock", st.BaseURL)
	}
	if _, ok := states["notes"]; ok {
		t.Errorf("a non-wrapper file should not appear as a state: %+v", states)
	}
}

func TestState_UnreadableWrapper(t *testing.T) {
	dir := testConfigDir(t)
	// A file the regex can't read is an error.
	if err := os.MkdirAll(filepath.Join(dir, "strands"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "strands", "broken.agent.ts"), []byte("const x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := State(); err == nil {
		t.Error("State should fail on an unreadable wrapper")
	}
}

func TestNames_EmptyDir(t *testing.T) {
	testConfigDir(t)
	names, err := Names()
	if err != nil {
		t.Fatalf("Names: %v", err)
	}
	if len(names) != 0 {
		t.Errorf("names = %v, want none", names)
	}
}

func TestWithAgentPath_NoAgentFlag(t *testing.T) {
	args := []string{"--print", "--agent"}
	rewritten := WithAgentPath(args, "/x")
	if strings.Join(rewritten, " ") != "--print --agent" {
		t.Errorf("args = %v, want the args unchanged", rewritten)
	}
}

func TestWrapperPath_SanitizesProviderID(t *testing.T) {
	testConfigDir(t)
	path, err := WrapperPath("my provider/1")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "my_provider_1.agent.ts" {
		t.Errorf("path = %q", path)
	}
}

func TestSupports_RejectsProvidersWithRequiredOptions(t *testing.T) {
	// A provider requiring a caller-supplied option the wrapper cannot carry
	// (a Vertex project, say) is not renderable.
	p := &catalog.Provider{Name: "google-vertex", OptionsRequired: []string{"project"}}
	if Supports(p) {
		t.Error("a provider with required options should not be supported")
	}
	// The Bedrock shape (no base URL, no required options) is supported.
	if !Supports(bedrockProvider()) {
		t.Error("the Bedrock shape should be supported")
	}
	// A provider with a base URL is supported.
	if !Supports(customEndpointProvider()) {
		t.Error("a provider with a base URL should be supported")
	}
}

func TestRender_RejectsUnsupportedProvider(t *testing.T) {
	p := &catalog.Provider{Name: "google-vertex", OptionsRequired: []string{"project"}}
	sel := spinloop.Selection{Provider: "google-vertex", Model: "gemini-2.5-pro"}
	err := func() error {
		_, err := Render(sel, p, func(string) string { return "" })
		return err
	}()
	if err == nil {
		t.Fatal("Render should reject an unsupported provider")
	}
	if !strings.Contains(err.Error(), "project") {
		t.Errorf("error should name the missing option: %v", err)
	}
}

// A provider the catalogue marks strandsUnsupported is refused, with the
// reason, even though it requires no option: the mistral provider's replies
// carry content as a list of parts the Chat Completions model cannot read.
func TestRender_RefusesStrandsUnsupportedProvider(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	p := cat.Providers["mistral"]
	if Supports(p) {
		t.Fatal("mistral should not be supported by strands")
	}
	sel := spinloop.Selection{Provider: "mistral", Model: "mistral-5-flash"}
	_, err = Render(sel, p, func(string) string { return "" })
	if err == nil || !strings.Contains(err.Error(), "cannot read") {
		t.Fatalf("Render error = %v, want the unreadable-content reason", err)
	}
}
