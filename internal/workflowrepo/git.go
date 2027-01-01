package workflowrepo

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// withCheckout clones a repository into a temporary directory below root and
// removes the checkout when the callback finishes.
func withCheckout(repo Repository, root string, fn func(string) error) error {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return fmt.Errorf("creating workflow cache %s: %w", root, err)
	}
	temp, err := os.MkdirTemp(root, ".fetch-")
	if err != nil {
		return fmt.Errorf("creating workflow fetch directory: %w", err)
	}
	defer os.RemoveAll(temp)
	checkout := filepath.Join(temp, "repo")
	cmd := exec.Command("git", "clone", "--quiet", "--depth", "1", "--", repo.Source, checkout)
	output, err := cmd.CombinedOutput()
	if err != nil {
		message := strings.TrimSpace(string(output))
		label := SafeReferenceForError(repo.Display)
		message = strings.ReplaceAll(message, repo.Source, label)
		message = strings.ReplaceAll(message, repo.Display, label)
		if message == "" {
			message = strings.ReplaceAll(err.Error(), repo.Source, label)
			message = strings.ReplaceAll(message, repo.Display, label)
		}
		return fmt.Errorf("fetching repository %q: %s", label, message)
	}
	return fn(checkout)
}

// copyBundle copies a workflow directory without following symlinks or
// copying non-regular files. The destination must not already exist.
func copyBundle(source, destination string) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("workflow source %s is not a real directory", source)
	}
	if err := os.Mkdir(destination, 0o700); err != nil {
		return err
	}
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("workflow bundle contains symlink %s", rel)
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return filepath.SkipDir
			}
			return os.Mkdir(filepath.Join(destination, rel), 0o700)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("workflow bundle contains non-regular file %s", rel)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(destination, rel), data, 0o600)
	})
}
