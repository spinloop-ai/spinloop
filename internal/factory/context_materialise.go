package factory

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/spinloop-ai/spinloop/internal/factorycontext"
)

const contextGitTimeout = 2 * time.Minute

// materialiseContextFiles clones each selected repository at its resolved
// commit and copies only the manifest's repository or skill destinations.
func materialiseContextFiles(workspaceDir string, manifest *ContextManifest) error {
	// This is the direct-launch boundary: never clone or copy a manifest whose
	// durable identity or reproducibility fields are missing or invalid.
	if err := validateContextManifest(manifest); err != nil {
		return err
	}
	if manifest == nil || len(manifest.Items) == 0 {
		return nil
	}
	seenSkills := map[string]string{}
	for _, item := range manifest.Items {
		if !safeContextComponent(item.ID) {
			return fmt.Errorf("context item %q has an unsafe ID", item.ID)
		}
		for _, skill := range item.Skills {
			if !agentSkillNamePattern.MatchString(skill.Name) {
				return fmt.Errorf("context item %q has an invalid skill name %q", item.ID, skill.Name)
			}
			if previous, exists := seenSkills[skill.Name]; exists {
				return fmt.Errorf("context items %q and %q both provide skill %q", previous, item.ID, skill.Name)
			}
			seenSkills[skill.Name] = item.ID
		}
	}
	created := []string{}
	cleanup := func(err error) error {
		for i := len(created) - 1; i >= 0; i-- {
			_ = os.RemoveAll(created[i])
		}
		return err
	}
	for _, item := range manifest.Items {
		if err := materialiseContextItem(workspaceDir, item, &created); err != nil {
			return cleanup(fmt.Errorf("context item %q: %w", item.ID, err))
		}
	}
	return nil
}

