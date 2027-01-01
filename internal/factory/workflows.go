// Workflows: a named, ordered sequence of steps a work item runs in place
// of its own prompt — design, implementation, review, and the like.
// The definitions live in workflows.yaml, beside the factory.yaml the run
// read; an item names one by name. This file holds the shape of a step,
// the loading of the definitions file, the validation the definitions
// pass before the run works an item, and the pure helpers the run's
// per-step admission works with. The step's execution — one step at a
// time, each as its own agent or shell invocation — is the work list's, and the
// work-workflows spec governs it.
package factory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/workflow"
	"github.com/spinloop-ai/spinloop/internal/workflowrepo"
)

// WorkflowFile is the name the definitions file carries where the run
// resolves it itself: workflows.yaml, beside the factory.yaml it read.
const WorkflowFile = "workflows.yaml"

// workflowDefinitions keeps the workflow name attached to a step decode
// error. yaml.v3 otherwise reports only the step, which is not enough for an
// operator to find the faulty entry in a multi-workflow file.
type workflowDefinitions map[string][]WorkflowStep

func (w *workflowDefinitions) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		*w = nil
		return nil
	}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("workflow definitions must be a map")
	}
	decoded := make(workflowDefinitions, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		name := node.Content[i].Value
		var steps []WorkflowStep
		if err := node.Content[i+1].Decode(&steps); err != nil {
			return fmt.Errorf("workflow %q: %w", name, err)
		}
		decoded[name] = steps
	}
	*w = decoded
	return nil
}

// legacyInstructionsError is deliberately explicit about migration. Unknown
// fields are normally ignored by yaml.v3 and encoding/json; accepting one as
// an alias here would silently discard the operator's actual input.
func legacyInstructionsError(context string, durable bool) error {
	if durable {
		return fmt.Errorf("%s uses the old instructions field: back up the affected state, rename instructions to prompt, rewrite the affected rows or documents, and restart", context)
	}
	return fmt.Errorf("%s uses the old instructions field: rename instructions to prompt (or run for a shell step)", context)
}

