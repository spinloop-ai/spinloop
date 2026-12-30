// Package workflow holds the shared definition of a named, ordered sequence
// of agent steps and the validation applied to those definitions.
package workflow

import (
	"fmt"
	"sort"
	"strings"
)

// Step is one named step of a workflow. Instructions is the prompt given to
// the step's agent; Tags optionally pacing the step on named limits.
type Step struct {
	Name         string   `yaml:"name"`
	Instructions string   `yaml:"instructions"`
	Tags         []string `yaml:"tags"`
}

// Definition is the repository form of a workflow: a name and its ordered
// steps. Local workflows.yaml files continue to use a map of names to steps.
type Definition struct {
	Name  string `yaml:"name"`
	Steps []Step `yaml:"steps"`
}

// Validate checks that every workflow has steps and every step has a unique,
// safe name, instructions, and well-formed, non-duplicated tags. The first
// fault names the workflow and the fault.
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
			if step.Instructions == "" {
				return fmt.Errorf("workflow %q: step %q has no instructions", name, step.Name)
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
