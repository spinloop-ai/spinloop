# factory-api Specification

## Purpose

Provides the authenticated factory API boundary through which custom runtimes report asynchronous attempt completion without direct access to durable state.

## Requirements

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

The factory SHALL provide the runtime with its API address and a deployment secret reference at launch, using a secret reference rather than writing the credential into the project or deployment package. The runtime SHALL derive an attempt-scoped credential in memory. The API SHALL reject a credential that does not match the attempt or an invalid caller.

#### Scenario: The credential is not persisted in the project
- **WHEN** the custom runtime is deployed
- **THEN** no API credential value appears in generated files, arguments or command output

#### Scenario: A credential for another attempt is refused
- **WHEN** a runtime presents a valid credential for a different attempt
- **THEN** the API returns `401` or `403` and changes no state

### Requirement: Attempt heartbeats extend the claim

`POST /v1/attempts/{attemptID}/heartbeat` SHALL authenticate the attempt-scoped
credential and require the current claim in the request body. A valid heartbeat
SHALL extend only the active attempt's lease and return `202 Accepted`; it SHALL
NOT mark the attempt complete or change its invocation state.

#### Scenario: A live runtime keeps its claim
- **WHEN** the runtime heartbeats with its attempt credential and current claim
- **THEN** the lease is extended and the attempt remains active

#### Scenario: A stale heartbeat is refused
- **WHEN** the heartbeat names another claim or an unknown attempt
- **THEN** the API returns `409` or `404` and changes no state

### Requirement: Completion delivery is idempotent and recoverable

Repeated completion for the same attempt and result SHALL be idempotent unless a newer dispatch attempt owns the item. Priority and abort-control intents are not replacements. Transient API or secret-read failures SHALL leave the attempt retryable with the same body and idempotency key within a bounded deadline. Recovery SHALL use the final durable transcript and SHALL NOT start a duplicate agent.

#### Scenario: A duplicate completion is safe
- **WHEN** the runtime retries the same completion after a lost response
- **THEN** the API returns the recorded success without applying another state transition

#### Scenario: An API outage does not lose the attempt
- **WHEN** the completion API is unavailable when the runtime finishes
- **THEN** the durable attempt remains recoverable and a later retry can complete it without duplicate execution

#### Scenario: A lost completion is recovered from the transcript
- **WHEN** the runtime wrote its final S3 transcript but disappeared before completion committed
- **THEN** factory recovery submits the recorded result and exact log location with the same attempt identity
