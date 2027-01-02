package runtime

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testRuntimeOptions(project string) DeployOptions {
	return DeployOptions{
		Project: project, Name: "strands", Model: "qwen3.6-27b",
		GatewayURL:          "https://gw.example/v1",
		GatewaySecretArn:    "arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/gateway-abc123",
		FactoryAPISecretArn: "arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123",
		FactoryAPIURL:       "https://factory.example", Region: "us-east-1",
		Prompt: "Be concise.",
		Workspace: WorkspaceConfig{
			Bucket: "workspaces", Prefix: "workspaces",
			LogsBucket: "logs", LogsPrefix: "logs",
		},
		MaxIterations: 25, MaxTokens: 4096, TimeoutSeconds: 600,
	}
}

func writeRuntimeRegistry(t *testing.T, project, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(project, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "agentcore", "agentcore.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRuntimeProject(t *testing.T) {
	if err := ValidateRuntimeProject(""); err == nil {
		t.Fatal("an empty project should fail")
	}
	dir := t.TempDir()
	if err := ValidateRuntimeProject(dir); err == nil || !strings.Contains(err.Error(), "agentcore create") {
		t.Fatalf("a directory without the CLI registry should name the create fix: %v", err)
	}
	writeRuntimeRegistry(t, dir, `{"name":"p","runtimes":[]}`)
	if err := ValidateRuntimeProject(dir); err != nil {
		t.Fatalf("a CLI project should pass: %v", err)
	}
}

func TestProjectRuntimeExists(t *testing.T) {
	dir := t.TempDir()
	if ProjectRuntimeExists(dir, "strands") {
		t.Fatal("a missing registry is not a runtime")
	}
	writeRuntimeRegistry(t, dir, `{"name":"p","runtimes":[{"name":"strands"}],"harnesses":[{"name":"strands"}]}`)
	if !ProjectRuntimeExists(dir, "strands") || ProjectRuntimeExists(dir, "other") {
		t.Fatal("runtime lookup should use runtimes, not managed harnesses")
	}
}

func TestAddRuntimeArgs_CustomV2WithoutCredentials(t *testing.T) {
	opts := testRuntimeOptions(t.TempDir())
	args, err := AddRuntimeArgs(opts)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"add runtime --name strands", "--language typescript", "--protocol HTTP",
		"--platform-version V2", "--environment-variables", "SPINLOOP_GATEWAY_SECRET_ARN",
		"SPINLOOP_MODEL", "SPINLOOP_WORKSPACE_BUCKET", "--region us-east-1",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("arguments missing %q: %s", want, joined)
		}
	}
	for _, forbidden := range []string{"add harness", "harness.yaml", "api-key", "apiKey", "the-gateway-token"} {
		if strings.Contains(joined, forbidden) {
			t.Errorf("managed or credential material appeared in arguments: %s", joined)
		}
	}
	var env map[string]string
	for i, arg := range args {
		if arg == "--environment-variables" {
			if err := json.Unmarshal([]byte(args[i+1]), &env); err != nil {
				t.Fatal(err)
			}
		}
	}
	if env["SPINLOOP_MODEL"] != opts.Model || env["SPINLOOP_GATEWAY_URL"] != opts.GatewayURL {
		t.Errorf("non-secret environment was not preserved: %+v", env)
	}
	if _, ok := env["SPINLOOP_GATEWAY_TOKEN"]; ok {
		t.Error("a token environment variable must not be generated")
	}
}

func TestAddRuntimeArgs_RequiresCustomConfiguration(t *testing.T) {
	opts := testRuntimeOptions(t.TempDir())
	opts.Name = ""
	if _, err := AddRuntimeArgs(opts); err == nil {
		t.Fatal("a missing runtime name should fail")
	}
	opts = testRuntimeOptions(t.TempDir())
	opts.GatewaySecretArn = ""
	if _, err := AddRuntimeArgs(opts); err == nil {
		t.Fatal("a missing secret reference should fail")
	}
	opts = testRuntimeOptions(t.TempDir())
	opts.Workspace.Bucket = ""
	if _, err := AddRuntimeArgs(opts); err == nil {
		t.Fatal("a missing workspace should fail")
	}
}

