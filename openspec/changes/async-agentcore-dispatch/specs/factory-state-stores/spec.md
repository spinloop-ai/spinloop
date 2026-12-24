# Spec Delta

## ADDED Requirements

### Requirement: Asynchronous attempts have durable identities

An asynchronous runtime dispatch SHALL record its item or workflow step, unique
attempt ID, runtime session, claim or lease, dispatch state and timestamps in
the shared state before admission is acknowledged. The record SHALL be
sufficient to recover the attempt after the factory or runtime process ends.

#### Scenario: Admission is durable before acknowledgement
- **WHEN** the custom runtime accepts an item
- **THEN** the attempt identity and dispatch intent are committed before the factory acknowledges admission

#### Scenario: A cold start can read the attempt
- **WHEN** a factory restarts while an asynchronous attempt is active
- **THEN** it reads the durable attempt identity and recovers according to that record

### Requirement: Asynchronous completion is conditional and fenced

The runtime SHALL submit completion to the factory API. The API SHALL update
the item or step only when its attempt ID and claim still match the active
record. Completion SHALL carry the result and durable log location. A completion
after removal, abort or replacement of the attempt SHALL be refused without
changing the authoritative state.

#### Scenario: A valid completion is committed
- **WHEN** the runtime completes the active attempt
- **THEN** the item or step records its result and log location and the next workflow step can be admitted

#### Scenario: A stale completion is refused
- **WHEN** completion arrives after removal, abort or a newer attempt
- **THEN** the stale completion changes no state and cannot revive the item

### Requirement: Asynchronous recovery avoids duplicate execution

Recovery SHALL resume an interrupted attempt or mark it failed according to the
durable record, and SHALL NOT start a second agent while the original attempt
or its claim remains active. Retry and stale-dispatch handling SHALL preserve
the same attempt fencing as foreground dispatch.

#### Scenario: An interrupted attempt is recovered once
- **WHEN** an asynchronous attempt is interrupted before completion
- **THEN** recovery resumes or fails that attempt without starting a duplicate agent

#### Scenario: A stale dispatch cannot start work twice
- **WHEN** a delayed dispatch event arrives for an attempt already running or completed
- **THEN** the active claim prevents a second agent from starting
