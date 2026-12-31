package workflowrepo

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCacheListPullShowAndRemove(t *testing.T) {
	repo := makeWorkflowRepo(t, "one")
	cache := newCacheAt(t.TempDir())
	ref := Reference{Repo: repo, Path: "design-build-review"}

	infos, err := cache.List(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 2 || infos[0].Reference.Path != "bare" || infos[1].Reference.Path != "design-build-review" {
		t.Fatalf("unexpected workflow list: %+v", infos)
	}
	for _, info := range infos {
		if info.Cached {
			t.Fatalf("workflow %q should start uncached", info.Reference.ID())
		}
	}

	dir, err := cache.Pull(ref)
	if err != nil {
		t.Fatal(err)
	}
	if !cache.Cached(ref) {
		t.Fatal("pulled workflow should be cached")
	}
	if data, err := os.ReadFile(filepath.Join(dir, "README.md")); err != nil || !strings.Contains(string(data), "associated") {
		t.Fatalf("associated file was not cached: %q, %v", data, err)
	}
	repoDir, err := cache.repoDir(repo)
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := os.ReadFile(filepath.Join(repoDir, "repository.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(metadata), repo.Source) {
		t.Fatalf("cache metadata must not store the clone URL: %s", metadata)
	}

	shown, err := cache.Show(ref)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(shown), "name: design-build-review") {
		t.Fatalf("show returned the wrong definition: %s", shown)
	}
	infos, err = cache.List(repo)
	if err != nil {
		t.Fatal(err)
	}
	if !infos[1].Cached || infos[0].Cached {
		t.Fatalf("list cache states are wrong: %+v", infos)
	}

	if err := cache.Remove(ref); err != nil {
		t.Fatal(err)
	}
	if cache.Cached(ref) {
		t.Fatal("removed workflow is still cached")
	}
	if err := cache.Remove(ref); err == nil || !strings.Contains(err.Error(), "not cached") {
		t.Fatalf("removing an uncached workflow should fail clearly, got %v", err)
	}
}

func TestCacheRefreshAndRepositoryIsolation(t *testing.T) {
	first := makeWorkflowRepo(t, "first")
	second := makeWorkflowRepo(t, "second")
	cache := newCacheAt(t.TempDir())
	firstRef := Reference{Repo: first, Path: "bare"}
	secondRef := Reference{Repo: second, Path: "bare"}

	if _, err := cache.Pull(firstRef); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Pull(secondRef); err != nil {
		t.Fatal(err)
	}
	firstBefore, err := cache.Show(firstRef)
	if err != nil {
		t.Fatal(err)
	}
	secondBefore, err := cache.Show(secondRef)
	if err != nil {
		t.Fatal(err)
	}
	if string(firstBefore) == string(secondBefore) {
		t.Fatal("different repositories should not share a cached definition")
	}

	writeWorkflow(t, first.Source, "bare", "bare", "updated instruction")
	commitWorkflowRepo(t, first)
	if _, err := cache.Pull(firstRef); err != nil {
		t.Fatal(err)
	}
	firstAfter, err := cache.Show(firstRef)
	if err != nil {
		t.Fatal(err)
	}
	secondAfter, err := cache.Show(secondRef)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(firstAfter), "updated instruction") || string(firstBefore) == string(firstAfter) {
		t.Fatalf("refresh did not update the selected workflow: %s", firstAfter)
	}
	if string(secondAfter) != string(secondBefore) {
		t.Fatal("refresh changed another repository's workflow")
	}
}

func TestCacheRejectsInvalidDefinitionsAndSymlinks(t *testing.T) {
	repo := makeWorkflowRepo(t, "invalid")
	cache := newCacheAt(t.TempDir())
	writeFile(t, filepath.Join(repo.Source, "broken", DefinitionFile), "name: broken\nsteps: []\n")
	commitWorkflowRepo(t, repo)
	broken := Reference{Repo: repo, Path: "broken"}
	if _, err := cache.Pull(broken); err == nil || !strings.Contains(err.Error(), broken.ID()) {
		t.Fatalf("invalid definition should fail naming its ID, got %v", err)
	}
	if cache.Cached(broken) {
		t.Fatal("invalid definition was cached")
	}

	outside := filepath.Join(t.TempDir(), "outside.txt")
	writeFile(t, outside, "secret")
	if err := os.Symlink(outside, filepath.Join(repo.Source, "bare", "linked.txt")); err != nil {
		t.Fatal(err)
	}
	commitWorkflowRepo(t, repo)
	linked := Reference{Repo: repo, Path: "bare"}
	if _, err := cache.Pull(linked); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlinked bundle should be refused, got %v", err)
	}
	if cache.Cached(linked) {
		t.Fatal("symlinked bundle was cached")
	}
}

