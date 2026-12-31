# Spec Delta

## ADDED Requirements

### Requirement: Qualified repository workflow references
A work item's `workflow` field SHALL accept either a local name defined in `workflows.yaml` or a qualified repository/path workflow ID. A qualified ID SHALL be resolved through the workflow repository cache, fetching the repository when necessary; existing local names SHALL retain their current behaviour.

#### Scenario: Local name still resolves
- **WHEN** an item names a workflow defined in the run's `workflows.yaml`
- **THEN** the item runs that local definition exactly as before

#### Scenario: Short repository ID resolves
- **WHEN** an item names `spinloop-ai/spinloop-workflows/design-build-review`
- **THEN** the factory fetches or uses the cached definition at that repository path and runs its steps

#### Scenario: SSH repository ID resolves
- **WHEN** an item names `git@github.com:another-org/some-workflows/some-workflow`
- **THEN** the factory resolves the definition from that SSH repository and path

#### Scenario: Remote definition is unavailable
- **WHEN** a qualified workflow cannot be fetched or parsed
- **THEN** the factory fails naming the item, workflow ID, and the `spinloop workflow pull` command that can repair the cache

#### Scenario: Remote definition is held for the run
- **WHEN** a remote workflow is resolved and the repository changes while the factory is running
- **THEN** the running item keeps the definition it resolved unless the item is admitted again after a restart

### Requirement: A default workflow is applied at dispatch
`factory.yaml` MAY carry `workflow.default`, a local `workflows.yaml` name or qualified repository/path ID. At dispatch, it SHALL apply only to a copy of an item with no explicit `workflow`; an item's own workflow SHALL win. No default SHALL change existing behaviour. The authored items file, durable item row, and API view SHALL NOT acquire the default.

#### Scenario: Local default is inherited by an item with instructions
- **WHEN** `workflow.default` names a workflow defined in `workflows.yaml` and an item has instructions but no `workflow`
- **THEN** the dispatch runs that local workflow's steps while the authored item remains unchanged

#### Scenario: Qualified default is resolved through the repository cache
- **WHEN** `workflow.default` is a qualified repository/path ID and an item has no explicit `workflow`
- **THEN** the factory resolves the default through the workflow repository cache and runs its steps at dispatch

#### Scenario: Explicit item workflow wins
- **WHEN** an item names its own workflow and `workflow.default` names another
- **THEN** the item runs its own workflow and the default is not applied

#### Scenario: No default changes nothing
- **WHEN** `workflow.default` is absent or empty
- **THEN** items without an explicit workflow retain their existing plain-item behaviour and validation

#### Scenario: Default-only item is admitted when a default exists
- **WHEN** an item carries neither instructions nor a workflow and `workflow.default` names a defined workflow
- **THEN** the item enters the backlog and runs the default workflow at dispatch

#### Scenario: Default-only item is still refused without a default
- **WHEN** an item carries neither instructions nor a workflow and no default is configured
- **THEN** the existing error naming the item is preserved
