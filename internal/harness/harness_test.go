package harness

import (
	"encoding/json"
	"github.com/spinloop-ai/spinloop/internal/catalog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/config"
	"github.com/spinloop-ai/spinloop/internal/spinloop"
)

func TestCommand(t *testing.T) {
	// Each harness launches under its own binary name.
	for name, want := range map[string]string{"opencode": "opencode", "pi": "pi", "lucinate": "lucinate"} {
		h, ok := Lookup(name)
		if !ok {
			t.Fatalf("harness %q not registered", name)
		}
		if got := h.Command(); got != want {
			t.Errorf("%s Command() = %q, want %q", name, got, want)
		}
	}
}

func TestResolvePrecedence(t *testing.T) {
	// Isolate preference and env from the developer's real config.
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv(HarnessEnv, "")

	// Default when nothing is set.
	h, source, err := Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if h.Name() != "opencode" || source != "default" {
		t.Errorf("default resolve = %s (%s), want opencode (default)", h.Name(), source)
	}

	// Stored preference beats the default.
	if err := SavePreference("pi"); err != nil {
		t.Fatal(err)
	}
	h, source, _ = Resolve("")
	if h.Name() != "pi" || source != "stored preference" {
		t.Errorf("preference resolve = %s (%s), want pi (stored preference)", h.Name(), source)
	}

	// Env beats the stored preference.
	t.Setenv(HarnessEnv, "opencode")
	h, source, _ = Resolve("")
	if h.Name() != "opencode" || source != HarnessEnv {
		t.Errorf("env resolve = %s (%s), want opencode (%s)", h.Name(), source, HarnessEnv)
	}

	// Flag beats everything.
	h, source, _ = Resolve("pi")
	if h.Name() != "pi" || source != "--harness flag" {
		t.Errorf("flag resolve = %s (%s), want pi (--harness flag)", h.Name(), source)
	}

	// Unknown name errors.
	if _, _, err := Resolve("bogus"); err == nil {
		t.Error("expected error for an unknown harness")
	}
}

func TestPreferenceRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)

	// No file yet → empty.
	if pref, err := LoadPreference(); err != nil || pref != "" {
		t.Fatalf("LoadPreference (none) = %q, %v; want \"\", nil", pref, err)
	}

	if err := SavePreference("pi"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "spinloop", "config.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("perms = %o, want 600", perm)
	}
	if pref, _ := LoadPreference(); pref != "pi" {
		t.Errorf("LoadPreference = %q, want pi", pref)
	}

	// Saving an unknown harness is rejected.
	if err := SavePreference("bogus"); err == nil {
		t.Error("expected error saving an unknown harness")
	}
}

func TestLoadPreference_MalformedConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "spinloop", "config.json")
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte("{invalid}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPreference(); err == nil {
		t.Error("expected error for malformed config")
	}
}

