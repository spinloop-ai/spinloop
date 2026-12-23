# Spec Delta

## ADDED Requirements

### Requirement: Gateway matches every instance
The gateway SHALL consider every engine instance on every node when listing reachable models and routing requests. Matching SHALL use each instance's model id or served name and readiness, while wake candidates remain node-centric and are considered only when no engine is running on that node.

#### Scenario: A second instance adds a reachable model
- **WHEN** one node has two running instances serving different models
- **THEN** both models are listed and either can be routed to its own instance

### Requirement: Gateway selects one deterministic instance
For each matching node, the gateway SHALL select exactly one instance using the fleet activity preference and then lexicographic `instanceId` tie-break. It SHALL proxy the request to that one engine and SHALL NOT retry at another instance or node after proxying starts.

#### Scenario: Equal activity uses instance ID order
- **WHEN** two matching instances on one node have equal activity
- **THEN** the lexicographically smaller instance ID is selected deterministically

#### Scenario: A proxy failure is not retried elsewhere
- **WHEN** the selected instance refuses or fails the proxied request
- **THEN** that response or failure reaches the caller and no other instance is tried

### Requirement: Gateway wakes coalesce by workload
Concurrent cold requests SHALL coalesce wakes by node plus model and deploy config, or the daemon SHALL make the equivalent start idempotent. Every joined request SHALL wait for and proxy to the single returned instance.

#### Scenario: A cold burst creates one daemon instance
- **WHEN** concurrent requests ask for the same unserved model and config on one node
- **THEN** one engine instance is created and both requests use it

## REMOVED Requirements

### Requirement: Listing the fleet's models
**Reason**: A node can now report several instances, so listing only one implicit engine per node is incomplete.
**Migration**: Read every instance on each node; duplicates remain listed once.

### Requirement: Routing a request to a node
**Reason**: Selection must now choose one explicit instance per node rather than an implicit node engine.
**Migration**: Use all-instance matching, activity preference, and deterministic instance ID tie-break.

### Requirement: A daemon node's own control API refuses
**Reason**: The daemon now permits multiple instances, so its old second-start refusal cannot provide wake coalescing.
**Migration**: Coalesce equivalent wakes by node, model, and config or make the daemon start idempotent.
