package factory

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func contextTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
	return string(output)
}

func makeContextTestRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	contextTestGit(t, dir, "init", "-q")
	contextTestGit(t, dir, "config", "user.email", "test@example.com")
	contextTestGit(t, dir, "config", "user.name", "Test")
	if err := os.MkdirAll(filepath.Join(dir, "skills", "foo"), 0o755); err != nil {
		t.Fatal(err)
	}
	skill := "---\nname: foo\ndescription: Test skill\n---\nUse foo.\n"
	if err := os.WriteFile(filepath.Join(dir, "skills", "foo", "SKILL.md"), []byte(skill), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("context\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	contextTestGit(t, dir, "add", ".")
	contextTestGit(t, dir, "commit", "-q", "-m", "context")
	return dir, contextTestGit(t, dir, "rev-parse", "HEAD")
}

// contextTestResolvedItem returns a structurally resolved manifest item for
// tests that do not need to read a checkout. Materialisation tests use
// contextTestStagedItem below so content hashes are real.
func contextTestResolvedItem(id, kind string) ContextItem {
	item := ContextItem{
		ID: id, Kind: kind, Source: "owner/repo",
		Repository: "https://github.com/owner/repo.git",
		Commit:     strings.Repeat("a", 40), ContentHash: strings.Repeat("b", 64),
	}
	if kind == ContextRepoKind {
		item.Destination = ".spinloop/context/" + id
		return item
	}
	item.Path = "skills"
	item.Destination = ".agents/skills"
	item.ContentHash = strings.Repeat("d", 64)
	item.Skills = []ContextSkill{{
		Name: "foo", Path: "skills/foo", Destination: ".agents/skills/foo",
		ContentHash: strings.Repeat("c", 64),
	}}
	return item
}

// contextTestStagedItem converts the local Git fixture into the immutable
// staged layout while retaining safe remote coordinates in the manifest.
func contextTestStagedItem(t *testing.T, repo, id, kind string) ContextItem {
	t.Helper()
	item := contextTestResolvedItem(id, kind)
	item.Commit = strings.TrimSpace(contextTestGit(t, repo, "rev-parse", "HEAD"))
	item.Asset = filepath.Join(t.TempDir(), "asset")
	switch kind {
	case ContextRepoKind:
		if err := copyContextTree(repo, item.Asset); err != nil {
			t.Fatal(err)
		}
		hash, err := hashContextDirectory(item.Asset)
		if err != nil {
			t.Fatal(err)
		}
		item.ContentHash = hash
	case ContextSkillKind:
		created := []string{}
		if err := copyContextPath(repo, "skills/foo", filepath.Join(item.Asset, "foo"), &created); err != nil {
			t.Fatal(err)
		}
		skillHash, err := hashContextDirectory(filepath.Join(item.Asset, "foo"))
		if err != nil {
			t.Fatal(err)
		}
		item.Skills[0].ContentHash = skillHash
		item.ContentHash = combineContextSkillHashes([]contextSkillHash{{name: "foo", path: "skills/foo", hash: skillHash}})
	default:
		t.Fatalf("unknown test context kind %q", kind)
	}
	return item
}

func TestMaterialiseContextFilesAndStrip(t *testing.T) {
	repo, _ := makeContextTestRepo(t)
	workspace := t.TempDir()
	manifest := NewContextManifest([]ContextItem{
		contextTestStagedItem(t, repo, "repo", ContextRepoKind),
		contextTestStagedItem(t, repo, "skills", ContextSkillKind),
	})
	if err := materialiseContextFiles(workspace, manifest); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(workspace, ".spinloop", "context", "repo", "README.md"),
		filepath.Join(workspace, ".agents", "skills", "foo", "SKILL.md"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("expected %s: %v", path, err)
		}
	}
	unrelated := filepath.Join(workspace, ".agents", "skills", "user", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(unrelated), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unrelated, []byte("user"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := stripContextFromWorkspace(workspace, manifest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("unrelated skill was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workspace, ".spinloop", "context", "repo")); !os.IsNotExist(err) {
		t.Fatalf("context repository remains: %v", err)
	}
}

func TestContextRejectsGitRootAndEmptyTrees(t *testing.T) {
	parent := t.TempDir()
	gitRoot := filepath.Join(parent, ".git")
	if err := os.MkdirAll(gitRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitRoot, "config"), []byte("metadata"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := hashContextDirectory(gitRoot); err == nil {
		t.Fatal("hashing a selected .git root succeeded")
	}
	if err := copyContextTree(gitRoot, filepath.Join(parent, "git-copy")); err == nil {
		t.Fatal("copying a selected .git root succeeded")
	}

	empty := filepath.Join(parent, "empty")
	if err := os.MkdirAll(filepath.Join(empty, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := hashContextDirectory(empty); err == nil {
		t.Fatal("hashing a tree containing only Git metadata succeeded")
	}
	if err := copyContextTree(empty, filepath.Join(parent, "empty-copy")); err == nil {
		t.Fatal("copying a tree containing only Git metadata succeeded")
	}
}

func TestMaterialiseContextFilesRejectsCollisions(t *testing.T) {
	repo, _ := makeContextTestRepo(t)
	workspace := t.TempDir()
	manifest := NewContextManifest([]ContextItem{
		contextTestStagedItem(t, repo, "one", ContextSkillKind),
		contextTestStagedItem(t, repo, "two", ContextSkillKind),
	})
	if err := materialiseContextFiles(workspace, manifest); err == nil {
		t.Fatal("expected duplicate skill error")
	}
}