func TestRuntimePolicy_IsScopedAndHasNoDynamoDB(t *testing.T) {
	opts := testRuntimeOptions(t.TempDir())
	data, err := json.Marshal(RuntimePolicy(opts))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"s3:GetObject", "s3:PutObject", "s3:ListBucket", "SpinloopWorkspaceList", "SpinloopLogsList", "s3:prefix", "secretsmanager:GetSecretValue", opts.GatewaySecretArn} {
		if !strings.Contains(text, want) {
			t.Errorf("policy missing %q: %s", want, text)
		}
	}
	for _, forbidden := range []string{"dynamodb", "DynamoDB", "s3:*", "s3:DeleteObject", "\"Action\": \"*\""} {
		if strings.Contains(text, forbidden) {
			t.Errorf("policy contains an unscoped or state-table permission %q: %s", forbidden, text)
		}
	}
	var policy PolicyDocument
	if err := json.Unmarshal(data, &policy); err != nil {
		t.Fatal(err)
	}
	for _, statement := range policy.Statement {
		for _, action := range statement.Action {
			if action != "s3:ListBucket" {
				continue
			}
			condition, ok := statement.Condition["StringLike"].(map[string]any)
			if !ok {
				t.Errorf("ListBucket statement %s has no prefix condition: %+v", statement.Sid, statement)
				continue
			}
			prefixes, ok := condition["s3:prefix"].([]any)
			if !ok || len(prefixes) != 1 {
				t.Errorf("ListBucket statement %s is not prefix-scoped: %+v", statement.Sid, statement)
				continue
			}
			prefix, ok := prefixes[0].(string)
			if !ok || !strings.HasSuffix(prefix, "/*") {
				t.Errorf("ListBucket statement %s is not prefix-scoped: %+v", statement.Sid, statement)
			}
		}
	}
}

