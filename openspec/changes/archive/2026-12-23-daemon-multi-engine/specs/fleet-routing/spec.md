# Spec Delta

## ADDED Requirements

### Requirement: Routing selects one explicit instance per node
Routing SHALL consider every engine instance reported on each candidate node, match model or served name per instance, and carry the selected `instanceId` into endpoint resolution. It SHALL select exactly one instance per node and request, using the fleet activity preference and then deterministic `instanceId` order; it SHALL NOT aggregate instances or pick an arbitrary one.

#### Scenario: Instances on one node are ranked individually
- **WHEN** two instances on one node match the wanted model
- **THEN** the activity preference chooses one and equal activity falls back to the lexicographically smaller instance ID

#### Scenario: The chosen endpoint belongs to the chosen instance
- **WHEN** a route is resolved
- **THEN** the endpoint and engine key come from the selected instance, never another instance on the node

### Requirement: Equivalent wakes are coalesced
Concurrent wakes SHALL be coalesced by node plus model and deploy config, or the daemon SHALL make the equivalent start idempotent, so a race creates at most one equivalent engine instance. A wake SHALL use the returned instance ID and wait for that instance to become ready.

#### Scenario: Concurrent equivalent wakes share one instance
- **WHEN** two requests wake the same node for the same model and config
- **THEN** one instance is created and both callers wait on that same instance

### Requirement: Node wake never displaces a running engine
A node-level wake SHALL start only when no engine is already running on that node. If any instance is running, the start SHALL conflict and routing SHALL NOT stop it or create a replacement implicitly; only an explicitly matching existing instance may be used.

#### Scenario: A running different-model instance blocks wake
- **WHEN** a node has a running instance serving another model and the requested model is absent
- **THEN** no new engine is started and the running instance is untouched

## REMOVED Requirements

### Requirement: A node whose stored config already matches the
**Reason**: Global stored deploy configs are retired; warm starts are identified by actual instances instead.
**Migration**: Match running instances by their reported model or served name and supply the config on each start.

### Requirement: A start refused because an engine is
**Reason**: A conflict now means some engine is running on the node, not necessarily the requested model, so joining it could select the wrong instance.
**Migration**: Re-read every instance, use only an explicit matching instance, and coalesce equivalent wakes instead of joining an arbitrary conflict.
