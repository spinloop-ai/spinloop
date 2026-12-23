# Spec Delta

## ADDED Requirements

### Requirement: Alias start is an explicit daemon operation
The daemon SHALL start an alias-derived engine only when `POST /v1/aliases/{alias}/start` is received. The presence of a daemon-local alias registry or Spinloop SHALL NOT cause an engine to start on boot, and `spinloop daemon` SHALL continue to reject a positional Spinloop path.

#### Scenario: Registry presence does not auto-start
- **WHEN** the daemon starts with registered aliases but no start request
- **THEN** it remains idle and starts no engine

#### Scenario: Daemon path argument is still refused
- **WHEN** `spinloop daemon ./Spinloop` is invoked
- **THEN** the command fails and directs the caller to the alias start API

### Requirement: Alias starts use the instance supervisor
Alias-derived starts SHALL allocate through the daemon's instance manager, return an instance ID, and leave other running instances untouched. The instance-scoped status, metrics, logs, and stop behaviour from `daemon-multi-engine` SHALL apply to the resulting instance.

#### Scenario: Alias start does not displace an engine
- **WHEN** an alias start is requested while another instance is running
- **THEN** the existing instance remains running and the new instance has a distinct ID

#### Scenario: Alias instance can be stopped explicitly
- **WHEN** the caller stops the returned instance ID
- **THEN** only that alias-derived instance stops

### Requirement: Foreground serve and up dispatch are unchanged
Top-level `spinloop serve` SHALL remain a foreground engine launcher, and `spinloop up` SHALL retain fleet-first dispatch when a `fleet.yaml` is present. Alias API start SHALL NOT turn either command into a daemon supervisor or bypass fleet selection.

#### Scenario: Foreground serve stays foreground
- **WHEN** a user runs `spinloop serve` with a Spinloop
- **THEN** the engine runs in the foreground and no daemon-only alias start is implied

#### Scenario: Fleet up still chooses the fleet
- **WHEN** `spinloop up` runs in a directory containing both `fleet.yaml` and a Spinloop
- **THEN** the fleet is started and the local Spinloop is not used for dispatch

#### Scenario: Foreground API start remains refused
- **WHEN** `spinloop serve --api` receives an alias start request
- **THEN** it returns a conflict because the foreground engine is owned by serve
