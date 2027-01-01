package factory

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/spinloop-ai/spinloop/internal/workflow"
	"github.com/spinloop-ai/spinloop/internal/workflowrepo"
)

// ResolvedWorkflowsFile is the deploy-time sidecar containing only qualified
// repository workflow definitions. The authored workflows.yaml remains beside
// it and retains its original fields and comments.
const ResolvedWorkflowsFile = "workflows-resolved.json"

// WorkflowResolver resolves a repository/path workflow reference. The
// workflowrepo resolver implements it; the interface keeps factory tests
// independent of Git and the network.
type WorkflowResolver interface {
	Resolve(workflowrepo.Reference) (workflow.Definition, error)
}

// factoryWorkflowSteps converts the repository's shared step shape to the
// factory's durable shape. Validation is repeated at this boundary so fake or
// alternate resolvers cannot bypass the strict prompt/run grammar.
func factoryWorkflowSteps(def workflow.Definition) ([]WorkflowStep, error) {
	if err := workflow.ValidateDefinition(def); err != nil {
		return nil, err
	}
	steps := make([]WorkflowStep, len(def.Steps))
	for i, step := range def.Steps {
		steps[i] = WorkflowStep{
			Name:    step.Name,
			Prompt:  step.Prompt,
			Run:     step.Run,
			Tags:    append([]string(nil), step.Tags...),
			Context: append([]string(nil), step.Context...),
		}
		steps[i].promptSet = step.HasPrompt()
		steps[i].runSet = step.HasRun()
	}
	return steps, nil
}

// LoadHostedWorkflows loads authored local workflows and overlays the optional
// deploy-time resolved sidecar. A sidecar returns a resolver backed only by
// those staged definitions; it never constructs the machine-local Git cache.
func LoadHostedWorkflows(flagPath, defaultDir string) (map[string][]WorkflowStep, WorkflowResolver, error) {
	workflows, err := LoadWorkflows(flagPath, defaultDir)
	if err != nil {
		return nil, nil, err
	}
	// Authored qualified-looking keys are not hosted definitions. Only local
	// names survive the authored overlay; qualified entries must come from the
	// resolved sidecar and be resolved through its fail-closed resolver.
	workflows = cloneLocalWorkflowDefinitions(workflows)
	path := flagPath
	if path == "" {
		path = filepath.Join(defaultDir, WorkflowFile)
	}
	configDir := defaultDir
	if configDir == "" {
		configDir = filepath.Dir(path)
	}
	data, err := os.ReadFile(filepath.Join(configDir, ResolvedWorkflowsFile))
	if os.IsNotExist(err) {
		// Hosted deployments must never silently fetch a qualified workflow
		// from the operator's cache. An empty staged resolver preserves
		// legacy local-only workflows while failing closed for remote ones.
		return workflows, stagedWorkflowResolver{workflows: map[string][]WorkflowStep{}}, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("reading staged resolved workflows: %w", err)
	}
	var resolved map[string][]WorkflowStep
	if err := json.Unmarshal(data, &resolved); err != nil {
		return nil, nil, fmt.Errorf("parsing staged resolved workflows: %w", err)
	}
	for name, steps := range resolved {
		if !isQualifiedWorkflow(name) {
			return nil, nil, fmt.Errorf("staged resolved workflow %q is not a qualified repository reference", workflowrepo.SafeReferenceForError(name))
		}
		if _, err := workflowrepo.ParseID(name); err != nil {
			return nil, nil, fmt.Errorf("invalid staged workflow reference %q: %w", workflowrepo.SafeReferenceForError(name), err)
		}
		if err := validateResolvedWorkflowSteps(name, steps); err != nil {
			return nil, nil, err
		}
	}
	if err := ValidateWorkflows(resolved); err != nil {
		return nil, nil, fmt.Errorf("validating staged resolved workflows: %w", err)
	}
	if workflows == nil {
		workflows = make(map[string][]WorkflowStep, len(resolved))
	}
	for name, steps := range resolved {
		workflows[name] = steps
	}
	return workflows, stagedWorkflowResolver{workflows: resolved}, nil
}

