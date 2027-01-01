package workflowrepo

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spinloop-ai/spinloop/internal/config"
)

// Cache stores workflow bundles beneath spinloop's config directory.
type Cache struct {
	root string
}

// WorkflowInfo is one available workflow and its cache state.
type WorkflowInfo struct {
	Reference Reference
	Cached    bool
}

// NewCache resolves the cache through spinloop's single config-directory
// resolver.
func NewCache() (*Cache, error) {
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	return &Cache{root: filepath.Join(dir, "workflows")}, nil
}

func newCacheAt(configDir string) *Cache {
	return &Cache{root: filepath.Join(configDir, "workflows")}
}

type repositoryMetadata struct {
	Canonical string `json:"canonical"`
	Display   string `json:"display"`
}

// Pull fetches or refreshes one workflow bundle and returns its cache path.
func (c *Cache) Pull(ref Reference) (string, error) {
	if _, err := CleanPath(ref.Path); err != nil {
		return "", err
	}
	destination := ""
	err := withCheckout(ref.Repo, c.root, func(checkout string) error {
		source, err := realSourceDirectory(checkout, ref.Path)
		if err != nil {
			return fmt.Errorf("workflow %q: %w", SafeReferenceForError(ref.ID()), err)
		}
		if _, err := ReadDefinition(ref, source); err != nil {
			return err
		}
		stage := filepath.Join(checkout, "..", "bundle")
		if err := copyBundle(source, stage); err != nil {
			return fmt.Errorf("workflow %q: copying bundle: %w", SafeReferenceForError(ref.ID()), err)
		}
		repoDir, err := c.prepareRepo(ref.Repo)
		if err != nil {
			return err
		}
		destination, err = c.workflowDir(ref)
		if err != nil {
			return err
		}
		if err := ensureDirectoryChain(repoDir, filepath.Dir(destination)); err != nil {
			return err
		}
		backup := filepath.Join(checkout, "..", "previous")
		if err := replaceBundle(stage, destination, backup); err != nil {
			return fmt.Errorf("workflow %q: replacing cached bundle: %w", SafeReferenceForError(ref.ID()), err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return destination, nil
}

// Show ensures a workflow is cached, validates it, and returns its YAML
// definition for the CLI to write to stdout.
func (c *Cache) Show(ref Reference) ([]byte, error) {
	if err := c.ensure(ref); err != nil {
		return nil, err
	}
	dir, err := c.workflowDir(ref)
	if err != nil {
		return nil, err
	}
	if _, err := ReadDefinition(ref, dir); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, DefinitionFile))
	if err != nil {
		return nil, fmt.Errorf("workflow %q: reading definition: %w", SafeReferenceForError(ref.ID()), err)
	}
	return data, nil
}

// Remove deletes only the selected cached workflow directory.
func (c *Cache) Remove(ref Reference) error {
	dir, err := c.workflowDir(ref)
	if err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return fmt.Errorf("workflow %q is not cached; run spinloop workflow pull %q", SafeReferenceForError(ref.ID()), SafeReferenceForError(ref.ID()))
	}
	if err != nil {
		return fmt.Errorf("workflow %q: inspecting cache: %w", SafeReferenceForError(ref.ID()), err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("workflow %q: cached path is not a real directory", SafeReferenceForError(ref.ID()))
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("workflow %q: removing cache: %w", SafeReferenceForError(ref.ID()), err)
	}
	return nil
}

// Cached reports whether a complete-looking workflow bundle is present. Definition
// validation is performed by Show or the resolver before the bundle is used.
func (c *Cache) Cached(ref Reference) bool {
	dir, err := c.workflowDir(ref)
	if err != nil {
		return false
	}
	info, err := os.Lstat(dir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	definition, err := os.Lstat(filepath.Join(dir, DefinitionFile))
	return err == nil && definition.Mode().IsRegular()
}

// List returns every workflow directory in a repository, sorted by ID, with
// its current cache state. It uses a temporary checkout and does not cache the
// repository as a whole.
func (c *Cache) List(repo Repository) ([]WorkflowInfo, error) {
	var workflows []WorkflowInfo
	err := withCheckout(repo, c.root, func(checkout string) error {
		return filepath.WalkDir(checkout, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() && entry.Name() == ".git" {
				return filepath.SkipDir
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return nil
			}
			if !entry.IsDir() {
				return nil
			}
			definition, err := os.Lstat(filepath.Join(path, DefinitionFile))
			if os.IsNotExist(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if definition.Mode()&os.ModeSymlink != 0 || !definition.Mode().IsRegular() {
				return fmt.Errorf("workflow definition %s is not a regular file", path)
			}
			rel, err := filepath.Rel(checkout, path)
			if err != nil {
				return err
			}
			ref, err := makeReference(repo, filepath.ToSlash(rel))
			if err != nil {
				return err
			}
			workflows = append(workflows, WorkflowInfo{Reference: ref, Cached: c.Cached(ref)})
			return nil
		})
	})
	if err != nil {
		return nil, fmt.Errorf("listing workflows in %q: %w", SafeReferenceForError(repo.Display), err)
	}
	sort.Slice(workflows, func(i, j int) bool {
		return workflows[i].Reference.ID() < workflows[j].Reference.ID()
	})
	return workflows, nil
}

func (c *Cache) ensure(ref Reference) error {
	if c.Cached(ref) {
		return nil
	}
	_, err := c.Pull(ref)
	return err
}

func (c *Cache) repoDir(repo Repository) (string, error) {
	if repo.Canonical == "" {
		return "", fmt.Errorf("repository identity cannot be empty")
	}
	sum := sha256.Sum256([]byte(repo.Canonical))
	return filepath.Join(c.root, "repositories", hex.EncodeToString(sum[:])), nil
}

func (c *Cache) workflowDir(ref Reference) (string, error) {
	path, err := CleanPath(ref.Path)
	if err != nil {
		return "", err
	}
	repoDir, err := c.repoDir(ref.Repo)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(repoDir, filepath.FromSlash(path))
	rel, err := filepath.Rel(repoDir, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("workflow path %q escapes the repository cache", SafeReferenceForError(ref.Path))
	}
	return dir, nil
}

func (c *Cache) prepareRepo(repo Repository) (string, error) {
	if err := os.MkdirAll(c.root, 0o700); err != nil {
		return "", fmt.Errorf("creating workflow cache: %w", err)
	}
	info, err := os.Lstat(c.root)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("workflow cache %s is not a real directory", c.root)
	}
	repoDir, err := c.repoDir(repo)
	if err != nil {
		return "", err
	}
	if err := ensureDirectoryChain(c.root, repoDir); err != nil {
		return "", err
	}
	metadata := repositoryMetadata{Canonical: repo.Canonical, Display: repo.Display}
	data, err := json.Marshal(metadata)
	if err != nil {
		return "", err
	}
	path := filepath.Join(repoDir, "repository.json")
	if info, err := os.Lstat(path); err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
		return "", fmt.Errorf("repository metadata %s is not a regular file", path)
	} else if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", fmt.Errorf("writing repository metadata: %w", err)
	}
	return repoDir, nil
}

// ensureDirectoryChain creates target below root while refusing symlink or
// non-directory components. It prevents a cache path from escaping through a
// pre-existing symlink.
func ensureDirectoryChain(root, target string) error {
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("cache path %s escapes %s", target, root)
	}
	current := root
	if rel == "." {
		return nil
	}
	for _, part := range strings.Split(rel, string(os.PathSeparator)) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			if err := os.Mkdir(current, 0o700); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("cache path component %s is not a real directory", current)
		}
	}
	return nil
}

func realSourceDirectory(checkout, workflowPath string) (string, error) {
	current := checkout
	for _, part := range strings.Split(workflowPath, "/") {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("workflow source component %s is not a real directory", current)
		}
	}
	return current, nil
}

func replaceBundle(stage, destination, backup string) error {
	info, err := os.Lstat(destination)
	if os.IsNotExist(err) {
		return os.Rename(stage, destination)
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("cached destination %s is not a real directory", destination)
	}
	if err := os.Rename(destination, backup); err != nil {
		return err
	}
	if err := os.Rename(stage, destination); err != nil {
		_ = os.Rename(backup, destination)
		return err
	}
	return os.RemoveAll(backup)
}
