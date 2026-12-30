# Spec Delta

## ADDED Requirements

### Requirement: Workflow cache uses the resolved config directory
The workflow repository cache SHALL be located beneath the single config directory returned by spinloop's existing config-location resolver, rather than a separately computed home or project path.

#### Scenario: Default cache location
- **WHEN** no config override is set and the default config directory resolves
- **THEN** pulled workflows are cached beneath that default directory

#### Scenario: Override cache location
- **WHEN** `SPINLOOP_CONFIG_DIR` is set
- **THEN** pulled workflows are cached beneath that override verbatim

#### Scenario: Unresolvable config directory
- **WHEN** no config directory can be resolved
- **THEN** workflow commands fail naming `SPINLOOP_CONFIG_DIR` and do not create a cache at a relative fallback path
