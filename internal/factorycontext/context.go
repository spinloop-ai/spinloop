package factorycontext

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/spinloop-ai/spinloop/internal/yamlutil"
)

// FileName is the default context registry filename.
const FileName = "context.yaml"

// Kind identifies the type of a context item.
type Kind string

const (
	// SkillKind identifies an item whose source selects skill bundles.
	SkillKind Kind = "skill"
	// RepoKind identifies an item whose source selects a repository.
	RepoKind Kind = "repo"
)

// Item is one skills or repos entry in context.yaml. Kind is populated by the
// loader; the file itself uses the containing list to determine the type.
type Item struct {
	ID     string `yaml:"id" json:"id"`
	Source string `yaml:"source" json:"source"`
	Kind   Kind   `yaml:"-" json:"kind"`
}

// UnmarshalYAML keeps registry fields typed and rejects unknown entry keys,
// including credential-bearing fields that are not part of the schema.
func (i *Item) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("context entry must be a mapping")
	}
	seen := make(map[string]bool, 2)
	for pos := 0; pos+1 < len(node.Content); pos += 2 {
		key, value := node.Content[pos], node.Content[pos+1]
		if key.Kind != yaml.ScalarNode {
			return fmt.Errorf("context entry field names must be strings")
		}
		if key.Value != "id" && key.Value != "source" {
			return fmt.Errorf("unknown context entry field %q", key.Value)
		}
		if seen[key.Value] {
			return fmt.Errorf("context entry field %q is repeated", key.Value)
		}
		seen[key.Value] = true
		if value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
			return fmt.Errorf("context entry field %q must be a string", key.Value)
		}
		if key.Value == "id" {
			i.ID = value.Value
		} else {
			i.Source = value.Value
		}
	}
	return nil
}

// Registry is the validated contents of context.yaml. Path records the file
// that was loaded. Skills and Repos retain their authored order.
type Registry struct {
	Path string `yaml:"-" json:"-"`
	// Exists distinguishes an absent optional file from a present empty file.
	Exists bool   `yaml:"-" json:"-"`
	Skills []Item `yaml:"skills" json:"skills"`
	Repos  []Item `yaml:"repos" json:"repos"`
}

// Load reads a context registry. An explicit flagPath takes precedence;
// otherwise the file is resolved beside factoryPath when a factory
// configuration was loaded, or beside itemsPath when it was not. With neither
// path, context.yaml in the working directory is used. An absent file returns
// an empty registry and no error.
func Load(flagPath, factoryPath, itemsPath string) (Registry, error) {
	path := flagPath
	if path == "" {
		switch {
		case factoryPath != "":
			path = filepath.Join(filepath.Dir(factoryPath), FileName)
		case itemsPath != "":
			path = filepath.Join(filepath.Dir(itemsPath), FileName)
		default:
			path = FileName
		}
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			if flagPath != "" {
				return Registry{}, fmt.Errorf("reading %s: %w", path, err)
			}
			return Registry{Path: path}, nil
		}
		return Registry{}, fmt.Errorf("reading %s: %w", path, err)
	}

	if err := yamlutil.ValidateDocument(data); err != nil {
		return Registry{}, fmt.Errorf("parsing %s: %w", path, err)
	}
	registry := Registry{Path: path, Exists: true}
	decoder := yaml.NewDecoder(strings.NewReader(string(data)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&registry); err != nil {
		if err == io.EOF {
			registry.Path = path
			return registry, nil
		}
		return Registry{}, fmt.Errorf("parsing %s: %w", path, err)
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return Registry{}, fmt.Errorf("parsing %s: multiple YAML documents are not allowed", path)
		}
		return Registry{}, fmt.Errorf("parsing %s: %w", path, err)
	}

	registry.Path = path
	for i := range registry.Skills {
		registry.Skills[i].Kind = SkillKind
	}
	for i := range registry.Repos {
		registry.Repos[i].Kind = RepoKind
	}
	if err := registry.Validate(); err != nil {
		return Registry{}, err
	}
	return registry, nil
}

// Items returns all registry entries in skill-then-repository order, with
// their kinds populated. The returned slice does not alias the registry lists.
func (r Registry) Items() []Item {
	items := make([]Item, 0, len(r.Skills)+len(r.Repos))
	for _, item := range r.Skills {
		item.Kind = SkillKind
		items = append(items, item)
	}
	for _, item := range r.Repos {
		item.Kind = RepoKind
		items = append(items, item)
	}
	return items
}

// ByID finds one declared context item by its globally unique ID.
func (r Registry) ByID(id string) (Item, bool) {
	for _, item := range r.Items() {
		if item.ID == id {
			return item, true
		}
	}
	return Item{}, false
}

// Validate checks required fields, safe path-component IDs, global ID
// uniqueness, and the source grammar for every entry.
func (r Registry) Validate() error {
	path := r.Path
	if path == "" {
		path = FileName
	}
	seen := make(map[string]Kind, len(r.Skills)+len(r.Repos))
	groups := []struct {
		kind  Kind
		items []Item
	}{
		{kind: SkillKind, items: r.Skills},
		{kind: RepoKind, items: r.Repos},
	}
	for _, group := range groups {
		for i, item := range group.items {
			entry := fmt.Sprintf("%s entry %d", group.kind, i+1)
			if strings.TrimSpace(item.ID) == "" {
				return fmt.Errorf("%s: %s has no id", path, entry)
			}
			if !safeID(item.ID) {
				return fmt.Errorf("%s: %s id %q is not safe as a single path component", path, entry, item.ID)
			}
			if strings.TrimSpace(item.Source) == "" {
				return fmt.Errorf("%s: %s (id %q) has no source", path, entry, item.ID)
			}
			if previous, ok := seen[item.ID]; ok {
				return fmt.Errorf("%s: context ID %q is declared more than once (%s and %s)", path, item.ID, previous, group.kind)
			}
			seen[item.ID] = group.kind

			var err error
			if group.kind == SkillKind {
				_, err = ParseSkillSource(item.Source)
			} else {
				_, err = ParseRepositorySource(item.Source)
			}
			if err != nil {
				return fmt.Errorf("%s: %s (id %q): %w", path, entry, item.ID, err)
			}
		}
	}
	return nil
}

// ValidID reports whether id is safe to use as one context path component.
// Git metadata is never a valid context identifier, including on case-insensitive
// filesystems.
func ValidID(id string) bool {
	if id == "" || id == "." || id == ".." || strings.EqualFold(id, ".git") ||
		strings.ContainsAny(id, `/\\`) || strings.Contains(id, ":") ||
		strings.IndexByte(id, 0) >= 0 || filepath.IsAbs(id) || filepath.VolumeName(id) != "" {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func safeID(id string) bool {
	return ValidID(id)
}
