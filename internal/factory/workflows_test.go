package factory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// --- workflow definitions in workflows.yaml ----------------------------------

func TestValidateWorkflows_AWellFormedSectionLoads(t *testing.T) {
	err := ValidateWorkflows(map[string][]WorkflowStep{
		"design-build": {
			{Name: "design", Instructions: "design the thing"},
			{Name: "implement", Instructions: "implement the design", Tags: []string{"gpu=a100"}},
			{Name: "review", Instructions: "review the implementation"},
		},
	})
	if err != nil {
		t.Fatalf("a well-formed section should validate: %v", err)
	}
}

func TestValidateWorkflows_AStepWithNoNameFails(t *testing.T) {
	err := ValidateWorkflows(map[string][]WorkflowStep{
		"wf": {{Name: "", Instructions: "do"}},
	})
	if err == nil || !strings.Contains(err.Error(), `workflow "wf"`) {
		t.Errorf("a step with no name should fail naming the workflow, got %v", err)
	}
}

func TestValidateWorkflows_AStepWithNoInstructionsFails(t *testing.T) {
	err := ValidateWorkflows(map[string][]WorkflowStep{
		"wf": {{Name: "design", Instructions: ""}},
	})
	if err == nil || !strings.Contains(err.Error(), `workflow "wf"`) || !strings.Contains(err.Error(), "design") {
		t.Errorf("a step with no instructions should fail naming the workflow and the step, got %v", err)
	}
}

func TestValidateWorkflows_AStepNamedTwiceIsRefused(t *testing.T) {
	err := ValidateWorkflows(map[string][]WorkflowStep{
		"wf": {
			{Name: "design", Instructions: "one"},
			{Name: "design", Instructions: "two"},
		},
	})
	if err == nil || !strings.Contains(err.Error(), `workflow "wf"`) || !strings.Contains(err.Error(), "design") {
		t.Errorf("a step named twice should be refused naming the workflow and the name, got %v", err)
	}
}

func TestValidateWorkflows_AStepNameThatIsNotAFileNameIsRefused(t *testing.T) {
	for _, name := range []string{"a/b", `a\b`, ".", ".."} {
		err := ValidateWorkflows(map[string][]WorkflowStep{
			"wf": {{Name: name, Instructions: "do"}},
		})
		if err == nil || !strings.Contains(err.Error(), `workflow "wf"`) {
			t.Errorf("step name %q is not safe as a file name, got %v", name, err)
		}
	}
}

func TestValidateWorkflows_AMalformedTagIsRefused(t *testing.T) {
	err := ValidateWorkflows(map[string][]WorkflowStep{
		"wf": {{Name: "design", Instructions: "do", Tags: []string{"notatag"}}},
	})
	if err == nil || !strings.Contains(err.Error(), "notatag") {
		t.Errorf("a malformed tag should be refused naming the tag, got %v", err)
	}
	err = ValidateWorkflows(map[string][]WorkflowStep{
		"wf": {{Name: "design", Instructions: "do", Tags: []string{"gpu=a100", "gpu=h100"}}},
	})
	if err == nil {
		t.Error("a repeated tag key should be refused")
	}
}

func TestValidateWorkflows_AWorkflowWithNoStepsIsRefused(t *testing.T) {
	err := ValidateWorkflows(map[string][]WorkflowStep{"wf": {}})
	if err == nil || !strings.Contains(err.Error(), `workflow "wf"`) {
		t.Errorf("a workflow with no steps should be refused naming it, got %v", err)
	}
}

func TestValidateWorkflows_NoWorkflowsChangesNothing(t *testing.T) {
	if err := ValidateWorkflows(nil); err != nil {
		t.Errorf("no workflows validates: %v", err)
	}
}

