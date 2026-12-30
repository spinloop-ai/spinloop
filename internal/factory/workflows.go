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

	"gopkg.in/yaml.v3"

	"github.com/spinloop-ai/spinloop/internal/workflow"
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

// WorkflowStep is the shared workflow step type. The alias keeps the
// factory's existing API source-compatible while the model lives in a leaf
// package that the repository resolver can also use.
type WorkflowStep = workflow.Step

// ValidateWorkflows checks the shared workflow definitions.
func ValidateWorkflows(workflows map[string][]WorkflowStep) error {
	return workflow.Validate(workflows)
}

// CheckItemsWorkflows checks every item the items file carries names a
// workflow the definitions define: an item naming an undefined workflow is
// an error naming the item and the name, so the command fails before it
// works an item. An item that names no workflow is unchecked.
func CheckItemsWorkflows(items []Item, workflows map[string][]WorkflowStep) error {
	for _, it := range items {
		if it.Workflow == "" || isQualifiedWorkflow(it.Workflow) {
			// Qualified repository/path references are resolved by the run's
			// shared resolver before admission. Local names retain the original
			// workflows.yaml validation here.
			continue
		}
		if _, ok := workflows[it.Workflow]; !ok {
			return fmt.Errorf("item %q names the workflow %q, which workflows.yaml does not define", it.ID, it.Workflow)
		}
	}
	return nil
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
