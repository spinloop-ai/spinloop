package factory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadFactoryConfig_DefaultBesideItemsFile(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "work.yaml")
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"),
		[]byte("env:\n  FOO: bar\nstartup: echo hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hc, err := LoadFactoryConfig("", itemsPath)
	if err != nil {
		t.Fatalf("LoadFactoryConfig: %v", err)
	}
	if hc.Env["FOO"] != "bar" || hc.Startup != "echo hi" {
		t.Errorf("the default factory.yaml beside the items file should be read, got %+v", hc)
	}
}

// The concurrency section parses into the limits the run admits under: a
// total and per-tag limits, each as declared.
func TestLoadFactoryConfig_TheConcurrencySectionParses(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "work.yaml")
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"),
		[]byte("concurrency:\n  total: 2\n  tags:\n    kind=batch: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hc, err := LoadFactoryConfig("", itemsPath)
	if err != nil {
		t.Fatalf("LoadFactoryConfig: %v", err)
	}
	if hc.Concurrency == nil {
		t.Fatal("the concurrency section was not read")
	}
	if hc.Concurrency.Total == nil || *hc.Concurrency.Total != 2 {
		t.Errorf("the total should parse, got %+v", hc.Concurrency.Total)
	}
	if hc.Concurrency.Tags["kind=batch"] != 1 {
		t.Errorf("the per-tag limit should parse, got %+v", hc.Concurrency.Tags)
	}
}

// A file that declares no concurrency section declares no limits: the run
// admits without a declared bound.
func TestLoadFactoryConfig_NoConcurrencySectionMeansNoLimits(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "work.yaml")
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"),
		[]byte("dispatch: bare\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hc, err := LoadFactoryConfig("", itemsPath)
	if err != nil {
		t.Fatalf("LoadFactoryConfig: %v", err)
	}
	if hc.Concurrency != nil {
		t.Errorf("no section should mean no limits, got %+v", hc.Concurrency)
	}
}

// Each limit the run cannot honour is refused before the command works an
// item, naming the entry it refuses: a non-positive total, a non-positive
// per-tag limit, and a key that is not a tag.
func TestLoadFactoryConfig_ARefusedLimitNamesTheEntry(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "work.yaml")
	for name, body := range map[string]string{
		"a non-positive total":         "concurrency:\n  total: 0\n",
		"a non-positive per-tag limit": "concurrency:\n  tags:\n    kind=batch: -1\n",
		"a key that is not a tag":      "concurrency:\n  tags:\n    batch: 1\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadFactoryConfig("", itemsPath)
		if err == nil || !strings.Contains(err.Error(), "concurrency") {
			t.Errorf("%s should be refused naming the entry, got %v", name, err)
		}
	}
}

func TestLoadFactoryConfig_ExplicitFlagOverridesDefault(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "work.yaml")
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"),
		[]byte("env:\n  FOO: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	named := filepath.Join(dir, "other.yaml")
	if err := os.WriteFile(named, []byte("env:\n  FOO: named\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hc, err := LoadFactoryConfig(named, itemsPath)
	if err != nil {
		t.Fatalf("LoadFactoryConfig: %v", err)
	}
	if hc.Env["FOO"] != "named" {
		t.Errorf("the flag's file should be read in preference to the default, got %+v", hc)
	}
}

func TestLoadFactoryConfig_NeitherPresentChangesNothing(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "work.yaml")
	hc, err := LoadFactoryConfig("", itemsPath)
	if err != nil {
		t.Fatalf("no factory.yaml at all should not be an error: %v", err)
	}
	if hc.hasLifecycle() || len(hc.Env) != 0 {
		t.Errorf("a zero FactoryConfig was expected, got %+v", hc)
	}
}

func TestLoadFactoryConfig_UnparsableFileFails(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "work.yaml")
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte("not: [valid: yaml"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadFactoryConfig("", itemsPath)
	if err == nil || !strings.Contains(err.Error(), "factory.yaml") {
		t.Errorf("an unparsable factory.yaml should fail naming it, got %v", err)
	}
}

func TestLoadFactoryConfig_ARelativeBaseDirResolvesAgainstFactoryYamlsOwnDirectory(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "sub", "work.yaml")
	if err := os.MkdirAll(filepath.Dir(itemsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(itemsPath), "factory.yaml"),
		[]byte("baseDir: ../items\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hc, err := LoadFactoryConfig("", itemsPath)
	if err != nil {
		t.Fatalf("LoadFactoryConfig: %v", err)
	}
	want := filepath.Join(dir, "items")
	if hc.BaseDir != want {
		t.Errorf("baseDir = %q, want %q (resolved against factory.yaml's own directory)", hc.BaseDir, want)
	}
}

func TestLoadFactoryConfig_AnAbsoluteBaseDirIsUnchanged(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "work.yaml")
	abs := filepath.Join(dir, "elsewhere")
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"),
		[]byte("baseDir: "+abs+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hc, err := LoadFactoryConfig("", itemsPath)
	if err != nil {
		t.Fatalf("LoadFactoryConfig: %v", err)
	}
	if hc.BaseDir != abs {
		t.Errorf("an absolute baseDir should be unchanged, got %q, want %q", hc.BaseDir, abs)
	}
}

// The agentcore deploy's fields ride in the same file: the project and
// the harness name the dispatch reads, and the deploy configuration
// `spinloop runtime deploy` reads and the factory never consults.
func TestLoadFactoryConfig_AgentcoreDeployFields(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "work.yaml")
	body := "dispatch-agentcore-project: ./proj\ndispatch-agentcore-harness: my-harness\n" +
		"model: qwen3.6-27b\nmemory: off\ninstructions: be kind\nskills: '[]'\n" +
		"max-iterations: 15\nmax-tokens: 20000\ntimeout-seconds: 300\n"
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	hc, err := LoadFactoryConfig("", itemsPath)
	if err != nil {
		t.Fatalf("LoadFactoryConfig: %v", err)
	}
	if hc.DispatchAgentcoreProject != "./proj" || hc.DispatchAgentcoreHarness != "my-harness" {
		t.Errorf("the agentcore dispatch fields should be read, got %+v", hc)
	}
	if hc.Model != "qwen3.6-27b" || hc.Memory != "off" || hc.Instructions != "be kind" || hc.Skills != "[]" {
		t.Errorf("the agentcore deploy fields should be read, got %+v", hc)
	}
	if hc.MaxIterations != 15 || hc.MaxTokens != 20000 || hc.TimeoutSeconds != 300 {
		t.Errorf("the per-invocation limits should be read, got %+v", hc)
	}
}

func TestResolveItemDir(t *testing.T) {
	for _, tc := range []struct {
		name, baseDir, dir, want string
	}{
		{"no baseDir", "", "./parser", "./parser"},
		{"relative dir joins baseDir", "/base", "parser", "/base/parser"},
		{"absolute dir is unaffected", "/base", "/elsewhere/parser", "/elsewhere/parser"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveItemDir(tc.baseDir, tc.dir); got != tc.want {
				t.Errorf("ResolveItemDir(%q, %q) = %q, want %q", tc.baseDir, tc.dir, got, tc.want)
			}
		})
	}
}

func TestCheckFactoryEnvCollision(t *testing.T) {
	if err := CheckFactoryEnvCollision(map[string]string{"OPENAI_API_KEY": "x"}); err == nil {
		t.Error("an entry naming the token's own variable should be refused")
	}
	if err := CheckFactoryEnvCollision(map[string]string{"SOME_OTHER_VAR": "x"}); err != nil {
		t.Errorf("an unrelated entry should not be refused: %v", err)
	}
}