func TestResolverMemoisesDefinitions(t *testing.T) {
	repo := makeWorkflowRepo(t, "memo")
	cache := newCacheAt(t.TempDir())
	resolver := NewResolver(cache)
	ref := Reference{Repo: repo, Path: "bare"}

	first, err := resolver.Resolve(ref)
	if err != nil {
		t.Fatal(err)
	}
	writeWorkflow(t, repo.Source, "bare", "bare", "new instruction")
	commitWorkflowRepo(t, repo)
	if _, err := cache.Pull(ref); err != nil {
		t.Fatal(err)
	}
	again, err := resolver.Resolve(ref)
	if err != nil {
		t.Fatal(err)
	}
	if again.Steps[0].Instructions != first.Steps[0].Instructions {
		t.Fatal("resolver re-read a definition during the same run")
	}
	fresh, err := NewResolver(cache).Resolve(ref)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Steps[0].Instructions != "new instruction" {
		t.Fatalf("a new resolver should see the refreshed cache: %+v", fresh)
	}
}

func TestNewCacheUsesConfigOverride(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("SPINLOOP_CONFIG_DIR", configDir)
	cache, err := NewCache()
	if err != nil {
		t.Fatal(err)
	}
	repo := makeWorkflowRepo(t, "config")
	if _, err := cache.Pull(Reference{Repo: repo, Path: "bare"}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(cache.root, filepath.Join(configDir, "workflows")) {
		t.Fatalf("cache root %q does not use SPINLOOP_CONFIG_DIR", cache.root)
	}
}

func TestCacheCachedRejectsUnsafePath(t *testing.T) {
	cache := newCacheAt(t.TempDir())
	ref := Reference{Repo: Repository{Canonical: "local/unsafe", Display: "local/unsafe"}, Path: "../outside"}
	if cache.Cached(ref) {
		t.Fatal("an unsafe workflow path must not be reported as cached")
	}
}

func TestCacheShowFetchesMissingWorkflow(t *testing.T) {
	repo := makeWorkflowRepo(t, "show")
	cache := newCacheAt(t.TempDir())
	ref := Reference{Repo: repo, Path: "bare"}
	data, err := cache.Show(ref)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "name: bare") || !cache.Cached(ref) {
		t.Fatalf("show did not fetch and cache the workflow: %s", data)
	}
}

func TestCachePullFailureDoesNotCache(t *testing.T) {
	cache := newCacheAt(t.TempDir())
	repo := Repository{Canonical: "missing", Display: "missing", Source: filepath.Join(t.TempDir(), "missing")}
	ref := Reference{Repo: repo, Path: "bare"}
	if _, err := cache.Pull(ref); err == nil || !strings.Contains(err.Error(), "fetching repository") {
		t.Fatalf("missing repository error = %v", err)
	}
	if cache.Cached(ref) {
		t.Fatal("a failed fetch left a cached workflow")
	}
}

func TestResolverRejectsInvalidCachedDefinition(t *testing.T) {
	repo := makeWorkflowRepo(t, "invalid-cache")
	cache := newCacheAt(t.TempDir())
	ref := Reference{Repo: repo, Path: "bare"}
	dir, err := cache.Pull(ref)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, DefinitionFile), "name: bare\nsteps: []\n")
	_, err = NewResolver(cache).Resolve(ref)
	if err == nil || !strings.Contains(err.Error(), "spinloop workflow pull") {
		t.Fatalf("invalid cached definition should name the pull repair, got %v", err)
	}
}

func TestCacheRemoveRefusesSymlink(t *testing.T) {
	repo := makeWorkflowRepo(t, "remove-link")
	cache := newCacheAt(t.TempDir())
	ref := Reference{Repo: repo, Path: "bare"}
	dir, err := cache.Pull(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "keep.txt"), "keep")
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	if err := cache.Remove(ref); err == nil || !strings.Contains(err.Error(), "not a real directory") {
		t.Fatalf("removing a symlink should fail, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep.txt")); err != nil {
		t.Fatalf("symlink target was changed: %v", err)
	}
}

