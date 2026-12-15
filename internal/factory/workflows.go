// Workflows: a named, ordered sequence of steps a work item runs in place
// of its own instructions — design, implementation, review, and the like.
// The definitions live in workflows.yaml, beside the factory.yaml the run
// read; an item names one by name. This file holds the shape of a step,
// the loading of the definitions file, the validation the definitions
// pass before the run works an item, and the pure helpers the run's
// per-step admission works with. The step's execution — one step at a
// time, each as its own agent invocation — is the work list's, and the
// work-workflows spec governs it.
package factory

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/spinloop-ai/spinloop/internal/fleet"
)

// WorkflowFile is the name the definitions file carries where the run
// resolves it itself: workflows.yaml, beside the factory.yaml it read.
const WorkflowFile = "workflows.yaml"

// LoadWorkflows reads the workflow definitions: flagPath where it is
// given, else workflows.yaml under defaultDir — the directory of the
// factory.yaml the run loaded, standing for the items file's directory
// where none was read. Where neither file exists it returns nil
// definitions and no error: a run with no definitions works items that
// name no workflow exactly as it always did. A present file that does
// not parse is an error naming it. The file is the map itself — like
// the items file, it carries its section's content, not a wrapper key.
func LoadWorkflows(flagPath, defaultDir string) (map[string][]WorkflowStep, error) {
	path := flagPath
	if path == "" {
		path = filepath.Join(defaultDir, WorkflowFile)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading %s: %v", path, err)
	}
	var workflows map[string][]WorkflowStep
	if err := yaml.Unmarshal(data, &workflows); err != nil {
		return nil, fmt.Errorf("parsing %s: %v", path, err)
	}
	return workflows, nil
}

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
			return fmt.Errorf("item %q names the workflow %q, which workflows.yaml does not define", it.ID, it.Workflow)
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
