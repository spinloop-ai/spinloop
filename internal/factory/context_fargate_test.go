package factory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/workspace"
)

type contextFargateWorkspace struct {
	synced bool
}

func (s *contextFargateWorkspace) HasSnapshot(context.Context, workspace.Scope) (bool, error) {
	return false, nil
}

func (s *contextFargateWorkspace) MirrorIn(_ context.Context, _ workspace.Scope, scratch string) (int64, error) {
	return 0, os.MkdirAll(scratch, 0o755)
}

func (s *contextFargateWorkspace) SyncBack(_ context.Context, _ workspace.Scope, scratch string) (int64, error) {
	for _, path := range []string{".spinloop/context/repo", ".agents/skills/foo"} {
		if _, err := os.Stat(filepath.Join(scratch, path)); !os.IsNotExist(err) {
			return 0, fmt.Errorf("context path %s was synced", path)
		}
	}
	if _, err := os.Stat(filepath.Join(scratch, "result.txt")); err != nil {
		return 0, err
	}
	s.synced = true
	return 1, nil
}

func TestFargateSupervisorMaterialisesContextBeforeHarness(t *testing.T) {
	work := t.TempDir()
	workspace := filepath.Join(work, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	check := filepath.Join(work, "check-context")
	script := "#!/bin/sh\ntest -f .spinloop/context/repo/README.md\ntest -f .agents/skills/foo/SKILL.md\ncase \"$1\" in *\"Use foo.\"*) ;; *) exit 1;; esac\necho result > result.txt\n"
	if err := os.WriteFile(check, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := fargateLaunchSpec{
		ItemID: "a", AttemptID: "attempt", Harness: "opencode", Model: "org/model",
		Prompt: "work", Context: contextDispatchManifest(t),
		WorkspaceDir: workspace, Command: []string{check, "work"},
		LogPath: filepath.Join(work, "supervisor.log"),
	}
	if err := executeFargateSpec(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
}

func TestFargateSupervisorExcludesContextFromSyncBack(t *testing.T) {
	oldWorkspace := newFargateWorkspace
	t.Cleanup(func() { newFargateWorkspace = oldWorkspace })
	store := &contextFargateWorkspace{}
	newFargateWorkspace = func(fargateLaunchSpec) (workspace.Store, error) { return store, nil }

	work := t.TempDir()
	workspaceDir := filepath.Join(work, "workspace")
	if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	check := filepath.Join(work, "check-context")
	script := "#!/bin/sh\ntest -f .spinloop/context/repo/README.md\ntest -f .agents/skills/foo/SKILL.md\ncase \"$1\" in *\"Use foo.\"*) ;; *) exit 1;; esac\necho result > result.txt\n"
	if err := os.WriteFile(check, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := fargateLaunchSpec{
		ItemID: "a", AttemptID: "attempt", ItemDir: work, Harness: "opencode", Model: "org/model",
		Prompt: "work", Context: contextDispatchManifest(t),
		WorkspaceDir: workspaceDir, WorkspaceStore: "s3", WorkspaceBucket: "bucket", WorkspacePrefix: "prefix",
		Command: []string{check, "work"}, LogPath: filepath.Join(work, "supervisor.log"),
	}
	if err := executeFargateSpec(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if !store.synced {
		t.Fatal("workspace was not synced")
	}
}
