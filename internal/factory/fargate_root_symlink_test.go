package factory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/workspace"
)

func TestExecuteFargateSpecRejectsWorkspaceRootReplacement(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "result.txt"), []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := &fakeFargateWorkspace{}
	oldWorkspace := newFargateWorkspace
	newFargateWorkspace = func(fargateLaunchSpec) (workspace.Store, error) { return fake, nil }
	t.Cleanup(func() { newFargateWorkspace = oldWorkspace })

	workspaceDir := filepath.Join(dir, "workspace")
	script := `mv "$SPINLOOP_WORKSPACE" "$SPINLOOP_WORKSPACE.saved"
ln -s ../outside "$SPINLOOP_WORKSPACE"`
	spec := fargateLaunchSpec{
		ItemID: "a", AttemptID: "att_root_link", Kind: fargateLaunchKindShell, Harness: fargateLaunchKindShell,
		Run: script, Command: []string{"/bin/sh", "-c", script},
		WorkspaceDir: workspaceDir, ItemDir: dir, LogPath: filepath.Join(dir, "item.log"),
		Environment:    []string{"SPINLOOP_WORKSPACE=" + workspaceDir},
		WorkspaceStore: "s3", WorkspaceBucket: "workspace-bucket",
	}
	if err := executeFargateSpec(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "unsafe root") {
		t.Fatalf("workspace root replacement was not refused: %v", err)
	}
	if fake.syncCalls != 0 {
		t.Fatalf("root-side sync ran after the workspace root was replaced: %d", fake.syncCalls)
	}
}
