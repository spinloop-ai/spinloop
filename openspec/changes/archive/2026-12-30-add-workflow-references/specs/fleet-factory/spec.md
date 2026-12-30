# Spec Delta

## ADDED Requirements

### Requirement: Work items accept repository workflow IDs
The backlog item grammar SHALL accept a qualified repository/path workflow ID as a `workflow` value, in addition to a local `workflows.yaml` name. Validation and admission SHALL use the same workflow resolver as the work-workflows capability.

#### Scenario: Qualified ID enters the backlog
- **WHEN** a backlog item names `spinloop-ai/spinloop-workflows/openspec` and carries the other required item fields
- **THEN** the item enters the backlog and runs the referenced workflow's steps

#### Scenario: Qualified ID added while running
- **WHEN** a running factory's backlog gains an item with an unavailable qualified workflow ID
- **THEN** that item fails on admission naming the ID, while other items continue

#### Scenario: Local workflow validation is unchanged
- **WHEN** a backlog item names an undefined local workflow
- **THEN** the existing validation failure and item-level behaviour are preserved

### Requirement: Factory workflow default is dispatch configuration
The `workflow.default` value in `factory.yaml` SHALL be read as workflow configuration, not as an item field. Foreground and durable hosted dispatch SHALL apply it only when dispatching an item with no explicit workflow, and SHALL preserve the authored item when writing backlog state. Local names and qualified IDs SHALL use the same resolver as explicit item workflows.

#### Scenario: Durable backlog retains the authored item
- **WHEN** a durable hosted factory dispatches an item with instructions but no workflow under a configured default
- **THEN** the item row remains without a workflow while the dispatch carries the default workflow and its step launch

#### Scenario: Default-only durable item is valid with a default
- **WHEN** a durable backlog contains an item with neither instructions nor a workflow and `workflow.default` is configured
- **THEN** the item can be loaded and dispatched through that default

#### Scenario: Default-only durable item remains invalid without a default
- **WHEN** a durable backlog contains an item with neither instructions nor a workflow and no default is configured
- **THEN** loading the backlog retains the existing validation error
