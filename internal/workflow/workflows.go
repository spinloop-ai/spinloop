// Package workflow holds the shared definition of a named, ordered sequence
// of agent and shell steps and the validation applied to those definitions.
package workflow

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Step is one named step of a workflow. Prompt is given to the step's agent;
// Run is a multiline POSIX shell command instead. Tags optionally pace the
// step on named limits.
type Step struct {
	Name   string   `yaml:"name" json:"name"`
	Prompt string   `yaml:"prompt" json:"prompt,omitempty"`
	Run    string   `yaml:"run" json:"run,omitempty"`
	Tags   []string `yaml:"tags" json:"tags,omitempty"`

	promptSet bool
	runSet    bool
}

// HasPrompt reports whether the step declares an agent prompt, including an
// explicitly present but empty prompt for validation.
func (s Step) HasPrompt() bool { return s.promptSet || s.Prompt != "" }

// HasRun reports whether the step declares a shell command, including an
// explicitly present but empty command for validation.
func (s Step) HasRun() bool { return s.runSet || s.Run != "" }

// UnmarshalYAML preserves input presence and rejects the old instructions key
// before ordinary decoding, rather than silently ignoring it.
func (s *Step) UnmarshalYAML(node *yaml.Node) error {
	name := ""
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == "name" {
				name = node.Content[i+1].Value
			}
		}
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == "instructions" {
				return fmt.Errorf("workflow step %q uses the old instructions field: rename instructions to prompt (or run for a shell step)", name)
			}
		}
	}
	type plain Step
	var decoded plain
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		switch node.Content[i].Value {
		case "prompt":
			decoded.promptSet = true
		case "run":
			decoded.runSet = true
		}
	}
	*s = Step(decoded)
	return nil
}

// UnmarshalJSON gives durable and API-shaped workflow steps the same strict
// old-field refusal and presence tracking as YAML.
func (s *Step) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if _, found := fields["instructions"]; found {
		return fmt.Errorf("workflow step uses the old instructions field: back up the affected state, rename instructions to prompt, rewrite the affected rows or documents, and restart")
	}
	type plain Step
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	_, decoded.promptSet = fields["prompt"]
	_, decoded.runSet = fields["run"]
	*s = Step(decoded)
	return nil
}

// Definition is the repository form of a workflow: a name and its ordered
// steps. Local workflows.yaml files continue to use a map of names to steps.
type Definition struct {
	Name  string `yaml:"name" json:"name"`
	Steps []Step `yaml:"steps" json:"steps"`
}

// Validate checks that every workflow has steps and every step has a unique,
// safe name, exactly one non-empty prompt or run input, and well-formed,
// non-duplicated tags. The first fault names the workflow and the fault.
func Validate(workflows map[string][]Step) error {
	names := make([]string, 0, len(workflows))
	for name := range workflows {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		steps := workflows[name]
		if len(steps) == 0 {
			return fmt.Errorf("workflow %q has no steps", name)
		}
		seen := map[string]bool{}
		for i, step := range steps {
			if step.Name == "" {
				return fmt.Errorf("workflow %q: step %d has no name", name, i+1)
			}
			if !safeStepName(step.Name) {
				return fmt.Errorf("workflow %q: step name %q is not safe as a file name", name, step.Name)
			}
			promptPresent := step.HasPrompt()
			runPresent := step.HasRun()
			if promptPresent == runPresent {
				return fmt.Errorf("workflow %q: step %q must carry exactly one of prompt or run", name, step.Name)
			}
			if promptPresent && step.Prompt == "" {
				return fmt.Errorf("workflow %q: step %q has an empty prompt", name, step.Name)
			}
			if runPresent && step.Run == "" {
				return fmt.Errorf("workflow %q: step %q has an empty run command", name, step.Name)
			}
			if seen[step.Name] {
				return fmt.Errorf("workflow %q: step name %q is named twice", name, step.Name)
			}
			seen[step.Name] = true
			for _, tag := range step.Tags {
				if _, _, ok := splitTag(tag); !ok {
					return fmt.Errorf("workflow %q: step %q's tag %q is not a key=value pair", name, step.Name, tag)
				}
			}
			if keys := duplicateTagKeys(step.Tags); keys != "" {
				return fmt.Errorf("workflow %q: step %q names the tag key%s more than once", name, step.Name, keys)
			}
		}
	}
	return nil
}

// ValidateDefinition validates one repository workflow definition.
func ValidateDefinition(def Definition) error {
	if def.Name == "" {
		return fmt.Errorf("workflow has no name")
	}
	return Validate(map[string][]Step{def.Name: def.Steps})
}

// safeStepName reports whether a step name is safe to use as a file name.
func safeStepName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	return !strings.ContainsAny(name, `/\`)
}

// splitTag divides a key=value tag into its parts.
func splitTag(tag string) (key, value string, ok bool) {
	i := strings.Index(tag, "=")
	if i <= 0 || i == len(tag)-1 {
		return "", "", false
	}
	return tag[:i], tag[i+1:], true
}

// duplicateTagKeys reports tag keys named more than once.
func duplicateTagKeys(tags []string) string {
	seen := map[string]bool{}
	var dups []string
	for _, tag := range tags {
		key, _, _ := splitTag(tag)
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
