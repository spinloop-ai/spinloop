package runtime

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func requireNodeTypeStripping(t *testing.T) string {
	t.Helper()
	node := os.Getenv("SPINLOOP_TEST_NODE")
	if node == "" {
		var err error
		node, err = exec.LookPath("node")
		if err != nil {
			t.Skip("node is not available for generated TypeScript behavior tests")
		}
	}
	cmd := exec.Command(node, "-e", "process.exit(typeof require('node:module').stripTypeScriptTypes === 'function' ? 0 : 1)")
	if err := cmd.Run(); err != nil {
		t.Skip("node does not provide TypeScript type stripping")
	}
	return node
}

func writeNodeStub(t *testing.T, dir, name, body string) {
	t.Helper()
	writeNodeModuleStub(t, dir, filepath.Join("node_modules", "@aws-sdk", name), body)
}

func writeNodeModuleStub(t *testing.T, dir, modulePath, body string) {
	t.Helper()
	path := filepath.Join(dir, modulePath)
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "package.json"), []byte(`{"type":"module","exports":"./index.js"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "index.js"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

type generatedNodeTestFile struct {
	name string
	body string
}

func runGeneratedNodeTest(t *testing.T, script string) {
	t.Helper()
	runGeneratedNodeTests(t, []generatedNodeTestFile{{name: "behavior.test.ts", body: script}}, false)
}

func runGeneratedNodeCoverageTest(t *testing.T, files []generatedNodeTestFile) {
	t.Helper()
	runGeneratedNodeTests(t, files, true)
}

func runGeneratedNodeTests(t *testing.T, files []generatedNodeTestFile, coverage bool) {
	t.Helper()
	runGeneratedNodeTestsInDir(t, writeReviewScaffold(t), files, coverage)
}

func runGeneratedNodeTestsInDir(t *testing.T, dir string, files []generatedNodeTestFile, coverage bool) {
	t.Helper()
	node := requireNodeTypeStripping(t)
	testDir := filepath.Join(dir, "src", "__test__")
	supportDir := filepath.Join(testDir, "support")
	if err := os.MkdirAll(supportDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeNodeStub(t, dir, "client-secrets-manager", harnessTestAsset(t, "src/__test__/support/secrets-manager-stub.js"))
	writeNodeStub(t, dir, "client-s3", harnessTestAsset(t, "src/__test__/support/s3-stub.js"))
	writeNodeModuleStub(t, dir, filepath.Join("node_modules", "zod"), harnessTestAsset(t, "src/__test__/support/zod-stub.js"))
	loader := filepath.Join(supportDir, "loader.mjs")
	if err := os.WriteFile(loader, []byte(harnessTestAsset(t, "src/__test__/support/node-loader.mjs")), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--no-warnings", "--loader", loader, "--test"}
	paths := make([]string, 0, len(files))
	for _, file := range files {
		path := filepath.Join(testDir, file.name)
		if err := os.WriteFile(path, []byte(file.body), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	if coverage {
		args = append(args,
			"--experimental-test-coverage",
			"--test-coverage-include=src/**",
			"--test-coverage-exclude=src/__test__/**",
			"--test-coverage-lines=85",
			"--test-coverage-branches=70",
			"--test-coverage-functions=95",
		)
	}
	args = append(args, paths...)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, args...)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("generated TypeScript behavior test timed out: %v\n%s", ctx.Err(), output)
	}
	if err != nil {
		t.Fatalf("generated TypeScript behavior test failed: %v\n%s", err, output)
	}
	if coverage {
		t.Logf("generated TypeScript coverage:\n%s", output)
	}
}

func securityLifecycleScript(t *testing.T) string {
	t.Helper()
	secret := "factory-canary"
	attemptID := "attempt-hmac"
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte("spinloop-attempt-completion/v1:" + attemptID))
	expected := hex.EncodeToString(mac.Sum(nil))
	script := harnessTestAsset(t, "src/__test__/security-lifecycle.test.ts")
	return strings.Replace(script, "__EXPECTED_CREDENTIAL__", strconv.Quote(expected), 1)
}

func TestGeneratedTypeScriptSecurityAndLifecycleBehavior(t *testing.T) {
	runGeneratedNodeTest(t, securityLifecycleScript(t))
}

func additionalTestFiles(t *testing.T) []generatedNodeTestFile {
	t.Helper()
	return []generatedNodeTestFile{
		{name: "signal.test.ts", body: harnessTestAsset(t, "src/__test__/signal.test.ts")},
		{name: "api.test.ts", body: harnessTestAsset(t, "src/__test__/api.test.ts")},
		{name: "keys.test.ts", body: harnessTestAsset(t, "src/__test__/keys.test.ts")},
		{name: "config.test.ts", body: harnessTestAsset(t, "src/__test__/config.test.ts")},
	}
}

func TestGeneratedTypeScriptAdditionalPaths(t *testing.T) {
	runGeneratedNodeTests(t, additionalTestFiles(t), false)
}

func TestGeneratedTypeScriptConfigRejectsMalformedFile(t *testing.T) {
	dir := writeReviewScaffold(t)
	if err := os.WriteFile(filepath.Join(dir, "spinloop.config.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGeneratedNodeTestsInDir(t, dir, []generatedNodeTestFile{
		{name: "config-malformed.test.ts", body: harnessTestAsset(t, "src/__test__/config-malformed.test.ts")},
	}, false)
}

func TestGeneratedTypeScriptInvocationCompatibilityFallback(t *testing.T) {
	dir := writeReviewScaffold(t)
	path := filepath.Join(dir, "spinloop.config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	delete(document, "factoryApiUrl")
	delete(document, "factoryApiSecretArn")
	data, err = json.MarshalIndent(document, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	runGeneratedNodeTestsInDir(t, dir, []generatedNodeTestFile{
		{name: "config-fallback.test.ts", body: harnessTestAsset(t, "src/__test__/config-fallback.test.ts")},
	}, false)
}

func TestGeneratedTypeScriptWorkspaceExcludesFromConfig(t *testing.T) {
	cases := []struct {
		name     string
		excludes []string
		script   string
	}{
		{name: "configured", excludes: []string{"secrets"}, script: "workspace-excludes.test.ts"},
		{name: "explicit empty", excludes: []string{}, script: "workspace-excludes-empty.test.ts"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			project := t.TempDir()
			opts := testRuntimeOptions(project)
			opts.Workspace.Excludes = tc.excludes
			if err := WriteScaffold(project, opts); err != nil {
				t.Fatal(err)
			}
			runGeneratedNodeTestsInDir(t, filepath.Join(project, "app", "strands"), []generatedNodeTestFile{
				{name: tc.script, body: harnessTestAsset(t, "src/__test__/"+tc.script)},
			}, false)
		})
	}
}

func TestGeneratedTypeScriptCoverage(t *testing.T) {
	files := []generatedNodeTestFile{
		{name: "security-lifecycle.test.ts", body: securityLifecycleScript(t)},
		{name: "secret-version.test.ts", body: harnessTestAsset(t, "src/__test__/secret-version.test.ts")},
	}
	files = append(files, additionalTestFiles(t)...)
	runGeneratedNodeCoverageTest(t, files)
}

func TestGeneratedScaffoldUsesSnapshotSafeUUIDAndOuterCacheCleanup(t *testing.T) {
	dir := writeReviewScaffold(t)
	invocation := readReviewScaffoldFile(t, dir, "invocation.ts")
	if !strings.Contains(invocation, "randomUUID({ disableEntropyCache: true })") {
		t.Fatal("generated UUID helper does not disable the Runtime V2 entropy cache")
	}
	main := readReviewScaffoldFile(t, dir, "main.ts")
	if strings.Contains(main, "randomUUID()") || !strings.Contains(main, "runtimeUUID()") {
		t.Fatal("HTTP delivery identity does not use the snapshot-safe UUID helper")
	}
	if !strings.Contains(main, "factoryApiSecretArn: z.string().optional()") {
		t.Error("invocation schema does not allow a trusted control-plane secret reference")
	}
	for _, want := range []string{"invocationTimeoutSignal(input)", "startAttempt(input", "runClaimedAttempt(input", "canonicalOutcome(agentOutcome.result, agentOutcome.transcript)"} {
		if !strings.Contains(main, want) {
			t.Errorf("runAttempt does not propagate the effective timeout: %q", want)
		}
	}
	agent := readReviewScaffoldFile(t, dir, "agent.ts")
	if !strings.Contains(agent, "AbortSignal.any([parentSignal, timeoutSignal])") {
		t.Error("agent-loop timeout is not combined with the session signal")
	}
	completion := readReviewScaffoldFile(t, dir, "completion.ts")
	if strings.Contains(completion, "randomUUID()") || !strings.Contains(completion, "runtimeUUID()") {
		t.Fatal("start idempotency identity does not use the snapshot-safe UUID helper")
	}
	for _, want := range []string{"'idempotency-key': completionIdempotencyKey(input)", "input.attemptId + ':completion:' + input.claim"} {
		if !strings.Contains(completion, want) {
			t.Errorf("completion idempotency key is not attempt/claim scoped: %q", want)
		}
	}
	outerFinally := strings.LastIndex(main, "async function runAttempt")
	clear := strings.Index(main[outerFinally:], "clearFactoryApiCredential(input.attemptId)")
	complete := strings.Index(main[outerFinally:], "completeAsyncTask(input.attemptId)")
	if outerFinally < 0 || clear < 0 || complete < 0 || clear > complete {
		t.Fatal("runAttempt outer finally does not clear credentials before completing the active task")
	}
}
