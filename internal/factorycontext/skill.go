package factorycontext

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/spinloop-ai/spinloop/internal/workflowrepo"
)

// Skill is one validated agentskills.io skill directory. Dir is the absolute
// source directory; Name and Description come from SKILL.md frontmatter.
type Skill struct {
	Name        string
	Description string
	Dir         string
}

var skillNamePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// ValidateSkill validates one complete skill directory. It requires a real
// SKILL.md with agentskills.io name and description frontmatter, enforces the
// agentskills.io name rules (including the parent-directory match), and
// refuses symlinks anywhere in the bundle.
func ValidateSkill(dir string) (Skill, error) {
	absolute, err := realDirectoryRoot(dir)
	if err != nil {
		return Skill{}, fmt.Errorf("skill %s: %w", dir, err)
	}
	if err := validateBundleTree(absolute); err != nil {
		return Skill{}, fmt.Errorf("skill %s: %w", absolute, err)
	}

	definition := filepath.Join(absolute, "SKILL.md")
	info, err := os.Lstat(definition)
	if err != nil {
		if os.IsNotExist(err) {
			return Skill{}, fmt.Errorf("skill %s: SKILL.md is missing", absolute)
		}
		return Skill{}, fmt.Errorf("skill %s: reading SKILL.md: %w", absolute, err)
	}
	if !info.Mode().IsRegular() {
		return Skill{}, fmt.Errorf("skill %s: SKILL.md is not a regular file", absolute)
	}
	data, err := os.ReadFile(definition)
	if err != nil {
		return Skill{}, fmt.Errorf("skill %s: reading SKILL.md: %w", absolute, err)
	}
	metadata, err := parseFrontmatter(data)
	if err != nil {
		return Skill{}, fmt.Errorf("skill %s: %w", absolute, err)
	}
	if err := validateMetadata(metadata, filepath.Base(absolute)); err != nil {
		return Skill{}, fmt.Errorf("skill %s: %w", absolute, err)
	}
	return Skill{Name: metadata.Name, Description: metadata.Description, Dir: absolute}, nil
}

// DiscoverSkills validates the skill selection described by source within a
// checked-out repository. An implicit skills/ source discovers every immediate
// child skill directory; an explicit source path validates exactly one skill
// directory. The returned skills are sorted by name for deterministic use.
func DiscoverSkills(repoDir string, source Source) ([]Skill, error) {
	root, err := realDirectoryRoot(repoDir)
	if err != nil {
		return nil, fmt.Errorf("skill repository %s: %w", repoDir, err)
	}
	relative := source.Path
	if source.BundleRoot {
		if relative == "" {
			relative = DefaultSkillBundlePath
		}
		if relative != DefaultSkillBundlePath {
			return nil, fmt.Errorf("implicit skill bundle path %q must be %q", relative, DefaultSkillBundlePath)
		}
	} else if relative == "" {
		return nil, fmt.Errorf("skill source has no selected path")
	}
	selected, err := resolveSelectedDirectory(root, relative)
	if err != nil {
		return nil, err
	}

	if !source.BundleRoot {
		skill, err := ValidateSkill(selected)
		if err != nil {
			return nil, err
		}
		return []Skill{skill}, nil
	}

	if err := validateBundleTree(selected); err != nil {
		return nil, fmt.Errorf("skill bundle %s: %w", selected, err)
	}
	entries, err := os.ReadDir(selected)
	if err != nil {
		return nil, fmt.Errorf("reading skill bundle %s: %w", selected, err)
	}
	skills := make([]Skill, 0, len(entries))
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("skill bundle %s contains symlink %s", selected, entry.Name())
		}
		if !entry.IsDir() {
			info, err := entry.Info()
			if err != nil {
				return nil, fmt.Errorf("reading skill bundle entry %s: %w", entry.Name(), err)
			}
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("skill bundle %s contains non-regular entry %s", selected, entry.Name())
			}
			continue
		}
		if entry.Name() == ".git" {
			continue
		}
		skill, err := ValidateSkill(filepath.Join(selected, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("discovering skills in %s: %w", selected, err)
		}
		skills = append(skills, skill)
	}
	if len(skills) == 0 {
		return nil, fmt.Errorf("skill bundle %s contains no skill directories", selected)
	}
	sort.Slice(skills, func(i, j int) bool {
		if skills[i].Name == skills[j].Name {
			return skills[i].Dir < skills[j].Dir
		}
		return skills[i].Name < skills[j].Name
	})
	return skills, nil
}