func TestLoadWorkflows_TheMapLoads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "workflows.yaml")
	doc := `
design-build:
  - name: design
    instructions: design the thing
  - name: implement
    instructions: implement the design
    tags: [gpu=a100]
`
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	workflows, err := LoadWorkflows("", dir)
	if err != nil {
		t.Fatal(err)
	}
	steps, ok := workflows["design-build"]
	if !ok || len(steps) != 2 {
		t.Fatalf("the definitions should load, got %+v", workflows)
	}
	if steps[0].Name != "design" || steps[0].Instructions != "design the thing" {
		t.Errorf("the first step's fields are the file's, got %+v", steps[0])
	}
	if len(steps[1].Tags) != 1 || steps[1].Tags[0] != "gpu=a100" {
		t.Errorf("the step's tags ride on the step, got %+v", steps[1])
	}
}

// --workflows names the file, wherever the default would stand.
func TestLoadWorkflows_TheFlagNamesTheFile(t *testing.T) {
	dir := t.TempDir()
	named := filepath.Join(dir, "flows.yml")
	if err := os.WriteFile(named, []byte("wf:\n  - name: design\n    instructions: design\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	workflows, err := LoadWorkflows(named, filepath.Join(dir, "nowhere"))
	if err != nil {
		t.Fatal(err)
	}
	if steps := workflows["wf"]; len(steps) != 1 || steps[0].Name != "design" {
		t.Errorf("the flagged file is read, wherever the default stands, got %+v", workflows)
	}
}

// An absent file holds no definitions and is no fault — items that name
// no workflow are worked exactly as they were.
func TestLoadWorkflows_AnAbsentFileIsNoFault(t *testing.T) {
	workflows, err := LoadWorkflows("", filepath.Join(t.TempDir(), "none"))
	if err != nil || workflows != nil {
		t.Errorf("an absent file yields no definitions and no fault, got %+v, %v", workflows, err)
	}
}

// A file that does not parse fails naming it.
func TestLoadWorkflows_AnUnparseableFileNamesItself(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "workflows.yaml")
	if err := os.WriteFile(path, []byte("design-build: [this is: not: valid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadWorkflows("", dir)
	if err == nil || !strings.Contains(err.Error(), "workflows.yaml") {
		t.Errorf("an unparseable file should fail naming itself, got %v", err)
	}
}

// A factory.yaml that still carries the moved section is refused, naming
// workflows.yaml as the fix — and other unknown keys keep standing.
func TestLoadFactoryConfig_AStaleWorkflowsSectionIsRefused(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "factory.yaml")
	if err := os.WriteFile(path, []byte("harness: opencode\nworkflows:\n  wf:\n    - name: design\n      instructions: design\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadFactoryConfig(path, "")
	if err == nil || !strings.Contains(err.Error(), "workflows.yaml") || !strings.Contains(err.Error(), "workflows section") {
		t.Errorf("a stale section should be refused naming workflows.yaml, got %v", err)
	}
	if err := os.WriteFile(path, []byte("harness: opencode\nfutureKey: fine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFactoryConfig(path, ""); err != nil {
		t.Errorf("another unknown key keeps being tolerated, got %v", err)
	}
}

// --- the items file carries workflow ------------------------------------------

func TestCheckItemsWorkflows_AnItemNamingAnUndefinedWorkflowFails(t *testing.T) {
	items := []Item{
		{ID: "a", Workflow: "design-build"},
		{ID: "b", Instructions: "do"},
	}
	err := CheckItemsWorkflows(items, nil)
	if err == nil || !strings.Contains(err.Error(), `item "a"`) || !strings.Contains(err.Error(), "design-build") || !strings.Contains(err.Error(), "workflows.yaml") {
		t.Errorf("an item naming an undefined workflow should fail naming the item, the name and the definitions file, got %v", err)
	}
	err = CheckItemsWorkflows(items, map[string][]WorkflowStep{
		"other": {{Name: "design", Instructions: "design"}},
	})
	if err == nil || !strings.Contains(err.Error(), `item "a"`) || !strings.Contains(err.Error(), "design-build") {
		t.Errorf("an item naming a workflow the definitions do not define should fail naming the item and the name, got %v", err)
	}
	if err := CheckItemsWorkflows([]Item{{ID: "b", Instructions: "do"}}, nil); err != nil {
		t.Errorf("an item naming no workflow is unchecked: %v", err)
	}
	if err := CheckItemsWorkflows(items[:1], map[string][]WorkflowStep{
		"design-build": {{Name: "design", Instructions: "design"}},
	}); err != nil {
		t.Errorf("an item naming a defined workflow passes: %v", err)
	}
}

func TestParseItems_AnItemNamingAWorkflow(t *testing.T) {
	items, err := ParseItems([]byte(itemsFile(itemSpec{
		id: "a", dir: "./a", workflow: "design-build",
	})))
	if err != nil {
		t.Fatalf("a workflow item should parse: %v", err)
	}
	if items[0].Workflow != "design-build" || items[0].Instructions != "" {
		t.Errorf("the item carries the workflow and no instructions, got %+v", items[0])
	}
}

// Both is no longer a fault: a workflow item may carry instructions, and
// the parse keeps both fields so the run can append the item's brief to
// the first step (the seam's own test proves the prompt). Neither is
// still refused, naming the item.
func TestParseItems_AnItemCarryingBothParsesAndNeitherIsRefused(t *testing.T) {
	items, err := ParseItems([]byte(
		"- id: a\n  instructions: fix the parser\n  workflow: wf\n  dir: ./a\n"))
	if err != nil {
		t.Fatalf("an item carrying instructions and a workflow should parse: %v", err)
	}
	if items[0].Workflow != "wf" || items[0].Instructions != "fix the parser" {
		t.Errorf("both fields are kept, got %+v", items[0])
	}
	_, err = ParseItems([]byte("- id: a\n  dir: ./a\n"))
	if err == nil || !strings.Contains(err.Error(), `item "a"`) || !strings.Contains(err.Error(), "neither") {
		t.Errorf("an item carrying neither should be refused naming the item, got %v", err)
	}
}

func TestParseItems_DefaultOnlyItemNeedsAWorkflowDefault(t *testing.T) {
	data := []byte("- id: a\n  dir: ./a\n")
	if _, err := ParseItems(data); err == nil || !strings.Contains(err.Error(), "neither") {
		t.Fatalf("the no-default behaviour should remain a refusal, got %v", err)
	}
	items, err := parseItems(data, "design-build")
	if err != nil {
		t.Fatalf("a configured default should admit a default-only item: %v", err)
	}
	if items[0].Instructions != "" || items[0].Workflow != "" {
		t.Fatalf("the authored item must remain unchanged, got %+v", items[0])
	}
}

func TestItemsRoundTrip_TheWorkflowFieldRides(t *testing.T) {
	items := []Item{
		{ID: "a", Workflow: "design-build", Dir: "./a"},
		{ID: "b", Instructions: "do", Dir: "./b", Tags: []string{"gpu=a100"}, Priority: 3},
	}
	data, err := yaml.Marshal(itemsToFiles(items))
	if err != nil {
		t.Fatal(err)
	}
	var files []fileItem
	if err := yaml.Unmarshal(data, &files); err != nil {
		t.Fatal(err)
	}
	if files[0].Workflow != "design-build" || files[0].Instructions != "" {
		t.Errorf("the file form carries the workflow and no instructions, got %+v", files[0])
	}
	if files[1].Workflow != "" || files[1].Instructions != "do" {
		t.Errorf("the plain item's file form is unchanged, got %+v", files[1])
	}
}

// itemsToFiles is the items' file form, as the write path renders them.
func itemsToFiles(items []Item) []fileItem {
	files := make([]fileItem, 0, len(items))
	for _, it := range items {
		files = append(files, fileItemFromItem(it))
	}
	return files
}

func TestSameStepNames_SameCountDifferentNamesDiffer(t *testing.T) {
	if sameStepNames([]string{"design", "implement"}, []string{"planning", "implement"}) {
		t.Error("lists of the same count with a name changed differ")
	}
	if !sameStepNames([]string{"design", "implement"}, []string{"design", "implement"}) {
		t.Error("lists in the same order are the same")
	}
}
