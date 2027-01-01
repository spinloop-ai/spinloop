// The work items file: the backlog the factory works. A file is a list
// of items in file order; each names the work its agent is given, its own
// directory (see Item.Dir), the model its agent runs against, and the tags
// that pace it — labels the run's concurrency limits count, not nodes.
package factory

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/spinloop-ai/spinloop/internal/fleet"
)

// Item is one unit of work from the items file.
type Item struct {
	// ID is the item's name within the file: unique, and the key of its
	// record in the state beside the file.
	ID string
	// Prompt is what the item's agent is told to do. An item that
	// names a workflow too is not refused: its prompt is appended to
	// the first subsequent agent step's own prompt — the item's brief
	// opening that step — and later agent steps carry the workflow's alone.
	Prompt string
	// Run is the launch-only shell command for a workflow step. It is not an
	// items-file or public API field.
	Run string
	// Step, StepIndex and StepCount are launch-only workflow metadata.
	Step      string
	StepIndex int
	StepCount int
	// DefinitionSnapshot is launch/recovery-only metadata. It is never written
	// to the items file or public API; durable dispatch records carry a deep
	// copy so a restart can prove which definition produced the progress.
	DefinitionSnapshot *workflowDefinitionSnapshot
	// Workflow is the name of the workflow whose steps the factory runs
	// in the item's place. An item carries prompt, a workflow, or
	// both: with both, the prompt leads the first subsequent agent step.
	Workflow string
	// Dir is the item's own directory: the storage location for everything
	// the factory keeps about that item's launch — the harness's own
	// working directory under a `workspace` subdirectory (ItemWorkspaceDir),
	// and, under the docker backend, its scoped config under a `config`
	// subdirectory (ItemConfigDir).
	Dir string
	// Model is the model the item's agent runs against, named the way the
	// fleet's gateway serves it: the agent's requests carry this name, and
	// the gateway routes them to whichever node serves it.
	Model string
	// Tags are the item's pacing labels, named key=value: the run's
	// per-tag concurrency limits count the items carrying them. They match
	// no node — the gateway routes by model alone. A workflow item's steps
	// are paced on their own tags where they declare them, and on these
	// where they declare none.
	Tags []string
	// Priority ranks the backlog: higher first. It defaults to the lowest,
	// and among equals file order wins.
	Priority int
	// Context is resolved launch state for a workflow's selected context
	// items. It is never authored in the items file or public item views.
	Context *ContextManifest
}

// fileItem is one item as written in the file.
type fileItem struct {
	ID       string   `yaml:"id" json:"id"`
	Prompt   string   `yaml:"prompt" json:"prompt,omitempty"`
	Workflow string   `yaml:"workflow" json:"workflow,omitempty"`
	Dir      string   `yaml:"dir" json:"dir"`
	Model    string   `yaml:"model,omitempty" json:"model,omitempty"`
	Tags     []string `yaml:"tags" json:"tags,omitempty"`
	// Priority is a pointer, so a stated zero — the lowest rank — is told
	// apart from one the file never stated.
	Priority *int `yaml:"priority" json:"priority,omitempty"`
}

// UnmarshalYAML rejects the old instructions key before ordinary decoding,
// rather than silently ignoring it when the item is decoded into the
// prompt-based shape. Merged and aliased mappings are inspected as well.
func (f *fileItem) UnmarshalYAML(node *yaml.Node) error {
	mapping, err := resolveYAMLMapping(node)
	if err != nil {
		return err
	}
	keys, err := yamlEffectiveMappingKeys(mapping, map[*yaml.Node]bool{})
	if err != nil {
		return err
	}
	type plain fileItem
	var decoded plain
	if err := mapping.Decode(&decoded); err != nil {
		return err
	}
	if keys["instructions"] {
		return legacyInstructionsError(fmt.Sprintf("item %q", decoded.ID), false)
	}
	*f = fileItem(decoded)
	return nil
}

// UnmarshalJSON applies the same no-alias rule to durable item documents.
func (f *fileItem) UnmarshalJSON(data []byte) error {
	if err := rejectLegacyJSONInstructions(data, "item", true); err != nil {
		return err
	}
	type plain fileItem
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*f = fileItem(decoded)
	return nil
}

// LoadItems reads and validates the work items file at path without a
// workflow default.
func LoadItems(path string) ([]Item, error) {
	return LoadItemsWithWorkflowDefault(path, "")
}

// LoadItemsWithWorkflowDefault reads and validates the work items file at
// path, allowing an item with neither a prompt nor a workflow only when
// defaultWorkflow names one that dispatch can inherit.
func LoadItemsWithWorkflowDefault(path, defaultWorkflow string) ([]Item, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	items, err := parseItems(data, defaultWorkflow)
	if err != nil {
		return nil, fmt.Errorf("the work items file %s: %v", path, err)
	}
	return items, nil
}

