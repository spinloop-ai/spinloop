package runtime

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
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
	writeNodeModuleStub(t, dir, "@aws-sdk/"+name, body)
}

func writeNodeModuleStub(t *testing.T, dir, module, body string) {
	t.Helper()
	path := filepath.Join(dir, "node_modules", filepath.FromSlash(module))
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
	writeNodeModuleStub(t, dir, "zod", harnessTestAsset(t, "src/__test__/support/zod-stub.js"))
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