func materialiseContextItem(workspaceDir string, item ContextItem, created *[]string) error {
	checkout := item.Asset
	if checkout == "" {
		var err error
		checkout, err = cloneContextRepository(item)
		if err != nil {
			return err
		}
		defer os.RemoveAll(checkout)
	} else {
		info, err := os.Lstat(checkout)
		if err != nil {
			return fmt.Errorf("reading staged context asset %s: %w", checkout, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("staged context asset %s is not a real directory", checkout)
		}
	}
	if err := validateContextDestination(item); err != nil {
		return err
	}
	if err := validateContextContent(checkout, item, item.Asset != ""); err != nil {
		return fmt.Errorf("validating context content: %w", err)
	}
	switch item.Kind {
	case ContextRepoKind:
		destination := filepath.Join(workspaceDir, ".spinloop", "context", item.ID)
		if err := assertContextDestinationPath(workspaceDir, destination); err != nil {
			return err
		}
		rootName := contextItemSourceRootName(item)
		if item.Asset != "" {
			// Staged repositories contain exactly the selected path at their
			// root. Use the same destination check as a fresh clone so an
			// existing workspace directory is never merged into or removed on
			// a failed copy.
			return copyContextPathWithRootName(checkout, ".", destination, created, rootName)
		}
		return copyContextPathWithRootName(checkout, item.Path, destination, created, rootName)
	case ContextSkillKind:
		if len(item.Skills) == 0 {
			return fmt.Errorf("has no skills")
		}
		for _, skill := range item.Skills {
			destination := filepath.Join(workspaceDir, ".agents", "skills", skill.Name)
			if err := assertContextDestinationPath(workspaceDir, destination); err != nil {
				return err
			}
			if item.Asset != "" {
				if err := copyContextPathWithRootName(checkout, skill.Name, destination, created, contextSourceRootName(skill.Path)); err != nil {
					return err
				}
				continue
			}
			if err := copyContextPath(checkout, skill.Path, destination, created); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("unknown context kind %q", item.Kind)
	}
}

func validateContextDestination(item ContextItem) error {
	if !safeContextComponent(item.ID) {
		return fmt.Errorf("context item %q has an unsafe ID", item.ID)
	}
	switch item.Kind {
	case ContextRepoKind:
		expected := filepath.ToSlash(filepath.Join(".spinloop", "context", item.ID))
		if item.Destination != expected {
			return fmt.Errorf("context item %q has unsafe or missing destination %q", item.ID, item.Destination)
		}
	case ContextSkillKind:
		expected := filepath.ToSlash(filepath.Join(".agents", "skills"))
		if item.Destination != expected {
			return fmt.Errorf("context item %q has unsafe or missing destination %q", item.ID, item.Destination)
		}
		for _, skill := range item.Skills {
			expected := filepath.ToSlash(filepath.Join(".agents", "skills", skill.Name))
			if skill.Destination != expected {
				return fmt.Errorf("context item %q skill %q has unsafe or missing destination %q", item.ID, skill.Name, skill.Destination)
			}
		}
	default:
		return fmt.Errorf("unknown context kind %q", item.Kind)
	}
	return nil
}

func contextCloneSource(item ContextItem) (string, error) {
	// Registry manifests retain the authored coordinate in Source for useful
	// errors and carry the canonical clone URL in Repository. Prefer the
	// canonical URL: Git does not understand owner/repo shorthand as a remote.
	source := item.Repository
	if source == "" {
		source = item.Source
	}
	if source == "" {
		return "", fmt.Errorf("has no repository source")
	}
	return source, nil
}

func cloneContextRepository(item ContextItem) (string, error) {
	parent, err := os.MkdirTemp("", "spinloop-context-")
	if err != nil {
		return "", err
	}
	checkout := filepath.Join(parent, "repo")
	if err := cloneContextRepositoryAt(item, checkout); err != nil {
		os.RemoveAll(parent)
		return "", err
	}
	return checkout, nil
}

// cloneContextRepositoryAt clones one resolved item to an exact destination.
// Hosted staging uses the same operation to retain an immutable Git checkout.
func cloneContextRepositoryAt(item ContextItem, checkout string) error {
	source, err := contextCloneSource(item)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(checkout); err == nil {
		return fmt.Errorf("context checkout destination %s already exists", checkout)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(checkout), 0o700); err != nil {
		return err
	}
	succeeded := false
	defer func() {
		if !succeeded {
			_ = os.RemoveAll(checkout)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), contextGitTimeout)
	defer cancel()
	clone := exec.CommandContext(ctx, "git", "clone", "--quiet", "--", source, checkout)
	if output, err := clone.CombinedOutput(); err != nil {
		return fmt.Errorf("cloning %s: %v: %s", source, err, strings.TrimSpace(string(output)))
	}
	if item.Commit != "" {
		commit := strings.TrimSpace(item.Commit)
		checkoutCommit := exec.CommandContext(ctx, "git", "-C", checkout, "checkout", "--quiet", "--detach", commit)
		if output, err := checkoutCommit.CombinedOutput(); err != nil {
			return fmt.Errorf("checking out %s at %s: %v: %s", source, item.Commit, err, strings.TrimSpace(string(output)))
		}
		actual, err := contextRepositoryCommit(checkout)
		if err != nil {
			return fmt.Errorf("verifying resolved commit %s: %w", item.Commit, err)
		}
		if !strings.EqualFold(actual, commit) {
			return fmt.Errorf("checked out commit %s, want resolved commit %s", actual, commit)
		}
	}
	succeeded = true
	return nil
}

func contextSourceRootName(value string) string {
	if value == "" || value == "." {
		return ""
	}
	return path.Base(value)
}

// contextItemSourceRootName returns the basename of the selected source root.
// A repository-root selection has no Path, so its basename must come from the
// repository coordinate rather than from a temporary checkout or asset name.
// This preserves credential-directory identity for selections such as owner/.aws.
func contextItemSourceRootName(item ContextItem) string {
	if name := contextSourceRootName(item.Path); name != "" {
		return name
	}
	for _, coordinate := range []string{item.Repository, item.Source} {
		source, err := factorycontext.ParseRepositorySource(coordinate)
		if err != nil {
			continue
		}
		name := source.Repo.Display
		if name == "" {
			name = source.Repo.Canonical
		}
		name = strings.TrimSuffix(path.Base(name), ".git")
		if name != "" && name != "." {
			return name
		}
	}
	return ""
}

func copyContextPath(checkout, relative, destination string, created *[]string) error {
	if relative == "" {
		relative = "."
	}
	source := filepath.Join(checkout, filepath.FromSlash(relative))
	return copyContextPathWithRootName(checkout, relative, destination, created, filepath.Base(source))
}

func copyContextPathWithRootName(checkout, relative, destination string, created *[]string, rootName string) error {
	if relative == "" {
		relative = "."
	}
	if !safeContextRelative(relative) {
		return fmt.Errorf("unsafe repository path %q", relative)
	}
	source := filepath.Join(checkout, filepath.FromSlash(relative))
	if err := assertContextSourcePath(checkout, source); err != nil {
		return fmt.Errorf("unsafe repository path %q: %w", relative, err)
	}
	if _, err := os.Lstat(source); err != nil {
		return fmt.Errorf("reading repository path %s: %w", relative, err)
	}
	if _, err := os.Lstat(destination); err == nil {
		return fmt.Errorf("destination %s already exists", destination)
	} else if !os.IsNotExist(err) {
		return err
	}
	*created = append(*created, destination)
	return copyContextTreeWithRootName(source, destination, rootName)
}

func contextCredentialFile(relative string) bool {
	return factorycontext.CredentialFile(relative)
}

func contextCredentialContent(relative string, data []byte) bool {
	return factorycontext.CredentialContent(relative, data)
}

func contextCredentialFileAtRoot(rootName, relative string) bool {
	return factorycontext.CredentialFileAtRoot(rootName, relative)
}

func contextCredentialContentAtRoot(rootName, relative string, data []byte) bool {
	return factorycontext.CredentialContentAtRoot(rootName, relative, data)
}

func copyContextTree(source, destination string) error {
	return copyContextTreeWithRootName(source, destination, filepath.Base(source))
}

func copyContextTreeWithRootName(source, destination, rootName string) error {
	files := 0
	err := filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symbolic link %s is not allowed", path)
		}
		if entry.IsDir() && strings.EqualFold(entry.Name(), ".git") {
			if relative == "." {
				return fmt.Errorf("context source root is Git metadata")
			}
			return filepath.SkipDir
		}
		if contextCredentialFileAtRoot(rootName, relative) {
			return fmt.Errorf("context contains credential file %s", filepath.ToSlash(relative))
		}
		if relative == "." {
			return os.MkdirAll(destination, 0o755)
		}
		target := filepath.Join(destination, relative)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case info.IsDir():
			return os.MkdirAll(target, info.Mode().Perm())
		case info.Mode().IsRegular():
			files++
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			return copyContextFile(path, target, info.Mode().Perm(), rootName, relative)
		default:
			return fmt.Errorf("unsupported file type at %s", path)
		}
	})
	if err != nil {
		return err
	}
	if files == 0 {
		return fmt.Errorf("context source %s contains no files", source)
	}
	return nil
}

