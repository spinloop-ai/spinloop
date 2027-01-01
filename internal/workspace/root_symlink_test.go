package workspace

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestWorkspaceOperationsRejectSymlinkRoot(t *testing.T) {
	parent := t.TempDir()
	outside := filepath.Join(parent, "outside")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(parent, "workspace")
	if err := os.Symlink(outside, root); err != nil {
		t.Fatal(err)
	}
	if _, err := tarGz(io.Discard, root, nil); err == nil {
		t.Fatal("tarGz followed a symlink at the workspace root")
	}
	if _, err := copyTree(root, filepath.Join(parent, "copy")); err == nil {
		t.Fatal("copyTree followed a symlink at the workspace root")
	}
	if _, err := os.Stat(filepath.Join(parent, "copy")); !os.IsNotExist(err) {
		t.Fatalf("a copy was created from the symlink target: %v", err)
	}
}