func validateResolvedWorkflowSteps(name string, steps []WorkflowStep) error {
	if len(steps) == 0 {
		return nil
	}
	context := steps[0].Context
	for i := 1; i < len(steps); i++ {
		if !slices.Equal(context, steps[i].Context) {
			return fmt.Errorf("staged workflow %q has inconsistent per-step context; redeploy the factory", workflowrepo.SafeReferenceForError(name))
		}
	}
	return nil
}

// stagedWorkflowResolver resolves only definitions captured at deploy time.
// Missing entries are an error, never a reason to fetch from Git.
type stagedWorkflowResolver struct {
	workflows map[string][]WorkflowStep
}

func (stagedWorkflowResolver) stagedWorkflowResolver() {}

func hasStagedWorkflowResolver(resolver WorkflowResolver) bool {
	_, ok := resolver.(interface{ stagedWorkflowResolver() })
	return ok
}

func (r stagedWorkflowResolver) Resolve(ref workflowrepo.Reference) (workflow.Definition, error) {
	// Compare canonical repository identity, not display spelling: short,
	// host-qualified, HTTPS and SSH GitHub forms can name the same workflow.
	// Conflicting aliases fail closed even when one key is an exact match.
	var selected, exact []WorkflowStep
	matches := 0
	hasExact := false
	for name, steps := range r.workflows {
		parsed, err := workflowrepo.ParseID(name)
		if err != nil || parsed.Repo.Canonical != ref.Repo.Canonical || parsed.Path != ref.Path {
			continue
		}
		if matches > 0 && !reflect.DeepEqual(selected, steps) {
			return workflow.Definition{}, fmt.Errorf("workflow %q has conflicting staged aliases; redeploy the factory", workflowrepo.SafeReferenceForError(ref.ID()))
		}
		selected = steps
		matches++
		if name == ref.ID() {
			exact = steps
			hasExact = true
		}
	}
	if matches == 0 {
		return workflow.Definition{}, fmt.Errorf("workflow %q is not present in the staged resolved workflows; redeploy the factory", workflowrepo.SafeReferenceForError(ref.ID()))
	}
	if hasExact {
		selected = exact
	}
	def, err := resolvedWorkflowDefinition(selected)
	if err != nil {
		return workflow.Definition{}, err
	}
	def.Name = ref.ID()
	return def, nil
}

func resolvedWorkflowDefinition(steps []WorkflowStep) (workflow.Definition, error) {
	data, err := json.Marshal(steps)
	if err != nil {
		return workflow.Definition{}, fmt.Errorf("converting staged workflow steps: %w", err)
	}
	var shared []workflow.Step
	if err := json.Unmarshal(data, &shared); err != nil {
		return workflow.Definition{}, fmt.Errorf("converting staged workflow steps: %w", err)
	}
	def := workflow.Definition{Steps: shared}
	if len(steps) > 0 {
		def.Context = append([]string(nil), steps[0].Context...)
	}
	for i := range def.Steps {
		if !slices.Equal(def.Context, def.Steps[i].Context) {
			return workflow.Definition{}, fmt.Errorf("staged workflow has inconsistent per-step context")
		}
		def.Steps[i].Context = nil
	}
	return def, nil
}

// ResolveWorkflowReferences resolves every qualified workflow ID in items and
// adds its steps to the run's definition map. Local names are left untouched.
// The returned resolver is retained for items admitted later in the same run.
func ResolveWorkflowReferences(items []Item, workflows map[string][]WorkflowStep) (map[string][]WorkflowStep, WorkflowResolver, error) {
	return resolveWorkflowReferences(items, workflows, nil)
}

