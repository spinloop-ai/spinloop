package factory

import (
	"fmt"

	"github.com/spinloop-ai/spinloop/internal/workflow"
	"github.com/spinloop-ai/spinloop/internal/workflowrepo"
)

// WorkflowResolver resolves a repository/path workflow reference. The
// workflowrepo resolver implements it; the interface keeps factory tests
// independent of Git and the network.
type WorkflowResolver interface {
	Resolve(workflowrepo.Reference) (workflow.Definition, error)
}

// ResolveWorkflowReferences resolves every qualified workflow ID in items and
// adds its steps to the run's definition map. Local names are left untouched.
// The returned resolver is retained for items admitted later in the same run.
func ResolveWorkflowReferences(items []Item, workflows map[string][]WorkflowStep) (map[string][]WorkflowStep, WorkflowResolver, error) {
	return resolveWorkflowReferences(items, workflows, nil)
}

func resolveWorkflowReferences(items []Item, workflows map[string][]WorkflowStep, resolver WorkflowResolver) (map[string][]WorkflowStep, WorkflowResolver, error) {
	var resolved map[string][]WorkflowStep
	for _, item := range items {
		if item.Workflow == "" || !isQualifiedWorkflow(item.Workflow) {
			continue
		}
		if resolver == nil {
			var err error
			resolver, err = newWorkflowResolver()
			if err != nil {
				return nil, nil, fmt.Errorf("item %q names workflow %q: %w", item.ID, item.Workflow, err)
			}
		}
		ref, err := workflowrepo.ParseID(item.Workflow)
		if err != nil {
			return nil, nil, fmt.Errorf("item %q names workflow %q: %w", item.ID, item.Workflow, err)
		}
		def, err := resolver.Resolve(ref)
		if err != nil {
			return nil, nil, fmt.Errorf("item %q names workflow %q: %w", item.ID, item.Workflow, err)
		}
		if resolved == nil {
			resolved = cloneWorkflowDefinitions(workflows)
		}
		resolved[item.Workflow] = def.Steps
	}
	if resolved == nil {
		return workflows, resolver, nil
	}
	return resolved, resolver, nil
}

// ResolveWorkflowReferencesWithDefault resolves explicit item references and
// the run's default workflow into one definition map. The default is resolved
// as configuration, not added to any authored item.
func ResolveWorkflowReferencesWithDefault(items []Item, workflows map[string][]WorkflowStep, defaultWorkflow string) (map[string][]WorkflowStep, WorkflowResolver, error) {
	return resolveWorkflowReferencesWithDefault(items, workflows, defaultWorkflow, nil)
}

func resolveWorkflowReferencesWithDefault(items []Item, workflows map[string][]WorkflowStep, defaultWorkflow string, resolver WorkflowResolver) (map[string][]WorkflowStep, WorkflowResolver, error) {
	resolved, resolver, err := resolveWorkflowReferences(items, workflows, resolver)
	if err != nil || defaultWorkflow == "" {
		return resolved, resolver, err
	}
	if isQualifiedWorkflow(defaultWorkflow) {
		if _, ok := resolved[defaultWorkflow]; ok {
			return resolved, resolver, nil
		}
		// Resolve the default through the same path as an item reference,
		// without manufacturing an authored backlog item.
		resolved, resolver, err = resolveWorkflowReferences([]Item{{ID: "workflow.default", Workflow: defaultWorkflow}}, resolved, resolver)
		if err != nil {
			return nil, nil, fmt.Errorf("workflow.default: %w", err)
		}
		return resolved, resolver, nil
	}
	if _, ok := resolved[defaultWorkflow]; !ok {
		return nil, nil, fmt.Errorf("workflow.default names the workflow %q, which workflows.yaml does not define", defaultWorkflow)
	}
	return resolved, resolver, nil
}

func newWorkflowResolver() (WorkflowResolver, error) {
	cache, err := workflowrepo.NewCache()
	if err != nil {
		return nil, err
	}
	return workflowrepo.NewResolver(cache), nil
}

func isQualifiedWorkflow(value string) bool {
	return workflowrepo.IsQualified(value)
}

func cloneWorkflowDefinitions(workflows map[string][]WorkflowStep) map[string][]WorkflowStep {
	cloned := make(map[string][]WorkflowStep, len(workflows)+1)
	for name, steps := range workflows {
		cloned[name] = steps
	}
	return cloned
}