func copyContextFile(source, destination string, mode os.FileMode, rootName, relative string) error {
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if contextCredentialContentAtRoot(rootName, relative, data) {
		return fmt.Errorf("context contains credential file %s", filepath.ToSlash(relative))
	}
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := out.Write(data); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func contextRelativePath(root, target string) (string, error) {
	relative, err := filepath.Rel(root, target)
	if err != nil {
		return "", err
	}
	if relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", fmt.Errorf("path %s escapes %s", target, root)
	}
	return relative, nil
}

// assertContextSourcePath rejects a symlink at the selected path or any of
// its ancestors below the checkout root.
func assertContextSourcePath(root, target string) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("context source root %s is not a real directory", root)
	}
	if strings.EqualFold(filepath.Base(root), ".git") {
		return fmt.Errorf("context source root %s is Git metadata", root)
	}
	relative, err := contextRelativePath(root, target)
	if err != nil {
		return err
	}
	current := root
	if relative == "." {
		return nil
	}
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		if strings.EqualFold(part, ".git") {
			return fmt.Errorf("context source %s contains Git metadata path component %s", root, part)
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("context source %s contains a symbolic link", current)
		}
		if current != target && !info.IsDir() {
			return fmt.Errorf("context source ancestor %s is not a directory", current)
		}
	}
	return nil
}

// assertContextDestinationPath checks every existing ancestor without
// following links. A missing final path is fine; a missing ancestor ends the
// walk because no later existing component can be reached through it.
func assertContextDestinationPath(root, target string) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("workspace root %s is not a real directory", root)
	}
	relative, err := contextRelativePath(root, target)
	if err != nil {
		return err
	}
	current := root
	if relative == "." {
		return nil
	}
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("context destination %s contains a symbolic link", current)
		}
		if current != target && !info.IsDir() {
			return fmt.Errorf("context destination ancestor %s is not a directory", current)
		}
	}
	return nil
}

func safeContextComponent(value string) bool {
	return factorycontext.ValidID(value)
}

func safeContextRelative(value string) bool {
	if value == "." {
		return true
	}
	if value == "" || filepath.IsAbs(value) || strings.Contains(value, `\`) ||
		strings.IndexByte(value, 0) >= 0 || filepath.VolumeName(value) != "" {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if part == "" || part == "." || part == ".." || strings.EqualFold(part, ".git") {
			return false
		}
		if len(part) > 1 && part[1] == ':' {
			return false
		}
		for _, r := range part {
			if unicode.IsControl(r) || unicode.IsSpace(r) {
				return false
			}
		}
	}
	return true
}
