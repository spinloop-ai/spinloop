# Spec Delta

## ADDED Requirements

### Requirement: Workflow definitions support legacy and context forms
In addition to the existing map of workflow name to ordered step list, a workflow MAY be declared as an object with a `steps` list and an optional workflow-level `context` list of context-item IDs. Step validation and all existing step behaviour SHALL remain unchanged.

#### Scenario: An object workflow carries steps and context
- **WHEN** workflows.yaml carries an object with a `steps` list and a `context` list of declared context-item IDs
- **THEN** the run holds the ordered steps and the selected context

#### Scenario: The legacy list form remains valid
- **WHEN** workflows.yaml carries the existing map of workflow name to an ordered step list without a `context` field
- **THEN** the workflow parses and runs exactly as it did before

### Requirement: Workflow context is applied to every step
A workflow's optional `context` list SHALL select items declared in `context.yaml`, and the selected context SHALL be materialised for every step launch of that workflow. The list SHALL NOT alter step order, instructions, tags, or per-step state.

#### Scenario: Selected context reaches the first and later steps
- **WHEN** a workflow selects a context repository and a skill and runs two steps
- **THEN** both the repository and skill are available to each step's harness

#### Scenario: No context list preserves existing launches
- **WHEN** a workflow has no `context` list
- **THEN** its steps receive the same prompts and workspace content as before

#### Scenario: A default workflow carries its context
- **WHEN** `workflow.default` names a workflow with context and an item inherits that default
- **THEN** the selected context is materialised while the authored item remains unchanged

### Requirement: Per-step context is not a separate selection
Workflow context SHALL be declared once at workflow level. A `context` field on an individual step SHALL be rejected during YAML decoding in both local and repository workflow forms rather than being accepted or silently discarded.

#### Scenario: A step declares its own context
- **WHEN** a local or repository workflow step contains a `context` field
- **THEN** workflow loading fails with a per-step context error before launch

### Requirement: Unknown workflow context fails before launch
An unknown or duplicate context ID SHALL fail before the workflow's first launch, naming the workflow and ID. A context failure SHALL NOT allow a later step to run with a different context.

#### Scenario: An unknown ID stops the workflow
- **WHEN** a workflow names a context ID absent from context.yaml
- **THEN** no step of that workflow launches, and the error names the workflow and ID

#### Scenario: A duplicate ID stops the workflow
- **WHEN** a workflow lists the same context ID twice
- **THEN** no step launches, and the error names the duplicated ID

### Requirement: Context changes under recorded progress are refused
While an item has recorded step progress, changing the workflow's context list SHALL fail the item on the next admission, naming the change, rather than silently mixing context versions across steps.

#### Scenario: A context list changes after a completed step
- **WHEN** an item has completed one step and its workflow's context list changes
- **THEN** the item fails on the next admission naming the change, and no later step runs with the new context

#### Scenario: Unchanged context resumes normally
- **WHEN** a restarted item's workflow has the same context list as its recorded progress
- **THEN** the interrupted step resumes with that context
