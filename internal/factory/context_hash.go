package factory

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// hashContextDirectory hashes a directory's relative file names and contents.
// Git metadata is not context content. Links and special files are rejected
// rather than followed, so the digest has the same confinement contract as the
// materialiser.
func hashContextDirectory(root string) (string, error) {
	return hashContextDirectoryWithRootName(root, filepath.Base(root))
}

func hashContextDirectoryWithRootName(root, rootName string) (string, error) {
	info, err := os.Lstat(root)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("context path %s is not a real directory", root)
	}
	hash := sha256.New()
	files := 0
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symbolic link %s is not allowed", path)
		}
		if entry.IsDir() && strings.EqualFold(entry.Name(), ".git") {
			if relative == "." {
				return fmt.Errorf("context root %s is Git metadata", root)
			}
			return filepath.SkipDir
		}
		if contextCredentialFileAtRoot(rootName, relative) {
			return fmt.Errorf("context contains credential file %s", filepath.ToSlash(relative))
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported context file type at %s", path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if contextCredentialContentAtRoot(rootName, relative, data) {
			return fmt.Errorf("context contains credential file %s", filepath.ToSlash(relative))
		}
		files++
		name := filepath.ToSlash(relative)
		// Length-prefix both fields so names and contents cannot be ambiguous.
		fmt.Fprintf(hash, "%d:%s:%d:", len(name), name, len(data))
		_, err = hash.Write(data)
		return err
	})
	if err != nil {
		return "", err
	}
	if files == 0 {
		return "", fmt.Errorf("context path %s contains no files", root)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

type contextSkillHash struct {
	name string
	path string
	hash string
}

func combineContextSkillHashes(entries []contextSkillHash) string {
	ordered := append([]contextSkillHash(nil), entries...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].name == ordered[j].name {
			return ordered[i].path < ordered[j].path
		}
		return ordered[i].name < ordered[j].name
	})
	hash := sha256.New()
	for _, entry := range ordered {
		fmt.Fprintf(hash, "%d:%s:%d:%s:%s;", len(entry.name), entry.name, len(entry.path), entry.path, entry.hash)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func contextItemSourcePath(checkout string, item ContextItem) string {
	if item.Path == "" {
		return checkout
	}
	return filepath.Join(checkout, filepath.FromSlash(item.Path))
}

// resolveContextContentHashes computes the destination and content identity
// for a freshly resolved item. The hashes cover the selected repository path
// or each complete selected skill directory, not unrelated repository files.
func resolveContextContentHashes(checkout string, item *ContextItem) error {
	if item.Kind == ContextRepoKind {
		item.Destination = filepath.ToSlash(filepath.Join(".spinloop", "context", item.ID))
		source := contextItemSourcePath(checkout, *item)
		if err := assertContextSourcePath(checkout, source); err != nil {
			return err
		}
		hash, err := hashContextDirectoryWithRootName(source, contextItemSourceRootName(*item))
		if err != nil {
			return err
		}
		item.ContentHash = hash
		return nil
	}
	if item.Kind != ContextSkillKind {
		return fmt.Errorf("unknown context kind %q", item.Kind)
	}
	if len(item.Skills) == 0 {
		return fmt.Errorf("context skill item %q has no selected skills", item.ID)
	}
	item.Destination = filepath.ToSlash(filepath.Join(".agents", "skills"))
	entries := make([]contextSkillHash, 0, len(item.Skills))
	for i := range item.Skills {
		skill := &item.Skills[i]
		skill.Destination = filepath.ToSlash(filepath.Join(".agents", "skills", skill.Name))
		source := filepath.Join(checkout, filepath.FromSlash(skill.Path))
		if err := assertContextSourcePath(checkout, source); err != nil {
			return err
		}
		hash, err := hashContextDirectory(source)
		if err != nil {
			return err
		}
		skill.ContentHash = hash
		entries = append(entries, contextSkillHash{name: skill.Name, path: skill.Path, hash: hash})
	}
	item.ContentHash = combineContextSkillHashes(entries)
	return nil
}

// validateContextContent verifies an already resolved item against its source
// checkout. staged selects the deploy-time layout: a repository is the asset
// root, while each skill is stored as assetRoot/<skill-name>.
func validateContextContent(checkout string, item ContextItem, staged bool) error {
	if !validContextContentHash(item.ContentHash) {
		return fmt.Errorf("context item %q has no valid content hash", item.ID)
	}
	if item.Kind == ContextRepoKind {
		root := contextItemSourcePath(checkout, item)
		if staged {
			root = checkout
		}
		if err := assertContextSourcePath(checkout, root); err != nil {
			return err
		}
		rootName := contextItemSourceRootName(item)
		if rootName == "" {
			// Invalid or incomplete coordinates are rejected by manifest
			// validation; retain a conservative filesystem fallback for direct
			// content-check callers.
			rootName = filepath.Base(root)
		}
		actual, err := hashContextDirectoryWithRootName(root, rootName)
		if err != nil {
			return err
		}
		if actual != item.ContentHash {
			return fmt.Errorf("context content hash mismatch")
		}
		return nil
	}
	if item.Kind != ContextSkillKind {
		return fmt.Errorf("unknown context kind %q", item.Kind)
	}
	if len(item.Skills) == 0 {
		return fmt.Errorf("context skill item %q has no selected skills", item.ID)
	}
	entries := make([]contextSkillHash, 0, len(item.Skills))
	for _, skill := range item.Skills {
		if !validContextContentHash(skill.ContentHash) {
			return fmt.Errorf("skill %q has no valid content hash", skill.Name)
		}
		root := filepath.Join(checkout, filepath.FromSlash(skill.Path))
		if staged {
			root = filepath.Join(checkout, skill.Name)
		}
		if err := assertContextSourcePath(checkout, root); err != nil {
			return err
		}
		actual, err := hashContextDirectoryWithRootName(root, contextSourceRootName(skill.Path))
		if err != nil {
			return err
		}
		if actual != skill.ContentHash {
			return fmt.Errorf("skill %q content hash mismatch", skill.Name)
		}
		entries = append(entries, contextSkillHash{name: skill.Name, path: skill.Path, hash: actual})
	}
	actual := combineContextSkillHashes(entries)
	if actual != item.ContentHash {
		return fmt.Errorf("context skill content hash mismatch")
	}
	return nil
}
