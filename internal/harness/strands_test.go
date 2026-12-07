package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/catalog"
	"github.com/spinloop-ai/spinloop/internal/spinloop"
)

// testStrandsConfig isolates the config directory the strands wrappers
// resolve under.
func testStrandsConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("SPINLOOP_CONFIG_DIR", dir)
	return dir
}

func TestStrandsCommand(t *testing.T) {
	h, ok := Lookup("strands")
	if !ok {
		t.Fatal("strands should be registered")
	}
	if h.Name() != "strands" {
		t.Errorf("Name = %q, want strands", h.Name())
	}
	if h.Command() != "strands" {
		t.Errorf("Command = %q, want strands", h.Command())
	}
}

func TestStrandsApplyStateRemove(t *testing.T) {
	dir := testStrandsConfig(t)

	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Lookup("strands")
	resolve := func(k string) string {
		if k == "DEEPSEEK_API_KEY" {
			return "sk-or-v1-test"
		}
		return ""
	}
	sel := spinloop.Selection{Provider: "openrouter", Model: "deepseek/deepseek-v4-pro"}

	sum, err := h.Apply(cat.Providers["openrouter"], sel, 0, 0, true, resolve)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	// No default model concept — empty.
	if sum.DefaultModel != "" {
		t.Errorf("DefaultModel = %q, want empty", sum.DefaultModel)
	}
	if sum.ConfigPath == "" {
		t.Error("ConfigPath should be the wrapper path")
	}

	states, def, err := h.State()
	if err != nil {
		t.Fatal(err)
	}
	if def != "" {
		t.Errorf("default model = %q, want empty", def)
	}
	st, ok := states["openrouter"]
	if !ok {
		t.Fatalf("states = %+v, want openrouter", states)
	}
	if len(st.ModelKeys) != 1 || st.ModelKeys[0] != "deepseek/deepseek-v4-pro" {
		t.Errorf("model keys = %v", st.ModelKeys)
	}
	if st.BaseURL != "https://openrouter.ai/api/v1" {
		t.Errorf("base URL = %q", st.BaseURL)
	}

	// The wrapper is written, carrying no credential.
	wrapper := filepath.Join(dir, "strands", "openrouter.agent.ts")
	data, err := os.ReadFile(wrapper)
	if err != nil {
		t.Fatalf("wrapper: %v", err)
	}
	if strings.Contains(string(data), "sk-or-v1-test") {
		t.Errorf("wrapper carries the key:\n%s", data)
	}
	if strings.Contains(string(data), "API key") {
		// The notes, not the file, carry the key-source note — check the file.
		t.Errorf("wrapper carries a key note:\n%s", data)
	}

	n, err := h.Remove("openrouter", nil)
	if err != nil || n != 1 {
		t.Fatalf("Remove = %d, %v; want 1, nil", n, err)
	}
	states, _, err = h.State()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := states["openrouter"]; ok {
		t.Errorf("state should be empty after Remove: %+v", states)
	}
}

func TestStrandsApplyNotesKeyAndURL(t *testing.T) {
	testStrandsConfig(t)
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Lookup("strands")
	resolve := func(k string) string {
		if k == "DEEPSEEK_API_KEY" {
			return "sk-or-v1-test"
		}
		return ""
	}
	sel := spinloop.Selection{Provider: "openrouter", Model: "deepseek/deepseek-v4-pro"}
	sum, err := h.Apply(cat.Providers["openrouter"], sel, 0, 0, true, resolve)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	joined := strings.Join(sum.Notes, "\n")
	if !strings.Contains(joined, "DEEPSEEK_API_KEY") {
		t.Errorf("notes should name the key variable:\n%s", joined)
	}
	if !strings.Contains(joined, "https://openrouter.ai/api/v1") {
		t.Errorf("notes should name the base URL:\n%s", joined)
	}
}

func TestStrandsApplyKeylessLocalProvider(t *testing.T) {
	testStrandsConfig(t)
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Lookup("strands")
	// llama.cpp: a keyless local server — no key note, no warning.
	sel := spinloop.Selection{Provider: "llamacpp", Model: "llama3.2"}
	sum, err := h.Apply(cat.Providers["llamacpp"], sel, 0, 0, true, func(string) string { return "" })
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	joined := strings.Join(sum.Notes, "\n")
	if strings.Contains(joined, "Warning") {
		t.Errorf("a keyless local provider should not warn:\n%s", joined)
	}
}

func TestStrandsRenderProviderConfig(t *testing.T) {
	dir := testStrandsConfig(t)
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Lookup("strands")
	renderer, ok := h.(ConfigRenderer)
	if !ok {
		t.Fatal("strands should implement ConfigRenderer")
	}
	resolve := func(k string) string { return "" }
	sel := spinloop.Selection{Provider: "openrouter", Model: "deepseek/deepseek-v4-pro"}

	configFile, err := h.ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	// ConfigPath is the strands directory.
	if configFile != filepath.Join(dir, "strands") {
		t.Errorf("ConfigPath = %q, want %q", configFile, filepath.Join(dir, "strands"))
	}

	rendered, err := renderer.RenderProviderConfig(cat.Providers["openrouter"], sel, resolve)
	if err != nil {
		t.Fatalf("RenderProviderConfig: %v", err)
	}
	// Rendering touches nothing at ConfigPath().
	if _, err := os.Stat(filepath.Join(dir, "strands", "openrouter.agent.ts")); !os.IsNotExist(err) {
		t.Errorf("rendering should not write the host's config, got %v", err)
	}

	// The rendered bytes are the same the Apply writes.
	if _, err := h.Apply(cat.Providers["openrouter"], sel, 0, 0, true, resolve); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	applied, err := os.ReadFile(filepath.Join(dir, "strands", "openrouter.agent.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if string(rendered) != string(applied) {
		t.Errorf("rendered = %s, want the same bytes Apply writes:\n%s", rendered, applied)
	}
}

func TestStrandsRemoveAbsentProvider(t *testing.T) {
	testStrandsConfig(t)
	h, _ := Lookup("strands")
	// Removing a provider whose wrapper does not exist is not an error —
	// it reports nothing was removed.
	n, err := h.Remove("never-applied", nil)
	if err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if n != 0 {
		t.Errorf("Remove = %d, want 0", n)
	}
}

func TestStrandsApplyNamesTheBaseURL(t *testing.T) {
	testStrandsConfig(t)
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Lookup("strands")
	// A keyless local provider: the notes name the base URL but never warn.
	sel := spinloop.Selection{Provider: "llamacpp", Model: "llama3.2"}
	sum, err := h.Apply(cat.Providers["llamacpp"], sel, 0, 0, true, func(string) string { return "" })
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	joined := strings.Join(sum.Notes, "\n")
	if !strings.Contains(joined, "Base URL:") {
		t.Errorf("notes should name the base URL:\n%s", joined)
	}
}
