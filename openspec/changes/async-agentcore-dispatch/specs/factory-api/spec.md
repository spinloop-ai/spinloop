# Spec Delta

## Purpose

Provides the authenticated factory API boundary through which custom runtimes report asynchronous attempt completion without direct access to durable state.

## ADDED Requirements

### Requirement: Runtime state transitions use the factory API

A custom runtime SHALL report attempt completion through the factory API and SHALL NOT write DynamoDB state directly. The factory API SHALL authenticate the caller and validate the attempt identity and active claim before committing any state transition. S3 remains available for runtime logs and workspace objects; DynamoDB state access remains with the factory API.

#### Scenario: The runtime reports completion through the API
- **WHEN** the custom runtime finishes an attempt
- **THEN** it calls the factory completion API rather than writing DynamoDB state directly

#### Scenario: The runtime has no direct state-table access
- **WHEN** the runtime execution role is provisioned
- **THEN** it receives S3 and factory API access but no direct DynamoDB state-table permission

### Requirement: Attempt completion is conditional

`POST /v1/attempts/{attemptID}/completion` SHALL accept a terminal status, result and durable log location only when the attempt is active and the supplied claim matches the current record. A valid completion SHALL return `202 Accepted`; a stale or replaced attempt SHALL return `409` without changing state, and an unknown attempt SHALL return `404`.

#### Scenario: A valid completion is committed
- **WHEN** the runtime completes the active attempt with its current claim
- **THEN** the API commits the result and log location and returns `202 Accepted`

#### Scenario: A stale completion is refused
- **WHEN** completion arrives after removal, abort or replacement of the attempt
- **THEN** the API returns `409` and leaves the authoritative state unchanged

#### Scenario: An unknown attempt is refused
- **WHEN** the completion names an attempt the factory does not carry
- **THEN** the API returns `404` and creates no state

### Requirement: Runtime API credentials are scoped

The factory SHALL provide the runtime with its API address and an attempt-scoped credential at launch, using a secret reference rather than writing the credential into the project or deployment package. The API SHALL reject a credential that does not match the attempt or an invalid caller.

#### Scenario: The credential is not persisted in the project
- **WHEN** the custom runtime is deployed
- **THEN** no API credential value appears in generated files, arguments or command output

#### Scenario: A credential for another attempt is refused
- **WHEN** a runtime presents a valid credential for a different attempt
- **THEN** the API returns `401` or `403` and changes no state

### Requirement: Completion delivery is idempotent and recoverable

The API SHALL treat a repeated completion for the same attempt and result as an already-recorded success rather than applying it twice. A transient API failure SHALL leave the durable attempt available for the runtime or factory to retry; recovery SHALL NOT start a duplicate agent.

#### Scenario: A duplicate completion is safe
- **WHEN** the runtime retries the same completion after a lost response
- **THEN** the API returns the recorded success without applying another state transition

#### Scenario: An API outage does not lose the attempt
- **WHEN** the completion API is unavailable when the runtime finishes
- **THEN** the durable attempt remains recoverable and a later retry can complete it without duplicate execution