// CopySkill copies one validated skill beneath destinationRoot using its
// agentskills.io name. Existing destinations are never overwritten.
func CopySkill(skill Skill, destinationRoot string) error {
	return CopySkills([]Skill{skill}, destinationRoot)
}

// CopySkillDirectory validates and copies one skill directory beneath
// destinationRoot. It is a convenience for an explicitly selected path.
func CopySkillDirectory(sourceDir, destinationRoot string) error {
	skill, err := ValidateSkill(sourceDir)
	if err != nil {
		return err
	}
	return CopySkill(skill, destinationRoot)
}

// CopySkills validates and copies complete skill directories beneath
// destinationRoot. Duplicate names and existing destinations are refused;
// failed copies remove all destinations created by the failed operation.
func CopySkills(skills []Skill, destinationRoot string) error {
	if len(skills) == 0 {
		return nil
	}
	validated := make([]Skill, len(skills))
	seen := make(map[string]string, len(skills))
	for i, skill := range skills {
		current, err := ValidateSkill(skill.Dir)
		if err != nil {
			return fmt.Errorf("copying skill %d: %w", i+1, err)
		}
		if skill.Name != "" && skill.Name != current.Name {
			return fmt.Errorf("copying skill %d: supplied name %q does not match SKILL.md name %q", i+1, skill.Name, current.Name)
		}
		if previous, ok := seen[current.Name]; ok {
			return fmt.Errorf("duplicate skill name %q in %s and %s", current.Name, previous, current.Dir)
		}
		seen[current.Name] = current.Dir
		validated[i] = current
	}

	root, err := ensureDestinationRoot(destinationRoot)
	if err != nil {
		return err
	}
	destinations := make([]string, len(validated))
	for i, skill := range validated {
		destinations[i] = filepath.Join(root, skill.Name)
		if _, err := os.Lstat(destinations[i]); err == nil {
			return fmt.Errorf("skill destination %s already exists", destinations[i])
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("checking skill destination %s: %w", destinations[i], err)
		}
	}

	created := make([]string, 0, len(validated))
	for i, skill := range validated {
		if err := copySkillDirectory(skill.Dir, destinations[i]); err != nil {
			for _, destination := range created {
				_ = os.RemoveAll(destination)
			}
			return fmt.Errorf("copying skill %q: %w", skill.Name, err)
		}
		created = append(created, destinations[i])
	}
	return nil
}

type skillFrontmatter struct {
	Name             string
	Description      string
	AllowedTools     []string
	License          string
	Compatibility    string
	Metadata         map[string]string
	CompatibilitySet bool
}

// UnmarshalYAML keeps the required and optional fields typed. yaml.v3 otherwise
// accepts numeric scalars into a Go string, which is not valid skill metadata.
// Optional null fields have the SDK's absent-field meaning.
func (f *skillFrontmatter) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("frontmatter must be a mapping")
	}
	seen := make(map[string]bool, 8)
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
			return fmt.Errorf("frontmatter field names must be strings")
		}
		field := key.Value
		if field == "allowed_tools" {
			field = "allowed-tools"
		}
		switch field {
		case "name", "description", "allowed-tools", "license", "compatibility", "metadata":
			if seen[field] {
				return fmt.Errorf("frontmatter field %q is repeated", field)
			}
			seen[field] = true
		default:
			// The SDK ignores fields it does not know about.
			continue
		}

		if value.Kind == yaml.ScalarNode && value.Tag == "!!null" {
			if field != "name" && field != "description" {
				continue
			}
		}
		switch field {
		case "name", "description", "license", "compatibility":
			if value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
				return fmt.Errorf("frontmatter field %q must be a string", field)
			}
			switch field {
			case "name":
				f.Name = value.Value
			case "description":
				f.Description = value.Value
			case "license":
				f.License = value.Value
			case "compatibility":
				f.Compatibility = value.Value
				f.CompatibilitySet = true
			}
		case "allowed-tools":
			tools, err := parseAllowedTools(value)
			if err != nil {
				return err
			}
			f.AllowedTools = tools
		case "metadata":
			metadata, err := parseSkillMetadata(value)
			if err != nil {
				return err
			}
			f.Metadata = metadata
		}
	}
	return nil
}