// rejectLegacyJSONInstructions refuses the old key before ordinary decoding,
// including keys nested in a durable dispatch document. The walk is limited to
// JSON object keys; prompt text containing the word is not affected.
func rejectLegacyJSONInstructions(data []byte, context string, durable bool) error {
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	var walk func(any) error
	walk = func(value any) error {
		switch value := value.(type) {
		case map[string]any:
			if _, found := value["instructions"]; found {
				return legacyInstructionsError(context, durable)
			}
			for _, child := range value {
				if err := walk(child); err != nil {
					return err
				}
			}
		case []any:
			for _, child := range value {
				if err := walk(child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(value)
}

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
	if err := ValidateYAMLDocument(data); err != nil {
		return nil, fmt.Errorf("parsing %s: %v", path, err)
	}
	var raw map[string]yaml.Node
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parsing %s: %v", path, err)
	}
	if raw == nil {
		return nil, nil
	}
	workflows := make(map[string][]WorkflowStep, len(raw))
	for name, node := range raw {
		if node.Kind == yaml.SequenceNode {
			var steps []WorkflowStep
			if err := node.Decode(&steps); err != nil {
				return nil, fmt.Errorf("parsing %s: workflow %q: %v", path, workflowrepo.SafeReferenceForError(name), err)
			}
			workflows[name] = steps
			continue
		}
		var def workflow.Definition
		if err := node.Decode(&def); err != nil {
			return nil, fmt.Errorf("parsing %s: workflow %q: %v", path, workflowrepo.SafeReferenceForError(name), err)
		}
		// In the map-of-workflows form the key is the definition name; the
		// optional name field inside the object is not required.
		def.Name = name
		steps, err := factoryWorkflowSteps(def.ApplyContext())
		if err != nil {
			return nil, fmt.Errorf("parsing %s: workflow %q: %v", path, name, err)
		}
		workflows[name] = steps
	}
	return workflows, nil
}

// WorkflowStep is one named step of a workflow: the prompt its agent
// is given, and the tags naming the nodes the step needs — the way an
// item's tags name them. A step that names no tags runs on the nodes the
// item's own tags match.
type WorkflowStep struct {
	// Name is the step's name: unique within its workflow, and safe to use
	// as a file name — the step's kept output stands in a file named for it.
	Name string `yaml:"name" json:"name"`
	// Prompt is what the step's agent is told to do.
	Prompt string `yaml:"prompt" json:"prompt,omitempty"`
	// Run is a multiline shell command executed instead of an agent prompt.
	Run string `yaml:"run" json:"run,omitempty"`
	// Tags are the nodes the step needs, named the way an item's tags are
	// named. Empty means the step runs on the nodes the item's tags match.
	Tags []string `yaml:"tags" json:"tags,omitempty"`
	// Context carries the workflow-level context-item IDs on the effective step.
	Context []string `yaml:"context" json:"context,omitempty"`

	promptSet bool
	runSet    bool
}

// resolveYAMLMapping follows aliases without allowing a cyclic alias to
// recurse forever. YAML merge keys are handled separately by the key walker.
func resolveYAMLMapping(node *yaml.Node) (*yaml.Node, error) {
	seen := map[*yaml.Node]bool{}
	for node != nil && node.Kind == yaml.AliasNode {
		if seen[node] {
			return nil, fmt.Errorf("cyclic YAML alias")
		}
		seen[node] = true
		node = node.Alias
	}
	if node == nil || node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("expected a YAML mapping")
	}
	return node, nil
}

// yamlEffectiveMappingKeys includes keys contributed by YAML merge mappings,
// including aliases and sequences of merge sources. Direct keys still decode
// with yaml.v3's normal override rules; this walk is only for strict validation.
func yamlEffectiveMappingKeys(node *yaml.Node, seen map[*yaml.Node]bool) (map[string]bool, error) {
	mapping, err := resolveYAMLMapping(node)
	if err != nil {
		return nil, err
	}
	if seen[mapping] {
		return nil, fmt.Errorf("cyclic YAML merge")
	}
	seen[mapping] = true
	defer delete(seen, mapping)
	keys := map[string]bool{}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		key, value := mapping.Content[i], mapping.Content[i+1]
		if key.Value != "<<" && key.Tag != "!!merge" {
			keys[key.Value] = true
			continue
		}
		sources := []*yaml.Node{value}
		if value.Kind == yaml.SequenceNode {
			sources = value.Content
		}
		for _, source := range sources {
			merged, err := yamlEffectiveMappingKeys(source, seen)
			if err != nil {
				return nil, err
			}
			for name := range merged {
				keys[name] = true
			}
		}
	}
	return keys, nil
}

// UnmarshalYAML preserves field presence for validation and rejects the old
// instructions key before ordinary decoding, rather than letting yaml.v3
// silently ignore it. Merged and aliased mappings are inspected as well.
func (s *WorkflowStep) UnmarshalYAML(node *yaml.Node) error {
	mapping, err := resolveYAMLMapping(node)
	if err != nil {
		return err
	}
	keys, err := yamlEffectiveMappingKeys(mapping, map[*yaml.Node]bool{})
	if err != nil {
		return err
	}
	type plain WorkflowStep
	var decoded plain
	if err := mapping.Decode(&decoded); err != nil {
		return err
	}
	if keys["context"] {
		return fmt.Errorf("per-step context is not allowed; declare context on the workflow")
	}
	if keys["instructions"] {
		return legacyInstructionsError(fmt.Sprintf("workflow step %q", decoded.Name), false)
	}
	for key := range keys {
		switch key {
		case "prompt":
			decoded.promptSet = true
		case "run":
			decoded.runSet = true
		}
	}
	*s = WorkflowStep(decoded)
	return nil
}

// UnmarshalJSON gives durable and API-shaped workflow steps the same strict
// old-field refusal and presence tracking as YAML.
func (s *WorkflowStep) UnmarshalJSON(data []byte) error {
	if err := rejectLegacyJSONInstructions(data, "workflow step", true); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	type plain WorkflowStep
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	_, decoded.promptSet = fields["prompt"]
	_, decoded.runSet = fields["run"]
	*s = WorkflowStep(decoded)
	return nil
}