func TestCacheListRejectsSymlinkDefinition(t *testing.T) {
	repo := makeWorkflowRepo(t, "list-link")
	outside := filepath.Join(t.TempDir(), "workflow.yaml")
	writeFile(t, outside, "name: bare\nsteps:\n  - name: run\n    instructions: do\n")
	definition := filepath.Join(repo.Source, "bare", DefinitionFile)
	if err := os.Remove(definition); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, definition); err != nil {
		t.Fatal(err)
	}
	commitWorkflowRepo(t, repo)
	cache := newCacheAt(t.TempDir())
	if _, err := cache.List(repo); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("listing a symlink definition should fail, got %v", err)
	}
}

func TestReadDefinitionValidationErrors(t *testing.T) {
	ref := Reference{Repo: Repository{Canonical: "local/test", Display: "local/test"}, Path: "broken"}
	dir := t.TempDir()
	if _, err := ReadDefinition(ref, dir); err == nil || !strings.Contains(err.Error(), ref.ID()) {
		t.Fatalf("missing definition error = %v", err)
	}
	writeFile(t, filepath.Join(dir, DefinitionFile), "name: [\n")
	if _, err := ReadDefinition(ref, dir); err == nil || !strings.Contains(err.Error(), "parsing") {
		t.Fatalf("malformed definition error = %v", err)
	}
	writeFile(t, filepath.Join(dir, DefinitionFile), "name: broken\nsteps:\n  - name: run\n")
	if _, err := ReadDefinition(ref, dir); err == nil || !strings.Contains(err.Error(), "no instructions") {
		t.Fatalf("invalid step error = %v", err)
	}
}

func TestCopyBundleSkipsGitMetadata(t *testing.T) {
	source := t.TempDir()
	writeFile(t, filepath.Join(source, "workflow.yaml"), "name: bare\nsteps: []\n")
	writeFile(t, filepath.Join(source, ".git", "config"), "not part of the bundle")
	destination := filepath.Join(t.TempDir(), "bundle")
	if err := copyBundle(source, destination); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(destination, ".git")); !os.IsNotExist(err) {
		t.Fatalf("Git metadata was copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(destination, DefinitionFile)); err != nil {
		t.Fatalf("workflow file was not copied: %v", err)
	}
}

func TestPrepareRepoRejectsMetadataSymlink(t *testing.T) {
	cache := newCacheAt(t.TempDir())
	repo := Repository{Canonical: "local/metadata", Display: "local/metadata"}
	repoDir, err := cache.repoDir(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "metadata"), "keep")
	if err := os.Symlink(filepath.Join(outside, "metadata"), filepath.Join(repoDir, "repository.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.prepareRepo(repo); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("metadata symlink should be refused, got %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(outside, "metadata")); err != nil || string(data) != "keep" {
		t.Fatalf("metadata target was changed: %q, %v", data, err)
	}
}

func makeWorkflowRepo(t *testing.T, marker string) Repository {
	t.Helper()
	dir := t.TempDir()
	runGit(t, "", "init", "-q", dir)
	runGit(t, dir, "config", "user.email", "workflows@example.invalid")
	runGit(t, dir, "config", "user.name", "Workflow Test")
	writeWorkflow(t, dir, "design-build-review", "design-build-review", "design the thing")
	writeFile(t, filepath.Join(dir, "design-build-review", "README.md"), "associated files for "+marker)
	writeWorkflow(t, dir, "bare", "bare", "instruction for "+marker)
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-q", "-m", "initial workflows")
	return Repository{Canonical: "local/" + marker, Display: "local/" + marker, Source: dir}
}

func writeWorkflow(t *testing.T, repo, path, name, instruction string) {
	t.Helper()
	content := "name: " + name + "\nsteps:\n  - name: run\n    instructions: " + instruction + "\n"
	writeFile(t, filepath.Join(repo, path, DefinitionFile), content)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func commitWorkflowRepo(t *testing.T, repo Repository) {
	t.Helper()
	runGit(t, repo.Source, "add", ".")
	runGit(t, repo.Source, "commit", "-q", "-m", "update workflows")
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
}