func parseAllowedTools(node *yaml.Node) ([]string, error) {
	switch node.Kind {
	case yaml.ScalarNode:
		if node.Tag != "!!str" {
			return nil, fmt.Errorf("frontmatter field %q must be a string or string array", "allowed-tools")
		}
		return strings.Fields(node.Value), nil
	case yaml.SequenceNode:
		tools := make([]string, 0, len(node.Content))
		for _, item := range node.Content {
			// The SDK ignores null array entries.
			if item.Kind == yaml.ScalarNode && item.Tag == "!!null" {
				continue
			}
			if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
				return nil, fmt.Errorf("frontmatter field %q must contain only strings", "allowed-tools")
			}
			tools = append(tools, item.Value)
		}
		return tools, nil
	default:
		return nil, fmt.Errorf("frontmatter field %q must be a string or string array", "allowed-tools")
	}
}

func parseSkillMetadata(node *yaml.Node) (map[string]string, error) {
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("frontmatter field %q must be a string mapping", "metadata")
	}
	metadata := make(map[string]string, len(node.Content)/2)
	seen := make(map[string]bool, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
			return nil, fmt.Errorf("frontmatter metadata keys must be strings")
		}
		if seen[key.Value] {
			return nil, fmt.Errorf("frontmatter metadata key %q is repeated", key.Value)
		}
		seen[key.Value] = true
		if value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
			return nil, fmt.Errorf("frontmatter metadata value %q must be a string", key.Value)
		}
		metadata[key.Value] = value.Value
	}
	return metadata, nil
}

func parseFrontmatter(data []byte) (skillFrontmatter, error) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || lines[0] != "---" {
		return skillFrontmatter{}, fmt.Errorf("SKILL.md has no YAML frontmatter")
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return skillFrontmatter{}, fmt.Errorf("SKILL.md frontmatter has no closing delimiter")
	}
	var metadata skillFrontmatter
	if err := yaml.Unmarshal([]byte(strings.Join(lines[1:end], "\n")), &metadata); err != nil {
		return skillFrontmatter{}, fmt.Errorf("SKILL.md has invalid frontmatter: %w", err)
	}
	return metadata, nil
}

// skillFieldLength matches JavaScript String.length: UTF-16 code units, not
// bytes and not Unicode code points. Skill names are ASCII; this matters for
// descriptions and compatibility metadata containing astral characters.
func skillFieldLength(value string) int {
	length := 0
	for _, r := range value {
		if r > 0xffff {
			length += 2
		} else {
			length++
		}
	}
	return length
}

func validateMetadata(metadata skillFrontmatter, directoryName string) error {
	if metadata.Name == "" {
		return fmt.Errorf("SKILL.md frontmatter has no name")
	}
	if skillFieldLength(metadata.Name) > 64 {
		return fmt.Errorf("SKILL.md name exceeds 64 characters")
	}
	if !skillNamePattern.MatchString(metadata.Name) || strings.Contains(metadata.Name, "--") {
		return fmt.Errorf("SKILL.md name %q must contain only lowercase letters, numbers, and single hyphens", metadata.Name)
	}
	if metadata.Name != directoryName {
		return fmt.Errorf("SKILL.md name %q does not match parent directory %q", metadata.Name, directoryName)
	}
	if strings.TrimSpace(metadata.Description) == "" {
		return fmt.Errorf("SKILL.md frontmatter has no description")
	}
	if skillFieldLength(metadata.Description) > 1024 {
		return fmt.Errorf("SKILL.md description exceeds 1024 characters")
	}
	if metadata.CompatibilitySet && (strings.TrimSpace(metadata.Compatibility) == "" || skillFieldLength(metadata.Compatibility) > 500) {
		return fmt.Errorf("SKILL.md compatibility must be non-empty and at most 500 characters")
	}
	return nil
}

