# Spec Delta

## ADDED Requirements

### Requirement: Multiple engine instances per daemon
The daemon SHALL supervise multiple engine instances concurrently, each with its own state, log, activity, readiness, and metrics record. A start creates a new instance unless an equivalent in-flight start is coalesced; it SHALL NOT displace or implicitly stop another running instance.

#### Scenario: Independent instances run together
- **WHEN** two valid start requests create different engine instances
- **THEN** both instances are listed and retain independent status, logs, and metrics

#### Scenario: Equivalent concurrent starts are coalesced
- **WHEN** concurrent start requests for the same node, model, and config race
- **THEN** at most one equivalent engine instance is created

### Requirement: Foreground serve exposes one existing instance
`spinloop serve --api` SHALL expose its pre-existing foreground engine through the instance routes with one stable instance ID. API start SHALL be rejected because serve owns the engine; stop SHALL accept only that ID or explicit `all: true` and SHALL end the foreground engine.

#### Scenario: Foreground start is refused
- **WHEN** `spinloop serve --api` receives a start request
- **THEN** it returns a conflict explaining that the foreground engine is already managed by serve

#### Scenario: Foreground stop is targeted
- **WHEN** the foreground engine's ID or explicit `all: true` is stopped
- **THEN** only that foreground engine is stopped and serve exits according to its normal lifecycle

## REMOVED Requirements

### Requirement: One engine per daemon
**Reason**: A daemon now supervises multiple explicitly identified engine instances.
**Migration**: Select instances by ID and use explicit whole-node stop only when intended.

### Requirement: What the daemon runs
**Reason**: Stored deploy-config fallback is retired; every start carries its own config.
**Migration**: Send a deploy config with every start and do not rely on a previously pushed config.

### Requirement: A node runs what it is told
**Reason**: Start-carried configs are no longer persisted as global daemon state.
**Migration**: Treat each start request as the complete, per-instance workload configuration.