// TestSavePreferenceKeepsAliases guards the reason the config file moved into
// internal/config: storing the harness rewrites the document, so it must not
// take the alias registry with it.
func TestSavePreferenceKeepsAliases(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)

	if err := config.Update(func(f *config.File) error {
		f.SetAlias("qwen3.6-27b", "/models/qwen/Spinloop")
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := SavePreference("pi"); err != nil {
		t.Fatal(err)
	}

	f, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Alias("qwen3.6-27b"); !ok {
		t.Error("SavePreference dropped the alias registry")
	}
	if f.Harness != "pi" {
		t.Errorf("Harness = %q, want pi", f.Harness)
	}
}

func TestNamesAndLookup(t *testing.T) {
	names := Names()
	if len(names) != 3 || names[0] != "lucinate" || names[1] != "opencode" || names[2] != "pi" {
		t.Errorf("Names = %v, want [lucinate opencode pi]", names)
	}
	if _, ok := Lookup("pi"); !ok {
		t.Error("Lookup(pi) should succeed")
	}
	if _, ok := Lookup("lucinate"); !ok {
		t.Error("Lookup(lucinate) should succeed")
	}
	if _, ok := Lookup("nope"); ok {
		t.Error("Lookup(nope) should fail")
	}
}

// A config written with no key for a cloud endpoint succeeds and then fails on
// the first request, so it has to be called out at the time.
func TestMissingKeyWarning(t *testing.T) {
	keyed := &catalog.Provider{APIKeyEnv: "OPENAI_API_KEY"}
	unset := func(string) string { return "" }
	set := func(string) string { return "sk-test" }

	if w := missingKeyWarning(keyed, "http://198.51.100.1:8000/v1", unset); w == "" {
		t.Error("a cloud endpoint with no key should warn")
	} else if !strings.Contains(w, "OPENAI_API_KEY") {
		t.Errorf("the warning should name the variable to set, got %q", w)
	}

	if w := missingKeyWarning(keyed, "http://198.51.100.1:8000/v1", set); w != "" {
		t.Errorf("a key that is set should not warn, got %q", w)
	}
	if w := missingKeyWarning(keyed, "http://127.0.0.1:8080/v1", unset); w != "" {
		t.Errorf("a local server needs no key, got %q", w)
	}
	if w := missingKeyWarning(&catalog.Provider{}, "https://api.example.com/v1", unset); w != "" {
		t.Errorf("a provider with no key variable should not warn, got %q", w)
	}
}

// TestLucinateResolves confirms the lucinate harness is selectable like the
// others.
func TestLucinateResolves(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(HarnessEnv, "")
	h, source, err := Resolve("lucinate")
	if err != nil {
		t.Fatal(err)
	}
	if h.Name() != "lucinate" || source != "--harness flag" {
		t.Errorf("resolve = %s (%s), want lucinate (--harness flag)", h.Name(), source)
	}
	if err := SavePreference("lucinate"); err != nil {
		t.Fatalf("SavePreference(lucinate): %v", err)
	}
}

// TestLucinateApplyStateRemove round-trips a selection through the lucinate
// adapter.
func TestLucinateApplyStateRemove(t *testing.T) {
	t.Setenv("LUCINATE_DATA_DIR", t.TempDir())

	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Lookup("lucinate")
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
	if sum.DefaultModel != "deepseek/deepseek-v4-pro" {
		t.Errorf("DefaultModel = %q", sum.DefaultModel)
	}
	// The key note must mention the launch-time variable, never the secret.
	joined := strings.Join(sum.Notes, "\n")
	if !strings.Contains(joined, "LUCINATE_OPENAI_API_KEY") {
		t.Errorf("notes should mention LUCINATE_OPENAI_API_KEY, got %q", joined)
	}
	if strings.Contains(joined, "sk-or-v1-test") {
		t.Error("the resolved secret must never appear in the notes")
	}

	states, def, err := h.State()
	if err != nil {
		t.Fatal(err)
	}
	if def != "" {
		t.Errorf("lucinate has no top-level default model, got %q", def)
	}
	st, ok := states["openrouter"]
	if !ok || st.BaseURL != "https://openrouter.ai/api/v1" {
		t.Errorf("state = %+v, want openrouter with its base URL", states)
	}

	n, err := h.Remove("openrouter", nil)
	if err != nil || n != 1 {
		t.Fatalf("Remove = %d, %v; want 1, nil", n, err)
	}
}

// TestLucinateRejectsNonOpenAIProvider confirms a provider without a lucinate
// marker cannot be applied under the lucinate harness.
func TestLucinateRejectsNonOpenAIProvider(t *testing.T) {
	t.Setenv("LUCINATE_DATA_DIR", t.TempDir())
	cat, _ := catalog.Load()
	h, _ := Lookup("lucinate")
	sel := spinloop.Selection{Provider: "amazon-bedrock", Model: "some-model"}
	if _, err := h.Apply(cat.Providers["amazon-bedrock"], sel, 0, 0, true, func(string) string { return "" }); err == nil {
		t.Error("expected amazon-bedrock to be unsupported by lucinate")
	}
}

// TestLucinateApplyWithGatewayDefaultModel makes the gateway-declared default
// model the connection's model when the selection named no model of its own —
// a lucinate connection carries one model, so it is the default.
func TestLucinateApplyWithGatewayDefaultModel(t *testing.T) {
	t.Setenv("LUCINATE_DATA_DIR", t.TempDir())

	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Lookup("lucinate")
	noEnv := func(string) string { return "" }
	sel := spinloop.Selection{Provider: "openai-compatible", DefaultModel: "m2"}

	sum, err := h.Apply(cat.Providers["openai-compatible"], sel, 0, 0, true, noEnv)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if sum.DefaultModel != "m2" {
		t.Errorf("DefaultModel = %q, want m2", sum.DefaultModel)
	}
	states, _, err := h.State()
	if err != nil {
		t.Fatal(err)
	}
	st, ok := states["openai-compatible"]
	if !ok {
		t.Fatalf("state = %+v, want openai-compatible present", states)
	}
	if len(st.ModelKeys) != 1 || st.ModelKeys[0] != "m2" {
		t.Errorf("the connection's defaultModel = %v, want [m2]", st.ModelKeys)
	}

	// With the default not to be set, the connection carries none.
	sel2 := spinloop.Selection{Provider: "openai-compatible", DefaultModel: "m2"}
	if _, err := h.Apply(cat.Providers["openai-compatible"], sel2, 0, 0, false, noEnv); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	states, _, err = h.State()
	if err != nil {
		t.Fatal(err)
	}
	st = states["openai-compatible"]
	if len(st.ModelKeys) != 0 {
		t.Errorf("a launch not setting the default wrote %v, want no connection model", st.ModelKeys)
	}
}

// TestOpencodeApplyStateRemove round-trips a selection through the opencode
// adapter, verifying the config is written, readable, and removable.
func TestOpencodeApplyStateRemove(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Lookup("opencode")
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
	if sum.DefaultModel != "openrouter/deepseek/deepseek-v4-pro" {
		t.Errorf("DefaultModel = %q", sum.DefaultModel)
	}

	states, def, err := h.State()
	if err != nil {
		t.Fatal(err)
	}
	if def != "openrouter/deepseek/deepseek-v4-pro" {
		t.Errorf("defaultModel = %q", def)
	}
	st, ok := states["openrouter"]
	if !ok {
		t.Fatalf("state = %+v, want openrouter present", states)
	}
	if len(st.ModelKeys) != 1 || st.ModelKeys[0] != "deepseek/deepseek-v4-pro" {
		t.Errorf("model keys = %v, want [deepseek/deepseek-v4-pro]", st.ModelKeys)
	}

	n, err := h.Remove("openrouter", nil)
	if err != nil || n != 1 {
		t.Fatalf("Remove = %d, %v; want 1, nil", n, err)
	}
}

// TestOpencodeRenderProviderConfig checks that RenderProviderConfig's bytes
// carry the same provider block Apply would write, and that rendering
// touches nothing at ConfigPath() — the host's real config stays absent
// until Apply itself is the one that writes it.
func TestOpencodeRenderProviderConfig(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Lookup("opencode")
	renderer, ok := h.(ConfigRenderer)
	if !ok {
		t.Fatal("opencode should implement ConfigRenderer")
	}
	resolve := func(k string) string {
		if k == "DEEPSEEK_API_KEY" {
			return "sk-or-v1-test"
		}
		return ""
	}
	sel := spinloop.Selection{Provider: "openrouter", Model: "deepseek/deepseek-v4-pro"}

	configFile, err := h.ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := renderer.RenderProviderConfig(cat.Providers["openrouter"], sel, resolve)
	if err != nil {
		t.Fatalf("RenderProviderConfig: %v", err)
	}
	if _, err := os.Stat(configFile); !os.IsNotExist(err) {
		t.Errorf("rendering should not touch the host's config, got %v", err)
	}

	if _, err := h.Apply(cat.Providers["openrouter"], sel, 0, 0, true, resolve); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	applied, err := os.ReadFile(configFile)
	if err != nil {
		t.Fatal(err)
	}

	var renderedRoot, appliedRoot map[string]any
	if err := json.Unmarshal(rendered, &renderedRoot); err != nil {
		t.Fatalf("rendered bytes are not valid JSON: %v", err)
	}
	if err := json.Unmarshal(applied, &appliedRoot); err != nil {
		t.Fatalf("applied bytes are not valid JSON: %v", err)
	}
	renderedProvider := renderedRoot["provider"].(map[string]any)["openrouter"]
	appliedProvider := appliedRoot["provider"].(map[string]any)["openrouter"]
	if !reflect.DeepEqual(renderedProvider, appliedProvider) {
		t.Errorf("rendered provider block = %+v, want the same as Apply's %+v", renderedProvider, appliedProvider)
	}
}

// TestOpencodeApplyWithContextSize verifies that context and output limits are
// propagated through the adapter into the opencode config and readable back.
func TestOpencodeApplyWithContextSize(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Lookup("opencode")
	resolve := func(k string) string {
		if k == "DEEPSEEK_API_KEY" {
			return "sk-or-v1-test"
		}
		return ""
	}
	sel := spinloop.Selection{Provider: "openrouter", Model: "deepseek/deepseek-v4-pro"}

	_, err = h.Apply(cat.Providers["openrouter"], sel, 128000, 32000, true, resolve)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	states, _, err := h.State()
	if err != nil {
		t.Fatal(err)
	}
	st, ok := states["openrouter"]
	if !ok {
		t.Fatal("openrouter not in state")
	}
	key := st.ModelKeys[0]
	if st.Contexts[key] != 128000 {
		t.Errorf("context = %d, want 128000", st.Contexts[key])
	}
	if st.Outputs[key] != 32000 {
		t.Errorf("output = %d, want 32000", st.Outputs[key])
	}
}

// TestOpencodeRemoveModelKey removes a single model from a multi-model provider
// without deleting the provider block or other models.
func TestOpencodeRemoveModelKey(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	cat, _ := catalog.Load()
	h, _ := Lookup("opencode")
	resolve := func(k string) string {
		if k == "DEEPSEEK_API_KEY" {
			return "sk-or-v1-test"
		}
		return ""
	}

	// Apply two models.
	sel1 := spinloop.Selection{Provider: "openrouter", Model: "deepseek/deepseek-v4-pro", Alias: "v4"}
	sel2 := spinloop.Selection{Provider: "openrouter", Model: "qwen3.6-27b", Alias: "qwen"}
	h.Apply(cat.Providers["openrouter"], sel1, 0, 0, true, resolve)
	h.Apply(cat.Providers["openrouter"], sel2, 0, 0, true, resolve)

	// Remove just "v4".
	n, err := h.Remove("openrouter", []string{"v4"})
	if err != nil || n != 1 {
		t.Fatalf("Remove = %d, %v; want 1, nil", n, err)
	}

	states, _, err := h.State()
	if err != nil {
		t.Fatal(err)
	}
	st, ok := states["openrouter"]
	if !ok {
		t.Fatal("openrouter should still exist")
	}
	if len(st.ModelKeys) != 1 || st.ModelKeys[0] != "qwen" {
		t.Errorf("ModelKeys = %v, want [qwen]", st.ModelKeys)
	}
}

// TestOpencodeApplyWithDiscoveredModels merges a gateway-routed selection's
// DiscoveredModels into the provider block's models map, with no model or
// alias of its own and so no default model set.
func TestOpencodeApplyWithDiscoveredModels(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Lookup("opencode")
	noEnv := func(string) string { return "" }
	sel := spinloop.Selection{Provider: "openai-compatible", DiscoveredModels: []spinloop.DiscoveredModel{
		{ID: "m1", ContextSize: 196608},
		{ID: "m2"},
	}}

	sum, err := h.Apply(cat.Providers["openai-compatible"], sel, 0, 0, true, noEnv)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if sum.DefaultModel != "" {
		t.Errorf("DefaultModel = %q, want empty (no model or alias named)", sum.DefaultModel)
	}

	states, def, err := h.State()
	if err != nil {
		t.Fatal(err)
	}
	if def != "" {
		t.Errorf("top-level default model = %q, want empty", def)
	}
	st, ok := states["openai-compatible"]
	if !ok {
		t.Fatalf("state = %+v, want openai-compatible present", states)
	}
	want := map[string]bool{"m1": true, "m2": true}
	if len(st.ModelKeys) != len(want) {
		t.Fatalf("model keys = %v, want %v", st.ModelKeys, want)
	}
	for _, k := range st.ModelKeys {
		if !want[k] {
			t.Errorf("unexpected model key %q", k)
		}
	}
	// A model the gateway reported a size for carries its limits — the
	// context as reported, the output derived from it — and one it reported
	// none for is listed unlimited.
	if st.Contexts["m1"] != 196608 {
		t.Errorf("m1 context = %d, want 196608", st.Contexts["m1"])
	}
	if st.Outputs["m1"] != 49152 {
		t.Errorf("m1 output = %d, want 49152 (a quarter of the context)", st.Outputs["m1"])
	}
	if _, ok := st.Contexts["m2"]; ok {
		t.Errorf("m2 context = %d, want no limit for an unreported model", st.Contexts["m2"])
	}
	if _, ok := st.Outputs["m2"]; ok {
		t.Errorf("m2 output = %d, want no limit for an unreported model", st.Outputs["m2"])
	}
}

// TestOpencodeApplyWithGatewayDefaultModel sets the gateway-declared default
// model as opencode's top-level default model — fully qualified as
// provider/model — when the selection named no model of its own and the model
// is in the merged list.
func TestOpencodeApplyWithGatewayDefaultModel(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Lookup("opencode")
	noEnv := func(string) string { return "" }
	sel := spinloop.Selection{
		Provider:     "openai-compatible",
		DefaultModel: "m2",
		DiscoveredModels: []spinloop.DiscoveredModel{
			{ID: "m1"},
			{ID: "m2"},
		},
	}

	sum, err := h.Apply(cat.Providers["openai-compatible"], sel, 0, 0, true, noEnv)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if sum.DefaultModel != "openai-compatible/m2" {
		t.Errorf("DefaultModel = %q, want openai-compatible/m2", sum.DefaultModel)
	}
	_, def, err := h.State()
	if err != nil {
		t.Fatal(err)
	}
	if def != "openai-compatible/m2" {
		t.Errorf("the config's model key = %q, want openai-compatible/m2", def)
	}

	// A default the config does not list is not one opencode can make
	// default: nothing is set.
	sel.DefaultModel = "nope"
	sum, err = h.Apply(cat.Providers["openai-compatible"], sel, 0, 0, true, noEnv)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if sum.DefaultModel != "" {
		t.Errorf("an unlisted default set DefaultModel = %q, want empty", sum.DefaultModel)
	}

	// A selection naming its own model keeps it: the default never overrides
	// the model the launch names.
	sel = spinloop.Selection{
		Provider:     "openai-compatible",
		Model:        "m1",
		DefaultModel: "m2",
	}
	sum, err = h.Apply(cat.Providers["openai-compatible"], sel, 0, 0, true, noEnv)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if sum.DefaultModel != "openai-compatible/m1" {
		t.Errorf("DefaultModel = %q, want the selection's own model", sum.DefaultModel)
	}
}

// TestPiApplyStateRemove round-trips a selection through the Pi adapter.
func TestPiApplyStateRemove(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Lookup("pi")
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
	// Pi has no default model — Summary.DefaultModel should be empty.
	if sum.DefaultModel != "" {
		t.Errorf("Pi DefaultModel = %q, want empty", sum.DefaultModel)
	}

	states, def, err := h.State()
	if err != nil {
		t.Fatal(err)
	}
	if def != "" {
		t.Errorf("Pi should have no top-level default model, got %q", def)
	}
	st, ok := states["openrouter"]
	if !ok || st.BaseURL != "https://openrouter.ai/api/v1" {
		t.Errorf("state = %+v, want openrouter with its base URL", states)
	}

	n, err := h.Remove("openrouter", nil)
	if err != nil || n != 1 {
		t.Fatalf("Remove = %d, %v; want 1, nil", n, err)
	}
}

// TestPiRenderProviderConfig checks that RenderProviderConfig's bytes carry
// the same provider Apply would write, and that rendering touches nothing
// at ConfigPath().
func TestPiRenderProviderConfig(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Lookup("pi")
	renderer, ok := h.(ConfigRenderer)
	if !ok {
		t.Fatal("pi should implement ConfigRenderer")
	}
	resolve := func(k string) string {
		if k == "DEEPSEEK_API_KEY" {
			return "sk-or-v1-test"
		}
		return ""
	}
	sel := spinloop.Selection{Provider: "openrouter", Model: "deepseek/deepseek-v4-pro"}

	configFile, err := h.ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := renderer.RenderProviderConfig(cat.Providers["openrouter"], sel, resolve)
	if err != nil {
		t.Fatalf("RenderProviderConfig: %v", err)
	}
	if _, err := os.Stat(configFile); !os.IsNotExist(err) {
		t.Errorf("rendering should not touch the host's config, got %v", err)
	}

	if _, err := h.Apply(cat.Providers["openrouter"], sel, 0, 0, true, resolve); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	applied, err := os.ReadFile(configFile)
	if err != nil {
		t.Fatal(err)
	}

	var renderedRoot, appliedRoot map[string]any
	if err := json.Unmarshal(rendered, &renderedRoot); err != nil {
		t.Fatalf("rendered bytes are not valid JSON: %v", err)
	}
	if err := json.Unmarshal(applied, &appliedRoot); err != nil {
		t.Fatalf("applied bytes are not valid JSON: %v", err)
	}
	renderedProvider := renderedRoot["providers"].(map[string]any)["openrouter"]
	appliedProvider := appliedRoot["providers"].(map[string]any)["openrouter"]
	if !reflect.DeepEqual(renderedProvider, appliedProvider) {
		t.Errorf("rendered provider = %+v, want the same as Apply's %+v", renderedProvider, appliedProvider)
	}
}

// TestPiApplyWithDiscoveredModels merges a gateway-routed selection's
// DiscoveredModels into the provider's models array, the way the opencode
// adapter merges them into its models map.
func TestPiApplyWithDiscoveredModels(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Lookup("pi")
	noEnv := func(string) string { return "" }
	sel := spinloop.Selection{Provider: "openai-compatible", DiscoveredModels: []spinloop.DiscoveredModel{
		{ID: "m1", ContextSize: 196608},
		{ID: "m2"},
	}}

	sum, err := h.Apply(cat.Providers["openai-compatible"], sel, 0, 0, true, noEnv)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if sum.DefaultModel != "" {
		t.Errorf("DefaultModel = %q, want empty", sum.DefaultModel)
	}

	states, _, err := h.State()
	if err != nil {
		t.Fatal(err)
	}
	st, ok := states["openai-compatible"]
	if !ok {
		t.Fatalf("state = %+v, want openai-compatible present", states)
	}
	want := map[string]bool{"m1": true, "m2": true}
	if len(st.ModelKeys) != len(want) {
		t.Fatalf("model keys = %v, want %v", st.ModelKeys, want)
	}
	for _, k := range st.ModelKeys {
		if !want[k] {
			t.Errorf("unexpected model key %q", k)
		}
	}
	// The same rule the opencode adapter applies: a reported size carries its
	// window and a derived output, an unreported one is listed unlimited.
	if st.Contexts["m1"] != 196608 {
		t.Errorf("m1 context = %d, want 196608", st.Contexts["m1"])
	}
	if st.Outputs["m1"] != 49152 {
		t.Errorf("m1 output = %d, want 49152 (a quarter of the context)", st.Outputs["m1"])
	}
	if _, ok := st.Contexts["m2"]; ok {
		t.Errorf("m2 context = %d, want no limit for an unreported model", st.Contexts["m2"])
	}
}

// TestPiApplyWithGatewayDefaultModel names the gateway-declared default model
// in Pi's note when the selection named no model of its own and the model is
// in the list: Pi has no persisted default, the note is the whole of it.
func TestPiApplyWithGatewayDefaultModel(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Lookup("pi")
	noEnv := func(string) string { return "" }
	sel := spinloop.Selection{
		Provider:     "openai-compatible",
		DefaultModel: "m2",
		DiscoveredModels: []spinloop.DiscoveredModel{
			{ID: "m1"},
			{ID: "m2"},
		},
	}

	sum, err := h.Apply(cat.Providers["openai-compatible"], sel, 0, 0, true, noEnv)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	joined := strings.Join(sum.Notes, "\n")
	if !strings.Contains(joined, `select "m2" in pi with /model`) {
		t.Errorf("the note should name the default model, got %q", joined)
	}

	// A default the list does not carry is not named.
	sel.DefaultModel = "nope"
	sum, err = h.Apply(cat.Providers["openai-compatible"], sel, 0, 0, true, noEnv)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	joined = strings.Join(sum.Notes, "\n")
	if strings.Contains(joined, "/model") {
		t.Errorf("an unlisted default should not be named, got %q", joined)
	}
}

// TestModelKey verifies the alias takes precedence over the model name.
func TestModelKey(t *testing.T) {
	sel := spinloop.Selection{Provider: "openrouter", Model: "deepseek/deepseek-v4-pro"}
	if got := modelKey(sel); got != "deepseek/deepseek-v4-pro" {
		t.Errorf("no alias: modelKey = %q, want deepseek/deepseek-v4-pro", got)
	}

	sel.Alias = "my-model"
	if got := modelKey(sel); got != "my-model" {
		t.Errorf("with alias: modelKey = %q, want my-model", got)
	}
}

// A stored key is referenced by its file in the opencode config, and the note
// names that file rather than the variable.
func TestOpencodeApplyNamesTheStoredKeyFile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	auth := filepath.Join(home, ".unsloth", "studio", "auth")
	if err := os.MkdirAll(auth, 0o700); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(auth, ".cli_api_key_cli_0123abcd")
	if err := os.WriteFile(keyPath, []byte("sk-unsloth-stored\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Lookup("opencode")
	sel := spinloop.Selection{Provider: "unsloth", Alias: "inkling-2-mini", BaseURL: "http://127.0.0.1:8084/v1"}
	sum, err := h.Apply(cat.Providers["unsloth"], sel, 0, 0, true, func(string) string { return "" })
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	want := "API key read from " + keyPath + " when opencode runs."
	if !strings.Contains(strings.Join(sum.Notes, "\n"), want) {
		t.Errorf("notes = %q, want %q", sum.Notes, want)
	}
	config, err := os.ReadFile(sum.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(config), catalog.FileRef(keyPath)) || strings.Contains(string(config), "sk-unsloth-stored") {
		t.Errorf("config should reference the key file and not hold the key:\n%s", config)
	}
}

// TestOpencodeApplyWithManagedTokenFile checks that a selection carrying a
// managed token file — a gateway whose token spinloop holds — renders the
// block's key as a reference to that file rather than to the key variable, so
// a config loader started without the token still reads it, and that the note
// names the file. The token's value must appear nowhere.
func TestOpencodeApplyWithManagedTokenFile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Lookup("opencode")
	tokenPath := "/spinloop-test/gateway-tokens/gateway-gw-example"
	sel := spinloop.Selection{
		Provider:   "openai-compatible",
		Model:      "m1",
		BaseURL:    "https://gw.example/v1",
		APIKeyFile: tokenPath,
	}
	resolve := func(name string) string {
		if name == "OPENAI_API_KEY" {
			return "sekret"
		}
		return ""
	}
	sum, err := h.Apply(cat.Providers["openai-compatible"], sel, 0, 0, true, resolve)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	config, err := os.ReadFile(sum.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(config), catalog.FileRef(tokenPath)) {
		t.Errorf("config should reference the managed token file:\n%s", config)
	}
	if strings.Contains(string(config), "sekret") || strings.Contains(string(config), "{env:OPENAI_API_KEY}") {
		t.Errorf("config should hold neither the token nor the variable reference:\n%s", config)
	}
	want := "API key read from " + tokenPath + " when opencode runs."
	if !strings.Contains(strings.Join(sum.Notes, "\n"), want) {
		t.Errorf("notes = %q, want %q", sum.Notes, want)
	}
}

// TestPiAndLucinateIgnoreManagedTokenFile checks that the harnesses which
// resolve their key in the launched agent's own process ignore the field:
// neither config carries a file reference, Pi keeping its "$ENV_VAR"
// interpolation and lucinate its keyless connection.
func TestPiAndLucinateIgnoreManagedTokenFile(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	resolve := func(name string) string {
		if name == "OPENAI_API_KEY" {
			return "sekret"
		}
		return ""
	}
	sel := spinloop.Selection{
		Provider:   "openai-compatible",
		Model:      "m1",
		BaseURL:    "https://gw.example/v1",
		APIKeyFile: "/spinloop-test/gateway-tokens/gateway-gw-example",
	}

	pi, _ := Lookup("pi")
	piSum, err := pi.Apply(cat.Providers["openai-compatible"], sel, 0, 0, true, resolve)
	if err != nil {
		t.Fatalf("pi Apply: %v", err)
	}
	piConfig, err := os.ReadFile(piSum.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(piConfig), "{file:") {
		t.Errorf("pi config should carry no file reference:\n%s", piConfig)
	}
	if !strings.Contains(string(piConfig), "$OPENAI_API_KEY") {
		t.Errorf("pi config should keep the environment interpolation:\n%s", piConfig)
	}

	luc, _ := Lookup("lucinate")
	lucSum, err := luc.Apply(cat.Providers["openai-compatible"], sel, 0, 0, true, resolve)
	if err != nil {
		t.Fatalf("lucinate Apply: %v", err)
	}
	lucConfig, err := os.ReadFile(lucSum.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(lucConfig), "{file:") {
		t.Errorf("lucinate config should carry no file reference:\n%s", lucConfig)
	}
}