func realDirectoryRoot(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("directory path is empty")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(absolute)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("%s is not a real directory", absolute)
	}
	for _, part := range strings.Split(filepath.ToSlash(absolute), "/") {
		if strings.EqualFold(part, ".git") {
			return "", fmt.Errorf("%s contains Git metadata path component .git", absolute)
		}
	}
	return absolute, nil
}

func resolveSelectedDirectory(root, relative string) (string, error) {
	clean, err := workflowrepo.CleanPath(relative)
	if err != nil {
		return "", fmt.Errorf("unsafe skill source path %q: %w", relative, err)
	}
	for _, part := range strings.Split(clean, "/") {
		if strings.EqualFold(part, ".git") {
			return "", fmt.Errorf("unsafe skill source path %q contains Git metadata", relative)
		}
	}
	current := root
	for _, part := range strings.Split(clean, "/") {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return "", fmt.Errorf("selected skill path %s: %w", current, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("selected skill path %s is not a real directory", current)
		}
	}
	rel, err := filepath.Rel(root, current)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("selected skill path %s escapes repository %s", current, root)
	}
	return current, nil
}

func validateBundleTree(root string) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if path != root && entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("skill bundle contains symlink %s", relative)
		}
		if entry.IsDir() && entry.Name() == ".git" {
			if path == root {
				return fmt.Errorf("skill bundle root is Git metadata")
			}
			return filepath.SkipDir
		}
		if CredentialFileAtRoot(filepath.Base(root), relative) {
			return fmt.Errorf("skill bundle contains credential file %s", relative)
		}
		if !entry.IsDir() {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("skill bundle contains non-regular file %s", relative)
			}
			if strings.EqualFold(entry.Name(), ".gitmodules") {
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				if CredentialContentAtRoot(filepath.Base(root), relative, data) {
					return fmt.Errorf("skill bundle contains credential-bearing .gitmodules %s", relative)
				}
			}
		}
		return nil
	})
}

func ensureDestinationRoot(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("skill destination root is empty")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(absolute, 0o700); err != nil {
		return "", fmt.Errorf("creating skill destination %s: %w", absolute, err)
	}
	info, err := os.Lstat(absolute)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("skill destination %s is not a real directory", absolute)
	}
	return absolute, nil
}

func copySkillDirectory(source, destination string) (err error) {
	if err := os.Mkdir(destination, 0o700); err != nil {
		return err
	}
	complete := false
	defer func() {
		if !complete {
			_ = os.RemoveAll(destination)
		}
	}()
	if err := copyDirectoryContents(source, destination); err != nil {
		return err
	}
	complete = true
	return nil
}

func copyDirectoryContents(source, destination string) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("skill bundle contains symlink %s", relative)
		}
		if entry.IsDir() && entry.Name() == ".git" {
			if relative == "." {
				return fmt.Errorf("skill bundle root is Git metadata")
			}
			return filepath.SkipDir
		}
		if CredentialFileAtRoot(filepath.Base(source), relative) {
			return fmt.Errorf("skill bundle contains credential file %s", relative)
		}
		if relative == "." {
			return nil
		}
		if entry.IsDir() {
			return os.Mkdir(filepath.Join(destination, relative), 0o700)
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("skill bundle contains non-regular file %s", relative)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if CredentialContentAtRoot(filepath.Base(source), relative, data) {
			return fmt.Errorf("skill bundle contains credential file %s", relative)
		}
		mode := os.FileMode(0o600)
		if info.Mode().Perm()&0o111 != 0 {
			mode = 0o700
		}
		return writeNewFile(filepath.Join(destination, relative), data, mode)
	})
}

func writeNewFile(path string, data []byte, mode os.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