func resolveWorkflowReferences(items []Item, workflows map[string][]WorkflowStep, resolver WorkflowResolver) (map[string][]WorkflowStep, WorkflowResolver, error) {
	localWorkflows := cloneLocalWorkflowDefinitions(workflows)
	var resolved map[string][]WorkflowStep
	for _, item := range items {
		if item.Workflow == "" || !isQualifiedWorkflow(item.Workflow) {
			continue
		}
		if resolver == nil {
			var err error
			resolver, err = newWorkflowResolver()
			if err != nil {
				return nil, nil, fmt.Errorf("item %q names workflow %q: %w", item.ID, workflowrepo.SafeReferenceForError(item.Workflow), err)
			}
		}
		ref, err := workflowrepo.ParseID(item.Workflow)
		if err != nil {
			return nil, nil, fmt.Errorf("item %q names workflow %q: %w", item.ID, workflowrepo.SafeReferenceForError(item.Workflow), err)
		}
		def, err := resolver.Resolve(ref)
		if err != nil {
			return nil, nil, fmt.Errorf("item %q names workflow %q: %w", item.ID, workflowrepo.SafeReferenceForError(item.Workflow), err)
		}
		steps, err := factoryWorkflowSteps(def.ApplyContext())
		if err != nil {
			return nil, nil, fmt.Errorf("item %q names workflow %q: %w", item.ID, item.Workflow, err)
		}
		if resolved == nil {
			resolved = cloneWorkflowDefinitions(localWorkflows)
		}
		resolved[item.Workflow] = steps
	}
	if resolved == nil {
		return localWorkflows, resolver, nil
	}
	return resolved, resolver, nil
}

// ResolveWorkflowReferencesWithDefault resolves explicit item references and
// the run's default workflow into one definition map. The default is resolved
// as configuration, not added to any authored item.
func ResolveWorkflowReferencesWithDefault(items []Item, workflows map[string][]WorkflowStep, defaultWorkflow string, resolvers ...WorkflowResolver) (map[string][]WorkflowStep, WorkflowResolver, error) {
	var resolver WorkflowResolver
	if len(resolvers) > 0 {
		resolver = resolvers[0]
	}
	return resolveWorkflowReferencesWithDefault(items, workflows, defaultWorkflow, resolver)
}

func resolveWorkflowReferencesWithDefault(items []Item, workflows map[string][]WorkflowStep, defaultWorkflow string, resolver WorkflowResolver) (map[string][]WorkflowStep, WorkflowResolver, error) {
	resolved, resolver, err := resolveWorkflowReferences(items, workflows, resolver)
	if err != nil || defaultWorkflow == "" {
		return resolved, resolver, err
	}
	if resolved == nil {
		// No item required resolution, but the default still needs the complete
		// local and sidecar-overlaid map rather than a nil map.
		resolved = cloneLocalWorkflowDefinitions(workflows)
	}
	if isQualifiedWorkflow(defaultWorkflow) {
		if _, ok := resolved[defaultWorkflow]; ok {
			return resolved, resolver, nil
		}
		// Resolve the default into the existing map directly. Calling
		// resolveWorkflowReferences again would clone only local authored names
		// and discard qualified definitions already resolved for items.
		if resolver == nil {
			resolver, err = newWorkflowResolver()
			if err != nil {
				return nil, nil, fmt.Errorf("workflow.default: %w", err)
			}
		}
		ref, err := workflowrepo.ParseID(defaultWorkflow)
		if err != nil {
			return nil, nil, fmt.Errorf("workflow.default names workflow %q: %w", workflowrepo.SafeReferenceForError(defaultWorkflow), err)
		}
		def, err := resolver.Resolve(ref)
		if err != nil {
			return nil, nil, fmt.Errorf("workflow.default names workflow %q: %w", workflowrepo.SafeReferenceForError(defaultWorkflow), err)
		}
		steps, err := factoryWorkflowSteps(def.ApplyContext())
		if err != nil {
			return nil, nil, fmt.Errorf("workflow.default names workflow %q: %w", workflowrepo.SafeReferenceForError(defaultWorkflow), err)
		}
		resolved[defaultWorkflow] = steps
		return resolved, resolver, nil
	}
	if _, ok := resolved[defaultWorkflow]; !ok {
		return nil, nil, fmt.Errorf("workflow.default names the workflow %q, which workflows.yaml does not define", workflowrepo.SafeReferenceForError(defaultWorkflow))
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

// cloneLocalWorkflowDefinitions keeps authored local names while removing
// qualified keys. Qualified definitions are resolver results, never trusted
// authored hosted input.
func cloneLocalWorkflowDefinitions(workflows map[string][]WorkflowStep) map[string][]WorkflowStep {
	cloned := make(map[string][]WorkflowStep, len(workflows))
	for name, steps := range workflows {
		if !isQualifiedWorkflow(name) {
			cloned[name] = steps
		}
	}
	return cloned
}
