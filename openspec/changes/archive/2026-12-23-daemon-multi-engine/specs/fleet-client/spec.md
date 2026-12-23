# Spec Delta

## ADDED Requirements

### Requirement: Fleet observation is instance-aware
Fleet status, metrics, and logs SHALL remain node-centric, but a daemon node with multiple engine instances SHALL require an explicit `instanceId`. The client SHALL return an ambiguity response naming the available instances rather than aggregate their figures or choose one arbitrarily; a single instance SHALL be selectable explicitly as well.

#### Scenario: Multiple instances require a selection
- **WHEN** status, metrics, or logs is requested for a node with two instances and no `instanceId`
- **THEN** the client returns an ambiguity response listing both IDs and reads no engine figures

#### Scenario: An explicit instance is read
- **WHEN** the caller supplies the node and `instanceId`
- **THEN** only that instance's status, metrics, or logs are returned and attributed to the node and instance

### Requirement: Node start creates an identified instance
A daemon-node start SHALL send the resolved deploy config and return the new daemon `instanceId`; it SHALL NOT use a bare start or expect a stored config. A node-level start SHALL preserve no-displacement by refusing to replace an already running engine on that node.

#### Scenario: Start reports its instance
- **WHEN** a daemon node starts successfully
- **THEN** the client reports the returned instance ID and the instance's status

#### Scenario: A running engine is not displaced
- **WHEN** a node-level start is requested while an engine is already running on that node
- **THEN** the start is refused as a conflict and the running instance is untouched

### Requirement: Node stop all is explicit
A node-level stop-all SHALL send `{ "all": true }` to stop every daemon engine instance on that node. A stop without a node target, instance ID, or explicit all target SHALL fail before contacting the node.

#### Scenario: Stop all targets the whole node
- **WHEN** the operator explicitly stops a whole node
- **THEN** the client sends `all: true` and stops every instance on that node

### Requirement: Targeted nodes remain independent
Multiple explicitly named nodes SHALL still be driven concurrently and independently, with one node's failure reported against that node without stopping the others; node selection and fleet-file ordering SHALL remain unchanged.

#### Scenario: One failure does not stop other nodes
- **WHEN** two named nodes are started and one rejects its config
- **THEN** the other node still starts and the failure is reported only against the first

## REMOVED Requirements

### Requirement: Fleet status
**Reason**: A node can now contain several engine instances, so one implicit engine row per node is insufficient.
**Migration**: Select a node and `instanceId`, or handle the client's explicit ambiguity response.

### Requirement: Fleet metrics
**Reason**: Metrics are now instance-scoped and must not be implicitly aggregated.
**Migration**: Supply `instanceId` for each daemon instance whose metrics are wanted.

### Requirement: Driving one node
**Reason**: Start and stop now require explicit daemon-instance or whole-node semantics.
**Migration**: Use a resolved config for start, an instance ID for targeted stop, or explicit whole-node stop-all.

### Requirement: The daemon's own rules still
**Reason**: Bare starts and implicit idempotent stops are retired.
**Migration**: Start with a config and stop with exactly one explicit target.

### Requirement: Fleet logs
**Reason**: Logs are now instance-scoped and multiple instances cannot be read implicitly.
**Migration**: Supply `instanceId`; retain per-node attribution and concurrent reads across explicitly selected instances.
