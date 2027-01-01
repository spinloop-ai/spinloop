//go:build linux

package factory

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFargateCredentialClearsSupplementaryGroups(t *testing.T) {
	credential := fargateCredential(123, 456)
	if credential.Uid != 123 || credential.Gid != 456 {
		t.Fatalf("credential identity = %+v", credential)
	}
	if credential.NoSetGroups || len(credential.Groups) != 0 {
		t.Fatalf("credential retains supplementary groups: %+v", credential)
	}
}

func TestChownFargatePathHandlesNestedFilesAndRefusesSymlinkRoot(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "nested")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(nested, "file")
	if err := os.WriteFile(file, []byte("workspace"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := chownFargatePath(root, uint32(os.Getuid()), uint32(os.Getgid())); err != nil {
		t.Fatalf("preparing a nested workspace: %v", err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if err := chownFargatePath(link, uint32(os.Getuid()), uint32(os.Getgid())); err == nil {
		t.Fatal("a symbolic-link workspace root was followed")
	}
}
