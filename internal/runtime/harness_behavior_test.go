package runtime

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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
	path := filepath.Join(dir, "node_modules", "@aws-sdk", name)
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

func runGeneratedNodeTest(t *testing.T, script string) {
	t.Helper()
	node := requireNodeTypeStripping(t)
	dir := writeReviewScaffold(t)
	testDir := filepath.Join(dir, "src", "__test__")
	supportDir := filepath.Join(testDir, "support")
	if err := os.MkdirAll(supportDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeNodeStub(t, dir, "client-secrets-manager", harnessTestAsset(t, "src/__test__/support/secrets-manager-stub.js"))
	writeNodeStub(t, dir, "client-s3", harnessTestAsset(t, "src/__test__/support/s3-stub.js"))
	if err := os.WriteFile(filepath.Join(supportDir, "loader.mjs"), []byte(harnessTestAsset(t, "src/__test__/support/node-loader.mjs")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(testDir, "behavior.test.ts"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "--no-warnings", "--loader", filepath.Join(supportDir, "loader.mjs"), filepath.Join(testDir, "behavior.test.ts"))
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("generated TypeScript behavior test timed out: %v\n%s", ctx.Err(), output)
	}
	if err != nil {
		t.Fatalf("generated TypeScript behavior test failed: %v\n%s", err, output)
	}
}

func TestGeneratedTypeScriptSecurityAndLifecycleBehavior(t *testing.T) {
	secret := "factory-canary"
	attemptID := "attempt-hmac"
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte("spinloop-attempt-completion/v1:" + attemptID))
	expected := hex.EncodeToString(mac.Sum(nil))
	script := harnessTestAsset(t, "src/__test__/security-lifecycle.test.ts")
	script = strings.Replace(script, "__EXPECTED_CREDENTIAL__", strconv.Quote(expected), 1)
	runGeneratedNodeTest(t, script)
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
	if !strings.Contains(main, "factoryApiSecretArn: z.string().min(1).optional()") {
		t.Error("invocation schema does not allow a deployment-owned secret reference")
	}
	for _, want := range []string{"effectiveTimeoutSeconds(input)", "invocationTimeoutSignal(effectiveInput)", "runClaimedAttempt(effectiveInput", "canonicalOutcome(agentOutcome.result, agentOutcome.transcript)"} {
		if !strings.Contains(main, want) {
			t.Errorf("runAttempt does not propagate the effective timeout: %q", want)
		}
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
