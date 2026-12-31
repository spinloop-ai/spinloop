# factory-api Specification

## Purpose

Provides the authenticated factory API boundary through which custom runtimes report asynchronous attempt start, heartbeat and completion without direct access to durable state.

## Requirements

### Requirement: Runtime state transitions use the factory API

A custom runtime SHALL report attempt start, heartbeat and completion through the factory API and SHALL NOT write DynamoDB state directly. The factory API SHALL authenticate the caller and validate the attempt identity and active claim before committing any state transition. S3 remains available for runtime logs and workspace objects; DynamoDB state access remains with the factory API.

#### Scenario: The runtime reports completion through the API
- **WHEN** the custom runtime finishes an attempt
- **THEN** it calls the factory completion API rather than writing DynamoDB state directly

#### Scenario: The runtime has no direct state-table access
- **WHEN** the runtime execution role is provisioned
- **THEN** it receives S3 and factory API access but no direct DynamoDB state-table permission

### Requirement: Attempt completion is conditional

`POST /v1/attempts/{attemptID}/completion` SHALL accept a new terminal transition
only when the attempt is active and the supplied claim matches the current
record. A valid new transition SHALL return `202 Accepted`; a stale or replaced
attempt SHALL return `409` without changing state, and an unknown attempt SHALL
return `404`.

#### Scenario: A valid completion is committed
- **WHEN** the runtime completes the active attempt with its current claim
- **THEN** the API commits the result and durable evidence and returns `202 Accepted`

#### Scenario: A stale completion is refused
- **WHEN** a new completion arrives after removal, abort or replacement of the attempt
- **THEN** the API returns `409` and leaves the authoritative state unchanged

#### Scenario: An unknown attempt is refused
- **WHEN** the completion names an attempt the factory does not carry
- **THEN** the API returns `404` and creates no state

### Requirement: Completion evidence distinguishes success from failure

A successful custom-runtime completion SHALL carry the exact final log location
and immutable staged workspace location. A failed completion MAY omit those
objects when the corresponding writes failed and SHALL NOT be treated as
successful recovery evidence.

#### Scenario: A failed completion need not invent evidence
- **WHEN** a failed attempt cannot write its workspace or log object
- **THEN** the completion may record the failure without those objects and is not successful recovery evidence

### Requirement: Completion retries preserve fences

An identical retry (same body and idempotency key) of an already recorded
completion SHALL return the recorded success without another state transition
only while no abort, removal or
replacement fence has since committed and no newer dispatch attempt owns the
item; otherwise it SHALL be refused without changing state.

#### Scenario: A terminal completion retry is idempotent
- **WHEN** the runtime retries the identical completion after the first transition committed, with no later fence or replacement
- **THEN** the API returns the recorded success without applying another transition

#### Scenario: A terminal completion retry cannot bypass a later fence
- **WHEN** an abort, removal or replacement commits after the first completion but before its identical retry
- **THEN** the API refuses the retry and leaves the fence authoritative

### Requirement: Invocation payloads carry secret references

For credential delivery, the factory SHALL provide the runtime with its API
address and only the deployment secret reference (`factoryApiSecretArn`) in the
invocation payload, never a raw credential. The factory SHALL persist the attempt
credential's hash and reference.

#### Scenario: The invocation carries a secret reference
- **WHEN** the factory invokes the custom runtime
- **THEN** the payload names the factory API secret ARN and no raw credential

### Requirement: Trusted control-plane configuration

The factory control plane is trusted. Deployment environment values SHALL take
precedence over invocation compatibility fields. Payload values MAY be used only
when the deployment value is absent.

#### Scenario: Deployment configuration wins over payload compatibility values
- **WHEN** the deployment environment and invocation payload name different endpoints or destinations
- **THEN** the deployment environment values are used without a payload conflict error

#### Scenario: A legacy payload fallback remains usable
- **WHEN** the deployment environment omits an endpoint or secret reference and the trusted control plane supplies it
- **THEN** the runtime uses the payload fallback