func TestWritePolicyAndScaffold(t *testing.T) {
	project := t.TempDir()
	writeRuntimeRegistry(t, project, `{"name":"p","runtimes":[]}`)
	opts := testRuntimeOptions(project)
	policyPath, err := WritePolicy(project, opts)
	if err != nil {
		t.Fatal(err)
	}
	if policyPath != "../../agentcore/spinloop-strands-policy.json" {
		t.Fatalf("policy path = %q", policyPath)
	}
	if err := WriteScaffold(project, opts); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(project, "app", "strands")
	main, err := os.ReadFile(filepath.Join(dir, "src", "main.ts"))
	if err != nil {
		t.Fatal(err)
	}
	entrypoint, err := os.ReadFile(filepath.Join(dir, "main.ts"))
	if err != nil {
		t.Fatal(err)
	}
	server, err := os.ReadFile(filepath.Join(dir, "src", "infrastructure", "http", "server.ts"))
	if err != nil {
		t.Fatal(err)
	}
	execution, err := os.ReadFile(filepath.Join(dir, "src", "application", "attempt-execution.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(entrypoint), "import './src/main.js';") {
		t.Error("root main.ts does not delegate to the src implementation")
	}
	generatedRuntime := string(main) + string(server) + string(execution)
	for _, want := range []string{"/invocations", "/ping", "202", "activeAttempts.start", "activeAttempts.complete", "runAgent", "completeAttempt", "staged", "activeAttempts", "identity conflict", "duplicate"} {
		if !strings.Contains(generatedRuntime, want) {
			t.Errorf("generated runtime missing %q", want)
		}
	}
	completion, err := os.ReadFile(filepath.Join(dir, "src", "completion.ts"))
	if err != nil {
		t.Fatal(err)
	}
	invocation, err := os.ReadFile(filepath.Join(dir, "src", "invocation.ts"))
	if err != nil {
		t.Fatal(err)
	}
	generatedContract := string(completion) + string(invocation)
	for _, want := range []string{"idempotency-key", "factoryApiSecretArn", "GetSecretValueCommand", "PutObjectCommand", "s3://", "workspaceCommitted", "240_000", "clearFactoryApiCredential"} {
		if !strings.Contains(generatedContract, want) {
			t.Errorf("generated completion contract missing %q", want)
		}
	}
	if strings.Contains(string(completion), "DynamoDBClient") {
		t.Error("the completion client must not use DynamoDB")
	}
	if strings.Contains(string(completion), "factoryApiToken") {
		t.Error("the completion client must not carry a raw attempt credential")
	}
	model, err := os.ReadFile(filepath.Join(dir, "src", "model", "load.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(model), "GetSecretValueCommand") || !strings.Contains(string(model), "apiKey: gatewayToken") {
		t.Error("the model should refresh its gateway credential from Secrets Manager")
	}
	pkg, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\"node\": \"22.x\"", "@strands-agents/sdk", "x-spinloop-managed", "\"main\": \"main.ts\"", "tsx watch main.ts", "tsx main.ts"} {
		if !strings.Contains(string(pkg), want) {
			t.Errorf("package.json missing %q", want)
		}
	}
	var manifest map[string]any
	if err := json.Unmarshal(pkg, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest["name"] != "strands" || manifest["scaffoldContractVersion"] != float64(ScaffoldContractVersion) {
		t.Errorf("package metadata was not rendered from deployment options: %+v", manifest)
	}
	if strings.Contains(string(pkg), "%s") || strings.Contains(string(pkg), "%d") {
		t.Error("package.json still contains formatting placeholders")
	}
	agent, err := os.ReadFile(filepath.Join(dir, "src", "agent.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(agent), "__SYSTEM_PROMPT__") {
		t.Error("agent.ts still contains an inline prompt placeholder")
	}
	tsconfig, err := os.ReadFile(filepath.Join(dir, "tsconfig.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\"rootDir\": \".\"", "\"include\": [\"main.ts\", \"src/**/*.ts\"]"} {
		if !strings.Contains(string(tsconfig), want) {
			t.Errorf("tsconfig.json missing %q", want)
		}
	}
	all := string(main) + string(completion) + string(model) + string(pkg)
	if strings.Contains(all, "the-gateway-token") {
		t.Error("a credential appeared in the generated scaffold")
	}
}

func TestWriteScaffold_RefusesHandWrittenFiles(t *testing.T) {
	project := t.TempDir()
	opts := testRuntimeOptions(project)
	dir := filepath.Join(project, "app", "strands")
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "src", "main.ts")
	if err := os.WriteFile(path, []byte("// my own agent\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteScaffold(project, opts); err == nil || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Fatalf("hand-written code should be protected: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "// my own agent\n" {
		t.Fatalf("hand-written file was changed: %q, %v", data, err)
	}
}

func TestWriteScaffold_ReplacesLegacyRootEntrypoint(t *testing.T) {
	project := t.TempDir()
	opts := testRuntimeOptions(project)
	dir := writeLegacyFlatScaffold(t, project, opts)
	if err := WriteScaffold(project, opts); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "main.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "const invocationSchema") || !strings.Contains(string(data), "import './src/main.js';") {
		t.Fatalf("legacy root entrypoint was not replaced: %q", data)
	}
}

func writeLegacyFlatScaffold(t *testing.T, project string, opts DeployOptions) string {
	t.Helper()
	dir := filepath.Join(project, "app", "strands")
	if err := WriteScaffold(project, opts); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"types.ts", "invocation.ts", "keys.ts", "signal.ts", "workspace.ts", "agent.ts", "completion.ts"} {
		data, err := os.ReadFile(filepath.Join(dir, "src", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	modelData, err := os.ReadFile(filepath.Join(dir, "src", "model", "load.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "model"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "model", "load.ts"), modelData, 0o600); err != nil {
		t.Fatal(err)
	}
	mainData, err := os.ReadFile(filepath.Join(dir, "src", "main.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.ts"), mainData, 0o600); err != nil {
		t.Fatal(err)
	}
	tsconfigPath := filepath.Join(dir, "tsconfig.json")
	tsconfigData, err := os.ReadFile(tsconfigPath)
	if err != nil {
		t.Fatal(err)
	}
	legacyTSConfig := strings.Replace(string(tsconfigData), `"include": ["main.ts", "src/**/*.ts"]`, `"include": ["**/*.ts"]`, 1)
	if legacyTSConfig == string(tsconfigData) {
		t.Fatal("could not construct the legacy tsconfig fixture")
	}
	if err := os.WriteFile(tsconfigPath, []byte(legacyTSConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dir, "src")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestWriteScaffold_MigratesCompleteLegacyFlatLayout(t *testing.T) {
	project := t.TempDir()
	opts := testRuntimeOptions(project)
	dir := writeLegacyFlatScaffold(t, project, opts)
	opts.Prompt = "Updated deployment prompt."
	if err := WriteScaffold(project, opts); err != nil {
		t.Fatalf("migrating a pristine legacy scaffold: %v", err)
	}
	for _, name := range []string{"types.ts", "invocation.ts", "keys.ts", "signal.ts", "workspace.ts", "agent.ts", "completion.ts", "model/load.ts"} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name))); !os.IsNotExist(err) {
			t.Errorf("legacy flat module %s remains after migration (err = %v)", name, err)
		}
	}
	root, err := os.ReadFile(filepath.Join(dir, "main.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(root), "import './src/main.js';") {
		t.Error("legacy root implementation was not replaced by the CodeZip shim")
	}
	config, err := os.ReadFile(filepath.Join(dir, "spinloop.config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(config), "Updated deployment prompt.") {
		t.Error("migration did not apply the updated deployment prompt")
	}
	agent, err := os.ReadFile(filepath.Join(dir, "src", "agent.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(agent), "__SYSTEM_PROMPT__") {
		t.Error("generated agent still contains an inline prompt placeholder")
	}
}

func TestWriteScaffold_RefusesUnsafeLegacyModuleBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		name     string
		modified bool
	}{
		{name: "hand-written"},
		{name: "modified generated", modified: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := t.TempDir()
			opts := testRuntimeOptions(project)
			dir := writeLegacyFlatScaffold(t, project, opts)
			rootPath := filepath.Join(dir, "main.ts")
			rootBefore, err := os.ReadFile(rootPath)
			if err != nil {
				t.Fatal(err)
			}
			agentPath := filepath.Join(dir, "agent.ts")
			agentBefore, err := os.ReadFile(agentPath)
			if err != nil {
				t.Fatal(err)
			}
			agentBody := "// my own legacy agent\n"
			if tc.modified {
				agentBody = string(agentBefore) + "// local edit\n"
			}
			if err := os.WriteFile(agentPath, []byte(agentBody), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := WriteScaffold(project, opts); err == nil {
				t.Fatal("expected an unsafe legacy module to be refused")
			}
			rootAfter, err := os.ReadFile(rootPath)
			if err != nil || string(rootAfter) != string(rootBefore) {
				t.Fatalf("root entrypoint changed during refusal: %q, %v", rootAfter, err)
			}
			agentAfter, err := os.ReadFile(agentPath)
			if err != nil || string(agentAfter) != agentBody {
				t.Fatalf("legacy module changed during refusal: %q, %v", agentAfter, err)
			}
			if _, err := os.Stat(filepath.Join(dir, "src", "main.ts")); !os.IsNotExist(err) {
				t.Fatalf("new scaffold was written during refusal (err = %v)", err)
			}
		})
	}
}

func TestWriteScaffold_UpdatesDeploymentPrompt(t *testing.T) {
	project := t.TempDir()
	opts := testRuntimeOptions(project)
	if err := WriteScaffold(project, opts); err != nil {
		t.Fatal(err)
	}
	opts.Prompt = "Updated deployment prompt."
	if err := WriteScaffold(project, opts); err != nil {
		t.Fatalf("updating the deployment-owned prompt: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(project, "app", "strands", "spinloop.config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "Updated deployment prompt.") {
		t.Error("deployment prompt was not updated")
	}
}

func TestWriteScaffold_RefusesModifiedCurrentEntrypoint(t *testing.T) {
	project := t.TempDir()
	opts := testRuntimeOptions(project)
	if err := WriteScaffold(project, opts); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(project, "app", "strands")
	path := filepath.Join(dir, "src", "main.ts")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	modified := string(data) + "// local edit\n"
	if err := os.WriteFile(path, []byte(modified), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteScaffold(project, opts); err == nil || !strings.Contains(err.Error(), "modified generated file") {
		t.Fatalf("modified current entrypoint error = %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != modified {
		t.Fatalf("modified current entrypoint was changed: %q, %v", after, err)
	}
}

func TestWriteScaffold_RefusesModifiedLegacyRootEntrypoint(t *testing.T) {
	project := t.TempDir()
	opts := testRuntimeOptions(project)
	dir := writeLegacyFlatScaffold(t, project, opts)
	path := filepath.Join(dir, "main.ts")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	modified := string(data) + "// local edit\n"
	if err := os.WriteFile(path, []byte(modified), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteScaffold(project, opts); err == nil || !strings.Contains(err.Error(), "modified generated file") {
		t.Fatalf("modified legacy root entrypoint error = %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != modified {
		t.Fatalf("modified legacy root entrypoint was changed: %q, %v", after, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "src", "main.ts")); !os.IsNotExist(err) {
		t.Fatalf("new entrypoint was written during refusal (err = %v)", err)
	}
}

func TestWriteScaffold_RefusalLeavesWholeApplicationUnchanged(t *testing.T) {
	project := t.TempDir()
	opts := testRuntimeOptions(project)
	dir := filepath.Join(project, "app", "strands")
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	referenceDir := writeReviewScaffold(t)
	rootBody, err := os.ReadFile(filepath.Join(referenceDir, "main.ts"))
	if err != nil {
		t.Fatal(err)
	}
	typesBody, err := os.ReadFile(filepath.Join(referenceDir, "src", "types.ts"))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		filepath.Join(dir, "main.ts"):         string(rootBody),
		filepath.Join(dir, "src", "types.ts"): string(typesBody),
		filepath.Join(dir, "src", "main.ts"):  "// my own agent\n",
	}
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := WriteScaffold(project, opts); err == nil {
		t.Fatal("expected the hand-written src/main.ts to be refused")
	}
	for path, want := range files {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Errorf("file %s changed during refusal: %q, %v", path, data, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "src", "agent.ts")); !os.IsNotExist(err) {
		t.Fatalf("a later scaffold file was written during refusal (err = %v)", err)
	}
}

func TestWriteScaffold_RefusesModifiedLegacyWorkspace(t *testing.T) {
	project := t.TempDir()
	opts := testRuntimeOptions(project)
	dir := filepath.Join(project, "app", "strands")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "pnpm-workspace.yaml")
	body := "# spinloop-managed by spinloop runtime deploy.\nallowBuilds:\n  esbuild: true\n# local edit\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteScaffold(project, opts); err == nil || !strings.Contains(err.Error(), "modified legacy file") {
		t.Fatalf("modified generated workspace error = %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != body {
		t.Fatalf("modified workspace was changed: %q, %v", data, err)
	}
}

func TestWriteScaffold_RemovesOnlyGeneratedLegacyWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name        string
		body        string
		wantRemoved bool
	}{
		{name: "generated", body: "# spinloop-managed by spinloop runtime deploy.\nallowBuilds:\n  esbuild: true\n", wantRemoved: true},
		{name: "hand-written", body: "# my workspace settings\n", wantRemoved: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := t.TempDir()
			opts := testRuntimeOptions(project)
			dir := filepath.Join(project, "app", "strands")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "pnpm-workspace.yaml")
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := WriteScaffold(project, opts); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if tc.wantRemoved {
				if !os.IsNotExist(err) {
					t.Fatalf("obsolete generated workspace was not removed: %v", err)
				}
				return
			}
			if err != nil || string(data) != tc.body {
				t.Fatalf("hand-written workspace was changed: %q, %v", data, err)
			}
		})
	}
}

func TestScaffoldTransactionRollbackRestoresFilesAndDirectories(t *testing.T) {
	root := t.TempDir()
	existing := filepath.Join(root, "existing.txt")
	if err := os.WriteFile(existing, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	newPath := filepath.Join(root, "newdir", "new.txt")
	blocker := filepath.Join(root, "blocker")
	if err := os.WriteFile(blocker, []byte("blocker"), 0o600); err != nil {
		t.Fatal(err)
	}
	transaction := scaffoldTransaction{}
	if err := transaction.apply(scaffoldMutation{
		path: existing, body: []byte("after"),
		state: scaffoldFileState{data: []byte("before"), mode: 0o600, exists: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := transaction.apply(scaffoldMutation{path: newPath, body: []byte("new")}); err != nil {
		t.Fatal(err)
	}
	if err := transaction.apply(scaffoldMutation{path: filepath.Join(blocker, "child.txt"), body: []byte("bad")}); err == nil {
		t.Fatal("expected the invalid nested path to fail")
	} else {
		_ = transaction.rollback(err)
	}
	data, err := os.ReadFile(existing)
	if err != nil || string(data) != "before" {
		t.Fatalf("existing file was not restored: %q, %v", data, err)
	}
	for _, path := range []string{newPath, filepath.Join(root, "newdir")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("partial path %s remains after rollback (err = %v)", path, err)
		}
	}
	data, err = os.ReadFile(blocker)
	if err != nil || string(data) != "blocker" {
		t.Fatalf("unrelated blocker changed during rollback: %q, %v", data, err)
	}
}

func TestWriteScaffold_PreservesAgentCoreReadme(t *testing.T) {
	project := t.TempDir()
	writeRuntimeRegistry(t, project, `{"name":"p","runtimes":[]}`)
	opts := testRuntimeOptions(project)
	dir := filepath.Join(project, "app", "strands")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "README.md")
	cliDoc := "# AgentCore runtime prompt\n"
	if err := os.WriteFile(path, []byte(cliDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteScaffold(project, opts); err != nil {
		t.Fatalf("CLI-generated README blocked scaffolding: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != cliDoc {
		t.Fatalf("CLI README was changed: %q, %v", data, err)
	}
}

func TestConfigureRuntime_PreservesUnrelatedConfiguration(t *testing.T) {
	project := t.TempDir()
	writeRuntimeRegistry(t, project, `{
  "name":"p",
  "runtimes":[{"name":"strands","runtimeVersion":"NODE_20","envVars":[{"name":"USER_VALUE","value":"keep"},{"name":"SPINLOOP_MODEL","value":"old"}],"additionalPolicies":["user-policy.json"]}],
  "harnesses":[{"name":"keep-me"}]
}`)
	opts := testRuntimeOptions(project)
	opts.PolicyPath = "agentcore/spinloop-strands-policy.json"
	if err := ConfigureRuntime(project, opts); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(project, "agentcore", "agentcore.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Runtimes []struct {
			RuntimeVersion  string `json:"runtimeVersion"`
			PlatformVersion string `json:"platformVersion"`
			EnvVars         []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"envVars"`
			AdditionalPolicies []string `json:"additionalPolicies"`
		} `json:"runtimes"`
		Harnesses []map[string]any `json:"harnesses"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Runtimes) != 1 || doc.Runtimes[0].RuntimeVersion != "NODE_22" || doc.Runtimes[0].PlatformVersion != "V2" {
		t.Fatalf("runtime was not reconciled to Node 22 V2: %+v", doc.Runtimes)
	}
	values := map[string]string{}
	for _, env := range doc.Runtimes[0].EnvVars {
		values[env.Name] = env.Value
	}
	if values["USER_VALUE"] != "keep" || values["SPINLOOP_MODEL"] != opts.Model {
		t.Errorf("environment reconciliation dropped or retained the wrong values: %+v", values)
	}
	if len(doc.Runtimes[0].AdditionalPolicies) != 2 || len(doc.Harnesses) != 1 {
		t.Errorf("unrelated registry entries were lost: %+v", doc)
	}
}

func TestDeploymentMetadataRoundTrip(t *testing.T) {
	project := t.TempDir()
	opts := testRuntimeOptions(project)
	deployment := NewDeployment(opts, DeployedState)
	deployment.RuntimeArn = "arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc"
	if err := WriteDeployment(project, deployment); err != nil {
		t.Fatal(err)
	}
	got, err := ReadDeployment(project)
	if err != nil {
		t.Fatal(err)
	}
	if got.Runtime != "strands" || got.RuntimeArn != deployment.RuntimeArn || got.Endpoint != opts.GatewayURL {
		t.Errorf("metadata did not round trip: %+v", got)
	}
	if _, err := os.Stat(MetadataPath(project)); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadDeployment(t.TempDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing metadata should wrap os.ErrNotExist: %v", err)
	}
}

func TestResolveRegion_PrefersExplicitEnvironmentAndTarget(t *testing.T) {
	project := t.TempDir()
	if got, err := ResolveRegion(project, "eu-west-1"); err != nil || got != "eu-west-1" {
		t.Fatalf("explicit region = %q, %v", got, err)
	}
	t.Setenv("AWS_REGION", "us-west-2")
	t.Setenv("AWS_DEFAULT_REGION", "")
	if got, err := ResolveRegion(project, ""); err != nil || got != "us-west-2" {
		t.Fatalf("environment region = %q, %v", got, err)
	}
	t.Setenv("AWS_REGION", "")
	if err := os.MkdirAll(filepath.Join(project, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "agentcore", "aws-targets.json"), []byte(`[{"name":"default","region":"ap-southeast-2"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ResolveRegion(project, ""); err != nil || got != "ap-southeast-2" {
		t.Fatalf("target region = %q, %v", got, err)
	}
}

func TestResolveDeploymentTarget(t *testing.T) {
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	targets := `[{"name":"prod","region":"eu-west-1","account":"123456789012"},{"name":"staging","region":"us-west-2"}]`
	if err := os.WriteFile(filepath.Join(project, "agentcore", "aws-targets.json"), []byte(targets), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveDeploymentTarget(project, "", ""); err == nil {
		t.Fatal("multiple targets without a default were accepted")
	}
	got, err := ResolveDeploymentTarget(project, "prod", "")
	if err != nil || got.Name != "prod" || got.Region != "eu-west-1" || got.Account != "123456789012" {
		t.Fatalf("named target = %+v, %v", got, err)
	}
	if _, err := ResolveDeploymentTarget(project, "prod", "us-east-1"); err == nil {
		t.Fatal("a region conflicting with the named target was accepted")
	}
	got, err = ResolveDeploymentTarget(project, "", "us-west-2")
	if err != nil || got.Name != "staging" || got.Region != "us-west-2" {
		t.Fatalf("region-selected target = %+v, %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(project, "agentcore", "aws-targets.json"), []byte(`[{"name":"prod","region":"eu-west-1"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = ResolveDeploymentTarget(project, "", "")
	if err != nil || got.Name != "prod" || got.Region != "eu-west-1" {
		t.Fatalf("sole target = %+v, %v", got, err)
	}
}

func TestResolveDeploymentTargetAmbientRegionDoesNotOverrideTarget(t *testing.T) {
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_REGION", "us-west-2")
	t.Setenv("AWS_DEFAULT_REGION", "")
	mustWriteRuntimeTargets(t, project, `[{"name":"prod","region":"eu-west-1","account":"123456789012"}]`)
	got, err := ResolveDeploymentTarget(project, "prod", "")
	if err != nil || got.Region != "eu-west-1" {
		t.Fatalf("ambient region overrode named target: %+v, %v", got, err)
	}
	mustWriteRuntimeTargets(t, project, `[{"name":"default","region":"us-east-1"},{"name":"other","region":"us-west-2"}]`)
	got, err = ResolveDeploymentTarget(project, "", "")
	if err != nil || got.Name != "default" || got.Region != "us-east-1" {
		t.Fatalf("ambient region overrode default target: %+v, %v", got, err)
	}
	mustWriteRuntimeTargets(t, project, `[{"name":"prod","region":"eu-west-1","account":"bad"},{"name":"prod","region":"eu-west-1"}]`)
	if _, err := ResolveDeploymentTarget(project, "", ""); err == nil {
		t.Fatal("duplicate or malformed targets were accepted")
	}
}

func mustWriteRuntimeTargets(t *testing.T, project, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(project, "agentcore", "aws-targets.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSecretARNMatches(t *testing.T) {
	const raw = "arn:aws:secretsmanager:eu-west-1:123456789012:secret:spinloop-runtime-factory-api"
	for _, tc := range []struct {
		region, account string
		want            bool
	}{
		{"eu-west-1", "123456789012", true},
		{"us-east-1", "", false},
		{"eu-west-1", "210987654321", false},
	} {
		got, err := SecretARNMatches(raw, tc.region, tc.account)
		if err != nil || got != tc.want {
			t.Errorf("SecretARNMatches(%q, %q) = %v, %v; want %v", tc.region, tc.account, got, err, tc.want)
		}
	}
	if _, err := SecretARNMatches("not-an-arn", "eu-west-1", ""); err == nil {
		t.Fatal("a malformed credential ARN was accepted")
	}
	if _, err := SecretARNMatches("arn:aws:s3:::bucket", "eu-west-1", ""); err == nil {
		t.Fatal("a non-Secrets Manager ARN was accepted")
	}
}

func TestSecretARNMatchesRejectsMalformedPartition(t *testing.T) {
	raw := "arn::secretsmanager:eu-west-1:123456789012:secret:spinloop-runtime-factory-api"
	got, err := SecretARNMatches(raw, "", "")
	if err == nil || got {
		t.Fatalf("SecretARNMatches accepted an ARN with an empty partition: got %v, %v", got, err)
	}
}

func TestValidateSecretARNRejectsMalformedIdentityAndEmptySuffix(t *testing.T) {
	const (
		region   = "eu-west-1"
		account  = "123456789012"
		expected = "secret:spinloop/runtime/strands/factory-api"
	)
	for _, raw := range []string{
		"arn::secretsmanager:eu-west-1:123456789012:" + expected + "-abc123",
		"arn:aws:secretsmanager::123456789012:" + expected + "-abc123",
		"arn:aws:secretsmanager:eu-west-1::" + expected + "-abc123",
		"arn:aws:secretsmanager:eu-west-1:123456789012:" + expected + "-",
		"arn:aws:secretsmanager:eu-west-1:123456789012:" + expected,
		"arn:aws-us-iso:secretsmanager:eu-west-1:123456789012:" + expected + "-abc123",
		"arn:aws:secretsmanager:eu-west-1:1:" + expected + "-abc123",
		"arn:aws:secretsmanager:not-a-region:123456789012:" + expected + "-abc123",
		"arn:aws:secretsmanager:us-gov-west-1:123456789012:" + expected + "-abc123",
		"arn:aws:secretsmanager:eu-west-1:123456789012:" + expected + "-../bad",
	} {
		if err := ValidateSecretARN(raw, "", "", "strands", "factory-api"); err == nil {
			t.Errorf("invalid secret ARN was accepted: %s", raw)
		}
	}
	if err := ValidateSecretARN("arn:aws:secretsmanager:eu-west-1:123456789012:"+expected+"-abc123", region, account, "strands", "factory-api"); err != nil {
		t.Errorf("valid deterministic secret resource was rejected: %v", err)
	}
}

func TestValidateSecretARNRequiresRuntimeAndKind(t *testing.T) {
	const region, account = "eu-west-1", "123456789012"
	valid := "arn:aws:secretsmanager:eu-west-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123"
	if err := ValidateSecretARN(valid, region, account, "strands", "factory-api"); err != nil {
		t.Fatalf("valid secret ARN refused: %v", err)
	}
	for _, raw := range []string{
		"arn:aws:secretsmanager:eu-west-1:123456789012:secret:spinloop/runtime/other/factory-api-abc123",
		"arn:aws:secretsmanager:eu-west-1:123456789012:secret:spinloop/runtime/strands/gateway-abc123",
		"arn:aws:secretsmanager:eu-west-1:123456789012:secret:unrelated",
	} {
		if err := ValidateSecretARN(raw, region, account, "strands", "factory-api"); err == nil {
			t.Errorf("wrong secret identity was accepted: %s", raw)
		}
	}
}

func TestRedactSecret(t *testing.T) {
	if got := redactSecret(errors.New("bad token the-gateway-token"), "the-gateway-token"); strings.Contains(got, "the-gateway-token") {
		t.Fatalf("secret was not redacted: %q", got)
	}
}

func TestWorkspaceContract(t *testing.T) {
	got := WorkspaceContract("Be concise.")
	if !strings.HasPrefix(got, "Be concise.\n\n") || !strings.Contains(got, "workspace tools") || !strings.Contains(got, "DynamoDB") {
		t.Fatalf("workspace contract = %q", got)
	}
}
