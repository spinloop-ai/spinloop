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