### Requirement: Runtime derives attempt credentials in memory

The runtime SHALL read the referenced secret and derive the raw attempt-scoped
HMAC credential in memory for `/start`, `/heartbeat` and `/completion`. Neither
the secret nor the derived credential SHALL appear in the invocation payload,
project, deployment package, arguments, output or durable attempt row.

#### Scenario: The credential is not persisted in the project
- **WHEN** the custom runtime is deployed
- **THEN** no API credential value appears in generated files, arguments or command output

### Requirement: Attempt credentials are authenticated

The API SHALL reject a credential that does not match the attempt or an invalid
caller.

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

### Requirement: Completion delivery is retryable and recoverable

Priority changes are not replacements; abort and removal intents are fences, not
newer dispatch attempts, and a new completion after abort or removal remains
refused. Transient API or secret-read failures SHALL leave the attempt retryable
with the same body and idempotency key within a bounded deadline. Recovery SHALL
use the final durable transcript and SHALL NOT start a duplicate agent.

#### Scenario: An API outage does not lose the attempt
- **WHEN** the completion API is unavailable when the runtime finishes
- **THEN** the durable attempt remains recoverable and a later retry can complete it without duplicate execution

#### Scenario: A lost completion is recovered from the transcript
- **WHEN** the runtime wrote its final S3 transcript but disappeared before completion committed
- **THEN** factory recovery submits the recorded result and exact log location with the same attempt identity

### Requirement: Runtime execution has one durable owner

`POST /v1/attempts/{attemptID}/start` SHALL atomically claim execution for the
supplied attempt, claim, session identity and `Idempotency-Key`. The custom
runtime SHALL supply a non-empty key; a call without one SHALL NOT be treated as
proof of delivery identity. The first eligible execution claim SHALL return
`started: true`.

#### Scenario: Concurrent independent start requests have one winner
- **WHEN** two processes request execution for the same attempt identity with different idempotency keys
- **THEN** only one receives `started: true`; the other receives a no-start decision without side effects or lease renewal

### Requirement: Start retries are idempotent without renewal

A retry with the same delivery idempotency key while the original attempt remains
active SHALL return the original decision without another execution or
lease/revision renewal.

#### Scenario: Concurrent same-key retries do not create another owner
- **WHEN** two processes retry the same delivery idempotency key while the original attempt remains active
- **THEN** they receive the original decision without another execution or lease/revision renewal

#### Scenario: A same-key start retry is an idempotent replay
- **WHEN** the runtime retries the original start with the same idempotency key while the original attempt remains active
- **THEN** it receives the original decision without another execution or lease/revision renewal

### Requirement: Start decisions fence duplicates and terminal attempts

A different delivery, or a terminal, aborted, removed, expired or fenced attempt,
SHALL return `started: false` without workspace, agent, log or completion side
effects or lease renewal; a terminal or fenced replay SHALL NOT authorize another
execution.

#### Scenario: A terminal replay never authorizes execution
- **WHEN** a start delivery arrives after the attempt became terminal or fenced
- **THEN** it returns `started: false` without side effects or lease renewal, even if an earlier delivery used the same key

#### Scenario: A duplicate delivery cannot start another execution
- **WHEN** two runtime processes deliver the same attempt after one has claimed execution or completed
- **THEN** exactly one execution starts and the other performs no workspace, agent, log or completion side effect

### Requirement: Start decisions are authenticated and bounded

The start endpoint SHALL authenticate the attempt-scoped credential. Unknown
attempts SHALL return `404`, invalid credentials `401`/`403`, and a mismatched
identity `409`. The runtime SHALL NOT execute without a successful start decision,
including when that decision is transiently unavailable.

#### Scenario: A revision race is retried without changing the completion
- **WHEN** completion loses an optimistic revision race to a heartbeat
- **THEN** the same body and idempotency key are retried within the bounded deadline rather than treated as a stale attempt