// ParseItems parses and validates the file's contents: a list of items, each
// with a unique id, prompt or a workflow (or both, the prompt
// then leading the first subsequent agent step), a working directory, and optionally a
// model — the run resolves the default where the item names none. A file
// the factory cannot parse is an error naming the fault, so the command
// stops before it works an item.
func ParseItems(data []byte) ([]Item, error) {
	return parseItems(data, "")
}

func parseItems(data []byte, defaultWorkflow string) ([]Item, error) {
	if err := ValidateYAMLDocument(data); err != nil {
		return nil, fmt.Errorf("not a list of items: %v", err)
	}
	var file []fileItem
	if err := yaml.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("not a list of items: %v", err)
	}
	items := make([]Item, 0, len(file))
	seen := map[string]int{}
	for i, f := range file {
		name := f.ID
		if name == "" {
			name = fmt.Sprintf("item %d", i+1)
		}
		if f.ID == "" {
			return nil, fmt.Errorf("%s has no id", name)
		}
		if at, dup := seen[f.ID]; dup {
			return nil, fmt.Errorf("duplicate id %q (items %d and %d)", f.ID, at+1, i+1)
		}
		seen[f.ID] = i
		if err := checkItemWithWorkflowDefault(f, defaultWorkflow); err != nil {
			return nil, err
		}
		priority := 0
		if f.Priority != nil {
			priority = *f.Priority
		}
		items = append(items, Item{
			ID:       f.ID,
			Prompt:   f.Prompt,
			Workflow: f.Workflow,
			Dir:      f.Dir,
			Model:    f.Model,
			Tags:     f.Tags,
			Priority: priority,
		})
	}
	return items, nil
}

// checkItem is the validation one item's fields pass as written in the file:
// a present id, prompt or a workflow (or both — a workflow item's
// own prompt then leads its first subsequent agent step), a working directory
// and model, and tags that are well-formed key=value pairs, no key named
// twice. The file's parse applies it. An item's prompt — or the
// workflow whose steps stand in for it — is what the item is worked on,
// so an item carrying neither is refused.
func checkItem(f fileItem) error {
	return checkItemWithWorkflowDefault(f, "")
}

func checkItemWithWorkflowDefault(f fileItem, defaultWorkflow string) error {
	if f.Prompt == "" && f.Workflow == "" && defaultWorkflow == "" {
		return fmt.Errorf("item %q has neither prompt nor a workflow", f.ID)
	}
	return validateItemFields(f.ID, f.Dir, f.Tags)
}

// validateItemFields is the fields' validation the file's own parse and the
// work list API's add path share: the working directory present, and the
// tags that are well-formed key=value pairs, no key named twice. What the
// item is worked on — its prompt, or the workflow's steps — is the
// caller's to check, and so is the model: an item may leave the model to
// the run's default (see ModelRules), which the work list resolves at
// intake and refuses where neither source names one.
func validateItemFields(id, dir string, tags []string) error {
	if id == "" {
		return fmt.Errorf("item has no id")
	}
	if id == "." || id == ".." || strings.ContainsAny(id, `/\\`) {
		return fmt.Errorf("item %q has an unsafe id: use a name without path separators or dot segments", id)
	}
	if dir == "" {
		return fmt.Errorf("item %q has no working directory", id)
	}
	for _, tag := range tags {
		if _, _, ok := fleet.SplitTag(tag); !ok {
			return fmt.Errorf("item %q's tag %q is not a key=value pair", id, tag)
		}
	}
	if keys := duplicateTagKeys(tags); keys != "" {
		return fmt.Errorf("item %q names the tag key%s more than once", id, keys)
	}
	return nil
}

// fileItemFromItem is the item's file form: the priority rendered where it
// is not the default (absent in the file), absent where it is the default.
func fileItemFromItem(it Item) fileItem {
	f := fileItem{ID: it.ID, Prompt: it.Prompt, Workflow: it.Workflow, Dir: it.Dir, Model: it.Model, Tags: it.Tags}
	if it.Priority != 0 {
		p := it.Priority
		f.Priority = &p
	}
	return f
}

// duplicateTagKeys reports the tag keys an item names more than once, as a
// comma-separated suffix for the error: the run's limits are keyed by tag,
// and an item carrying one key twice would count against two limits under
// one label — a label has to name one thing.
func duplicateTagKeys(tags []string) string {
	seen := map[string]bool{}
	var dups []string
	for _, tag := range tags {
		key, _, _ := fleet.SplitTag(tag)
		if seen[key] {
			dups = append(dups, key)
			continue
		}
		seen[key] = true
	}
	if len(dups) == 0 {
		return ""
	}
	list := ""
	for i, key := range dups {
		if i > 0 {
			list += ", "
		}
		list += fmt.Sprintf("%q", key)
	}
	return list
}

// sortedForAdmission orders the backlog the way the factory works it:
// highest priority first, and among equals, file order.
func sortedForAdmission(items []Item) []Item {
	out := make([]Item, len(items))
	copy(out, items)
	// The file order is the position in items, so a stable sort on priority
	// alone keeps it among equals.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].Priority > out[j-1].Priority; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
