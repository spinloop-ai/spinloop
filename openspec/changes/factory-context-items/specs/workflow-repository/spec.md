# Spec Delta

## ADDED Requirements

### Requirement: Repository workflows can declare context items
A repository `workflow.yaml` SHALL allow an optional top-level `context` list of context-item IDs alongside `name` and `steps`. The IDs SHALL use the same context registry and validation as local workflows, and an existing repository workflow without `context` SHALL remain valid.

#### Scenario: A repository workflow declares context
- **WHEN** a cached repository workflow contains `name`, ordered `steps`, and a `context` list of declared IDs
- **THEN** the factory resolves the workflow with that context selection

#### Scenario: An existing repository workflow remains valid
- **WHEN** a repository `workflow.yaml` contains only `name` and `steps`
- **THEN** it parses and runs without context exactly as before

#### Scenario: A repository workflow names an unknown context ID
- **WHEN** a repository workflow's context list names an ID absent from the factory's context.yaml
- **THEN** the workflow fails before its first launch, naming the workflow and context ID
