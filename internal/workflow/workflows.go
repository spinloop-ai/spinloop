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
// step on named limits. Context carries workflow-level context-item IDs on the
// effective step; authored YAML declares it on the workflow, not per step.
type Step struct {
	Name   string   `yaml:"name" json:"name"`
	Prompt string   `yaml:"prompt" json:"prompt,omitempty"`
	Run    string   `yaml:"run" json:"run,omitempty"`
	Tags   []string `yaml:"tags" json:"tags,omitempty"`
	// Context carries the workflow-level context-item IDs on the effective
	// step. JSON is used for the deploy-time resolved-workflow sidecar.
	Context []string `yaml:"context" json:"context,omitempty"`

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
// and per-step context before ordinary decoding. Context is copied onto
// effective steps by Definition.ApplyContext.
func (s *Step) UnmarshalYAML(node *yaml.Node) error {
	name := ""
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			switch node.Content[i].Value {
			case "name":
				name = node.Content[i+1].Value
			case "context":
				return fmt.Errorf("per-step context is not allowed; declare context on the workflow")
			case "instructions":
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

// Definition is the repository form of a workflow: a name, its ordered steps,
// and an optional workflow-level context selection. Local workflows.yaml files
// continue to use a map of names to steps or these definition objects.
type Definition struct {
	Name    string   `yaml:"name" json:"name"`
	Steps   []Step   `yaml:"steps" json:"steps"`
	Context []string `yaml:"context" json:"context,omitempty"`
}

// ApplyContext copies a workflow-level context selection onto each effective
// step, preserving the existing map-of-steps representation used by factory.
func (d Definition) ApplyContext() Definition {
	for i := range d.Steps {
		d.Steps[i].Context = append([]string(nil), d.Context...)
	}
	return d
}

// Validate checks that every workflow has steps and every step has a unique,
// safe name, exactly one non-empty prompt or run input, well-formed context
// IDs, and well-formed, non-duplicated tags. The first fault names the workflow
// and the fault.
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
			seenContext := map[string]bool{}
			for _, id := range step.Context {
				if id == "" {
					return fmt.Errorf("workflow %q: step %q has an empty context item ID", name, step.Name)
				}
				if seenContext[id] {
					return fmt.Errorf("workflow %q: step %q names context item %q more than once", name, step.Name, id)
				}
				seenContext[id] = true
			}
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
	seen := map[string]bool{}
	for _, id := range def.Context {
		if id == "" {
			return fmt.Errorf("workflow %q has an empty context item ID", def.Name)
		}
		if seen[id] {
			return fmt.Errorf("workflow %q names context item %q more than once", def.Name, id)
		}
		seen[id] = true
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
