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
