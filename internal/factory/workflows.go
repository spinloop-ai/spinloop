// Workflows: a named, ordered sequence of steps a work item runs in place
// of its own instructions — design, implementation, review, and the like.
// The definitions live in factory.yaml's `workflows` section; an item names
// one by name. This file holds the shape of a step, the validation the
// definitions pass before the run works an item, and the pure helpers the
// run's per-step admission works with. The step's execution — one step at a
// time, each as its own agent invocation — is the work list's, and the
// work-workflows spec governs it.
package factory

import (
	"fmt"
	"sort"
	"strings"

	"github.com/spinloop-ai/spinloop/internal/fleet"
)

// WorkflowStep is one named step of a workflow: the instructions its agent
// is given, and the tags naming the nodes the step needs — the way an
// item's tags name them. A step that names no tags runs on the nodes the
// item's own tags match.
type WorkflowStep struct {
	// Name is the step's name: unique within its workflow, and safe to use
	// as a file name — the step's kept output stands in a file named for it.
	Name string `yaml:"name"`
	// Instructions is what the step's agent is told to do.
	Instructions string `yaml:"instructions"`
	// Tags are the nodes the step needs, named the way an item's tags are
	// named. Empty means the step runs on the nodes the item's tags match.
	Tags []string `yaml:"tags"`
}

// ValidateWorkflows checks the workflow definitions: every workflow holds at
// least one step, every step carries a name and its instructions, a step's
// name is unique within its workflow and safe as a file name, and every tag
// is a well-formed key=value pair, no key named twice. The first fault is an
// error naming the workflow and the fault, so the command fails before it
// works an item.
func ValidateWorkflows(workflows map[string][]WorkflowStep) error {
	names := make([]string, 0, len(workflows))
	for name := range workflows {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		steps := workflows[name]
		if len(steps) == 0 {
			// An item naming a workflow of no steps would have no step to
			// run: the workflow is refused, naming it.
			return fmt.Errorf("workflow %q has no steps", name)
		}
		seen := map[string]bool{}
		for i, step := range steps {
			if step.Name == "" {
				return fmt.Errorf("workflow %q: step %d has no name", name, i+1)
			}
			if !isSafeStepName(step.Name) {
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
				if _, _, ok := fleet.SplitTag(tag); !ok {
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

// CheckItemsWorkflows checks every item the items file carries names a
// workflow the definitions define: an item naming an undefined workflow is
// an error naming the item and the name, so the command fails before it
// works an item. An item that names no workflow is unchecked.
func CheckItemsWorkflows(items []Item, workflows map[string][]WorkflowStep) error {
	for _, it := range items {
		if it.Workflow == "" {
			continue
		}
		if _, ok := workflows[it.Workflow]; !ok {
			return fmt.Errorf("item %q names the workflow %q, which factory.yaml does not define", it.ID, it.Workflow)
		}
	}
	return nil
}

// isSafeStepName reports whether a step's name is safe to use as a file
// name: not empty, holding no path separator, and neither "." nor "..". A
// step's kept output stands in a file named for the step, so a name that is
// not a file name would let a step write outside the item's log directory.
func isSafeStepName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	return !strings.ContainsAny(name, `/\`)
}

// stepTags is a step's effective tags: the tags the step declares, or —
// where it declares none — the tags the item carries. A step matches, and
// counts against the limits, on these.
func stepTags(step WorkflowStep, item Item) []string {
	if len(step.Tags) > 0 {
		return step.Tags
	}
	return item.Tags
}

// initSteps builds a workflow item's step progress from its definitions:
// every step pending, in the definition's order.
func initSteps(defs []WorkflowStep) []StepState {
	steps := make([]StepState, len(defs))
	for i, d := range defs {
		steps[i] = StepState{Name: d.Name, State: StepPending}
	}
	return steps
}

// definitionStepNames returns the definitions' step names, in order.
func definitionStepNames(defs []WorkflowStep) []string {
	names := make([]string, len(defs))
	for i, d := range defs {
		names[i] = d.Name
	}
	return names
}

// recordedStepNames returns a record's step names, in order.
func recordedStepNames(steps []StepState) []string {
	names := make([]string, len(steps))
	for i, s := range steps {
		names[i] = s.Name
	}
	return names
}

// sameStepNames reports whether two step-name lists name the same steps in
// the same order: a record's steps match their definitions, or the
// definitions changed under the record.
func sameStepNames(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// nextPendingIndex returns the index of the first step not done — the step
// the item is to run — or -1 where every step stands done.
func nextPendingIndex(steps []StepState) int {
	for i := range steps {
		if steps[i].State != StepDone {
			return i
		}
	}
	return -1
}