// ValidateWorkflows checks the workflow definitions: every workflow holds at
// least one step, every step carries a name and exactly one of prompt or run, a step's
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
			promptPresent := step.promptSet || step.Prompt != ""
			runPresent := step.runSet || step.Run != ""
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
		if it.Workflow == "" || isQualifiedWorkflow(it.Workflow) {
			// Qualified repository/path references are resolved by the run's
			// shared resolver before admission. Local names retain the original
			// workflows.yaml validation here.
			continue
		}
		defs, ok := workflows[it.Workflow]
		if !ok {
			return fmt.Errorf("item %q names the workflow %q, which workflows.yaml does not define", it.ID, workflowrepo.SafeReferenceForError(it.Workflow))
		}
		if it.Prompt != "" && firstAgentStepIndex(defs) < 0 {
			return fmt.Errorf("item %q prompt has no subsequent agent step", it.ID)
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
// stepKind identifies which of the two mutually exclusive inputs a step uses.
// Validation rejects ambiguous steps before this helper is used for a launch.
func stepKind(step WorkflowStep) string {
	if step.runSet || step.Run != "" {
		return "run"
	}
	return "prompt"
}

// stepInputFingerprint is a stable hash of the step's kind and complete input.
// Step names are compared separately; including the kind here prevents a
// prompt and an identical-looking shell script from being treated as equal.
func stepInputFingerprint(step WorkflowStep) string {
	kind := stepKind(step)
	input := step.Prompt
	if kind == "run" {
		input = step.Run
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%s", kind, len(input), input)))
	return hex.EncodeToString(sum[:])
}

// firstAgentStepIndex returns the first step that can consume an agent prompt.
func firstAgentStepIndex(defs []WorkflowStep) int {
	for i, step := range defs {
		if step.promptSet || step.Prompt != "" {
			return i
		}
	}
	return -1
}

// workflowStepPrompt resolves the prompt for one step, including an item's
// brief only at the first subsequent agent step. Shell steps never consume it.
func workflowStepPrompt(item Item, defs []WorkflowStep, idx int) (string, error) {
	if idx < 0 || idx >= len(defs) {
		return "", fmt.Errorf("item %q has no step at index %d", item.ID, idx)
	}
	if item.Prompt == "" {
		return defs[idx].Prompt, nil
	}
	first := firstAgentStepIndex(defs)
	if first < 0 {
		return "", fmt.Errorf("item %q prompt has no subsequent agent step", item.ID)
	}
	if idx == first {
		return appendLead(defs[idx].Prompt, item.Prompt), nil
	}
	return defs[idx].Prompt, nil
}

// withStepMetadata attaches the non-secret identity used by shell steps.
func withStepMetadata(item Item, step WorkflowStep, idx int, steps []StepState) Item {
	item.Step = step.Name
	item.StepIndex = idx + 1
	item.StepCount = len(steps)
	return item
}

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

// workflowStepIdentity is the non-secret definition identity retained beside
// recorded progress. The name is checked independently of the input hash so a
// rename and an input edit have different, actionable diagnostics.
type workflowStepIdentity struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Fingerprint string `json:"fingerprint"`
}

type workflowDefinitionSnapshot struct {
	Workflow string                 `json:"workflow"`
	Steps    []workflowStepIdentity `json:"steps"`
}

func cloneWorkflowDefinitionSnapshot(snapshot workflowDefinitionSnapshot) workflowDefinitionSnapshot {
	snapshot.Steps = append([]workflowStepIdentity(nil), snapshot.Steps...)
	return snapshot
}

func cloneWorkflowDefinitionSnapshotPtr(snapshot *workflowDefinitionSnapshot) *workflowDefinitionSnapshot {
	if snapshot == nil {
		return nil
	}
	cloned := cloneWorkflowDefinitionSnapshot(*snapshot)
	return &cloned
}

func sameWorkflowDefinitionSnapshot(left, right workflowDefinitionSnapshot) bool {
	if left.Workflow != right.Workflow || len(left.Steps) != len(right.Steps) {
		return false
	}
	for i := range left.Steps {
		if left.Steps[i] != right.Steps[i] {
			return false
		}
	}
	return true
}

func cloneWorkflowInputs(inputs map[string]workflowDefinitionSnapshot) map[string]workflowDefinitionSnapshot {
	cloned := make(map[string]workflowDefinitionSnapshot, len(inputs))
	for id, snapshot := range inputs {
		cloned[id] = cloneWorkflowDefinitionSnapshot(snapshot)
	}
	return cloned
}

func attachWorkflowInputsToItems(items []Item, inputs map[string]workflowDefinitionSnapshot) {
	for i := range items {
		if snapshot, found := inputs[items[i].ID]; found {
			items[i].DefinitionSnapshot = cloneWorkflowDefinitionSnapshotPtr(&snapshot)
		}
	}
}

func snapshotWorkflowDefinition(workflow string, defs []WorkflowStep) workflowDefinitionSnapshot {
	snapshot := workflowDefinitionSnapshot{Workflow: workflow, Steps: make([]workflowStepIdentity, len(defs))}
	for i, step := range defs {
		snapshot.Steps[i] = workflowStepIdentity{Name: step.Name, Kind: stepKind(step), Fingerprint: stepInputFingerprint(step)}
	}
	return snapshot
}

func (snapshot workflowDefinitionSnapshot) matches(workflow string, defs []WorkflowStep) bool {
	if snapshot.Workflow != workflow || len(snapshot.Steps) != len(defs) {
		return false
	}
	for i, step := range defs {
		recorded := snapshot.Steps[i]
		if recorded.Name != step.Name || recorded.Kind != stepKind(step) || recorded.Fingerprint != stepInputFingerprint(step) {
			return false
		}
	}
	return true
}

func legacyWorkflowSnapshotError(itemID string) error {
	return fmt.Errorf("item %q has recorded workflow progress without a durable step-input snapshot: back up the state, rewrite the recorded workflow with its step names, kinds and input fingerprints, or remove the progress before restarting", itemID)
}

// workflowInputsPath returns the file-state sidecar path. The exact *fileStore
// check is intentional: test and embedder stores may embed fileStore but do
// not have a durable state path of their own.
func workflowInputsPath(store Store) (string, bool) {
	file, ok := store.(*fileStore)
	if !ok || file.statePath == "" {
		return "", false
	}
	return file.statePath + ".workflows.json", true
}

func workflowInputsDurable(store Store) bool {
	switch state := store.(type) {
	case *fileStore:
		_, ok := workflowInputsPath(state)
		return ok
	case *dynamoStore:
		return true
	default:
		return false
	}
}

func loadWorkflowInputsForStore(store Store, ids ...string) (map[string]workflowDefinitionSnapshot, error) {
	inputs := map[string]workflowDefinitionSnapshot{}
	switch state := store.(type) {
	case *fileStore:
		path, ok := workflowInputsPath(state)
		if !ok {
			return inputs, nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				return inputs, nil
			}
			return nil, fmt.Errorf("reading durable workflow definition state %s: %v", path, err)
		}
		if err := json.Unmarshal(data, &inputs); err != nil {
			return nil, fmt.Errorf("the durable workflow definition state %s is invalid: %v", path, err)
		}
	case *dynamoStore:
		return state.loadWorkflowInputs(ids...)
	default:
		// A process-local Store cannot provide restart durability. Keep its
		// existing in-memory behavior; real file and DynamoDB stores take the
		// durable branches above.
		return inputs, nil
	}
	if inputs == nil {
		inputs = map[string]workflowDefinitionSnapshot{}
	}
	inputs = cloneWorkflowInputs(inputs)
	for id, snapshot := range inputs {
		if snapshot.Workflow == "" || len(snapshot.Steps) == 0 {
			return nil, legacyWorkflowSnapshotError(id)
		}
		for _, step := range snapshot.Steps {
			if step.Name == "" || (step.Kind != "prompt" && step.Kind != "run") || step.Fingerprint == "" {
				return nil, legacyWorkflowSnapshotError(id)
			}
		}
	}
	return inputs, nil
}

func saveWorkflowInputsForStore(store Store, inputs map[string]workflowDefinitionSnapshot) error {
	switch state := store.(type) {
	case *fileStore:
		path, ok := workflowInputsPath(state)
		if !ok {
			return nil
		}
		if len(inputs) == 0 {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("removing durable workflow definition state %s: %v", path, err)
			}
			return nil
		}
		data, err := json.MarshalIndent(inputs, "", "  ")
		if err != nil {
			return err
		}
		if err := writeItemsFileData(path, data); err != nil {
			return fmt.Errorf("writing durable workflow definition state %s: %v", path, err)
		}
		return nil
	case *dynamoStore:
		return state.saveWorkflowInputs(inputs)
	default:
		return nil
	}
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
