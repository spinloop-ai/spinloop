package factory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	// The read file's path rides along: it names the directory whose
	// .env the run reads for its work list API's token.
	if hc.Path != filepath.Join(dir, "factory.yaml") {
		t.Errorf("the loaded file's path should be recorded, got %q", hc.Path)
	}
}

func TestLoadFactoryConfig_WorkflowDefault(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "factory.yaml")
	if err := os.WriteFile(path, []byte("workflow:\n  default: spinloop-ai/spinloop-workflows/design-build-review\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hc, err := LoadFactoryConfig(path, "")
	if err != nil {
		t.Fatalf("LoadFactoryConfig: %v", err)
	}
	if got := hc.DefaultWorkflow(); got != "spinloop-ai/spinloop-workflows/design-build-review" {
		t.Errorf("DefaultWorkflow() = %q", got)
	}
	if err := os.WriteFile(path, []byte("workflow: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hc, err = LoadFactoryConfig(path, "")
	if err != nil {
		t.Fatalf("an empty workflow section should parse: %v", err)
	}
	if got := hc.DefaultWorkflow(); got != "" {
		t.Errorf("an empty section should mean no default, got %q", got)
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

// The custom Runtime V2 fields ride in the same file: the project, runtime
// name and optional factory completion API address used by dispatch.
func TestLoadFactoryConfig_AgentcoreDeployFields(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "work.yaml")
	body := "dispatch-agentcore-project: ./proj\ndispatch-agentcore-runtime: strands\ndispatch-agentcore-factory-api-url: https://factory.example\n" +
		"model: qwen3.6-27b\ninstructions: be kind\n" +
		"max-iterations: 15\nmax-tokens: 20000\ntimeout-seconds: 300\n"
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	hc, err := LoadFactoryConfig("", itemsPath)
	if err != nil {
		t.Fatalf("LoadFactoryConfig: %v", err)
	}
	if hc.DispatchAgentcoreProject != "./proj" || hc.DispatchAgentcoreRuntime != "strands" || hc.DispatchAgentcoreFactoryAPIURL != "https://factory.example" {
		t.Errorf("the agentcore dispatch fields should be read, got %+v", hc)
	}
	if hc.Model != "qwen3.6-27b" || hc.Instructions != "be kind" {
		t.Errorf("the agentcore deploy fields should be read, got %+v", hc)
	}
	if hc.MaxIterations != 15 || hc.MaxTokens != 20000 || hc.TimeoutSeconds != 300 {
		t.Errorf("the per-invocation limits should be read, got %+v", hc)
	}
}

func TestLoadFactoryConfigRefusesManagedAgentcoreKeys(t *testing.T) {
	for _, key := range []string{"dispatch-agentcore-harness", "memory", "skills"} {
		dir := t.TempDir()
		itemsPath := filepath.Join(dir, "work.yaml")
		body := key + ":\n"
		if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadFactoryConfig("", itemsPath); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("managed key %q was not refused: %v", key, err)
		}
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

func TestLoadFactoryConfig_TheWorkspaceSectionParses(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "work.yaml")
	if err := os.WriteFile(itemsPath, []byte("- id: a\n  instructions: do\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "factory.yaml")
	body := "workspace:\n  store: s3\n  bucket: my-workspaces\n  prefix: fleets/main\n  create-if-not-exists: true\n  excludes:\n    - node_modules\n    - target\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	hc, err := LoadFactoryConfig(cfgPath, itemsPath)
	if err != nil {
		t.Fatalf("LoadFactoryConfig: %v", err)
	}
	if hc.Workspace == nil {
		t.Fatal("the workspace section was not read")
	}
	if hc.Workspace.StoreName() != "s3" || hc.Workspace.Bucket != "my-workspaces" || hc.Workspace.Prefix != "fleets/main" {
		t.Errorf("the workspace section was read wrong: %+v", hc.Workspace)
	}
	if len(hc.Workspace.Excludes) != 2 || hc.Workspace.Excludes[1] != "target" {
		t.Errorf("the excludes were read wrong: %v", hc.Workspace.Excludes)
	}
	if !hc.Workspace.CreateIfNotExists {
		t.Error("create-if-not-exists: true should read through to the deploy's permission")
	}
}

// The word to create is the file's to give and nobody else's: absent,
// the deploy creates nothing, however the store came to be s3.
func TestLoadFactoryConfig_CreateBucketDefaultsToFalse(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "work.yaml")
	if err := os.WriteFile(itemsPath, []byte("- id: a\n  instructions: do\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "factory.yaml")
	if err := os.WriteFile(cfgPath, []byte("workspace:\n  store: s3\n  bucket: my-workspaces\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hc, err := LoadFactoryConfig(cfgPath, itemsPath)
	if err != nil {
		t.Fatalf("LoadFactoryConfig: %v", err)
	}
	if hc.Workspace.CreateIfNotExists {
		t.Error("the word to create must not be defaulted on: the default is false")
	}
}

func TestLoadFactoryConfig_NoWorkspaceSectionMeansTheLocalStore(t *testing.T) {
	dir := t.TempDir()
	itemsPath := filepath.Join(dir, "work.yaml")
	if err := os.WriteFile(itemsPath, []byte("- id: a\n  instructions: do\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hc, err := LoadFactoryConfig("", itemsPath)
	if err != nil {
		t.Fatalf("LoadFactoryConfig: %v", err)
	}
	if hc.Workspace.StoreName() != "local" {
		t.Errorf("the absent section should be the local store, got %q", hc.Workspace.StoreName())
	}
}

func TestLoadFactoryConfig_ARefusedWorkspaceNamesTheFix(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"unknown store", "workspace:\n  store: nfs\n", "workspace.store is local or s3"},
		{"s3 without a bucket", "workspace:\n  store: s3\n", "set workspace.bucket"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			itemsPath := filepath.Join(dir, "work.yaml")
			if err := os.WriteFile(itemsPath, []byte("- id: a\n  instructions: do\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			cfgPath := filepath.Join(dir, "factory.yaml")
			if err := os.WriteFile(cfgPath, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadFactoryConfig(cfgPath, itemsPath)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the refusal %v does not name %q", err, tc.want)
			}
		})
	}
}

func TestCheckWorkspaceDispatch(t *testing.T) {
	s3 := &WorkspaceConfig{Store: "s3", Bucket: "b"}
	local := &WorkspaceConfig{Store: "local"}
	none := &WorkspaceConfig{}
	for _, tc := range []struct {
		name      string
		workspace *WorkspaceConfig
		backend   string
		wantErr   bool
	}{
		{"agentcore with the local store is refused", local, "agentcore", true},
		{"agentcore with no section is refused", none, "agentcore", true},
		{"agentcore with s3 stands", s3, "agentcore", false},
		{"bare with the local store stands", local, "bare", false},
		{"bare with s3 stands", s3, "bare", false},
		{"docker with s3 stands", s3, "docker", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hc := FactoryConfig{Workspace: tc.workspace}
			err := CheckWorkspaceDispatch(hc, tc.backend)
			if tc.wantErr && err == nil {
				t.Fatal("the combination was allowed")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("the combination was refused: %v", err)
			}
			if err != nil {
				// The refusal names the field and the fix.
				for _, want := range []string{"workspace.store", "workspace.bucket", "s3"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("the refusal %v does not name %q", err, want)
					}
				}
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

func TestLoadFactoryConfig_GatewayPatience(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "factory.yaml")
	itemsPath := filepath.Join(dir, "work.yaml")
	if err := os.WriteFile(path, []byte("gateway-patience: 10m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hc, err := LoadFactoryConfig(path, itemsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := hc.GatewayPatienceDuration(); got != 10*time.Minute {
		t.Errorf("the file's patience resolves for the run, got %v", got)
	}

	for _, content := range []string{"gateway-patience: soon\n", "gateway-patience: -5m\n"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadFactoryConfig(path, itemsPath); err == nil || !strings.Contains(err.Error(), "gateway-patience") {
			t.Errorf("%q is refused naming the field, got %v", content, err)
		}
	}

	empty, err := LoadFactoryConfig("", filepath.Join(t.TempDir(), "work.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if got := empty.GatewayPatienceDuration(); got != 0 {
		t.Errorf("no file and no section waits indefinitely, got %v", got)
	}
}
