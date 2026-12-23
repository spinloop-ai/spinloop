# Spec Delta

## ADDED Requirements

### Requirement: Every daemon engine stops before EC2 shutdown
For a graceful stop, pause, restart, or idle-sweep shutdown, the stop Lambda SHALL call the on-instance daemon with `POST /v1/stop` and `{ "all": true }` before calling EC2 `StopInstances`, explicitly stopping every daemon engine instance. The daemon engine IDs SHALL NOT be confused with the EC2 instance ID. If the daemon is unreachable, the EC2 stop SHALL still proceed as a best-effort operation.

#### Scenario: Graceful shutdown targets all engines
- **WHEN** the stop Lambda gracefully stops a running EC2 instance
- **THEN** it sends the explicit daemon `all: true` stop first and only then stops EC2

#### Scenario: One unreachable daemon does not strand engines silently
- **WHEN** the daemon stop call fails or times out
- **THEN** the Lambda records or logs the best-effort failure and still proceeds with the EC2 stop

## REMOVED Requirements

### Requirement: Engine is stopped before the EC2 instance
**Reason**: A single empty stop no longer addresses every engine on a multi-instance daemon.
**Migration**: Send `{ "all": true }` to `POST /v1/stop` before the EC2 stop.
