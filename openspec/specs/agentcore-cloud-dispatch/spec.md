# agentcore-cloud-dispatch Specification

## Purpose

Provides datastore-triggered dispatch of factory work to the custom AgentCore Runtime V2 while preserving durable attempt ownership, authenticated completion, and recovery.

## Requirements

### Requirement: Outbox writes trigger AgentCore dispatch
The hosted factory SHALL consume eligible DynamoDB outbox changes through Streams and EventBridge Pipe and SHALL read the full attempt row before invoking the custom runtime.

#### Scenario: Eligible outbox row starts one dispatcher
- **WHEN** an eligible outbox row names an attempt
- **THEN** the dispatcher reads that attempt and starts at most one AgentCore dispatch for it

#### Scenario: Incomplete or foreign row is refused
- **WHEN** an outbox row lacks a valid attempt identity or names another namespace
- **THEN** no runtime invocation occurs and the row remains available for diagnosis and reconciliation

#### Scenario: Admission is durable before delivery
- **WHEN** a hosted AgentCore item is admitted
- **THEN** the complete attempt and running async outbox row commit before the write is acknowledged and the pipe delivers that row

#### Scenario: Abort control reaches the dispatcher
- **WHEN** an abort writes a pending async abort-control row
- **THEN** the pipe delivers that control row so the dispatcher can stop the exact recorded session and confirm the durable fence

#### Scenario: Pending dispatch is not eligible
- **WHEN** a direct delivery names a pending async dispatch row
- **THEN** the dispatcher refuses invocation and leaves the row for the normal admission/recovery path

### Requirement: Invocation is claimed before the runtime call
The dispatcher SHALL atomically claim the invocation using the attempt ID and claim before calling `InvokeAgentRuntime` and SHALL NOT invoke after a terminal, aborted, removed, replaced, or expired attempt.

#### Scenario: Duplicate delivery does not invoke twice
- **WHEN** two dispatcher deliveries name the same attempt
- **THEN** only the delivery that wins the conditional invocation claim calls `InvokeAgentRuntime`

#### Scenario: Terminal attempt is not invoked
- **WHEN** the durable attempt is terminal, aborted, removed, or replaced
- **THEN** the dispatcher performs no runtime invocation and preserves the existing fence

### Requirement: Runtime identity and credentials are bound
The dispatcher SHALL use the recorded runtime ARN, region, target, and factory API secret reference and SHALL NOT place raw credentials in the invocation payload, staged files, templates, arguments, logs, or durable attempt rows.

#### Scenario: Recorded deployment identity is used
- **WHEN** the dispatcher invokes a custom runtime
- **THEN** the request uses the recorded runtime ARN, region, and target qualifier with a bounded deadline

#### Scenario: Credential material is absent
- **WHEN** an invocation payload or deployment artifact is inspected
- **THEN** it contains secret references but no raw factory, gateway, or AWS credential values

### Requirement: Runtime completion remains behind the factory API
The custom runtime SHALL report start, heartbeat, and completion through the factory API and SHALL NOT write DynamoDB state directly. Invocation acceptance and runtime health SHALL NOT be treated as work-item completion.

#### Scenario: Acceptance is not completion
- **WHEN** `InvokeAgentRuntime` returns acceptance or the runtime reports a healthy session
- **THEN** the item remains active until the factory API commits a terminal attempt transition

#### Scenario: Stale completion is refused
- **WHEN** a completion names an unknown attempt or a stale claim
- **THEN** the factory API returns the appropriate error without changing durable state

#### Scenario: Terminal replay remains authenticated
- **WHEN** an identical completion is retried after the attempt is done
- **THEN** the factory API still validates the attempt credential and refuses a wrong or missing credential

### Requirement: Durable evidence is required for success
Successful completion and recovery SHALL require a final transcript, exact log location, exact staged workspace location, and the conditional workspace-pointer and attempt commit. Staged or foreign evidence SHALL NOT be accepted as successful recovery evidence.

#### Scenario: Successful completion promotes evidence
- **WHEN** the final transcript and exact staged workspace satisfy the configured destinations
- **THEN** the factory API conditionally promotes the workspace pointer and commits the attempt outcome together

#### Scenario: Staged evidence alone is insufficient
- **WHEN** only a staged transcript or workspace object exists
- **THEN** the attempt is not treated as successfully completed

### Requirement: Failed dispatch remains recoverable
Failed delivery or ambiguous invocation SHALL remain available for DLQ or reconciliation processing and SHALL NOT cause a duplicate runtime invocation. An expired ambiguous session SHALL request `StopRuntimeSession` and retain its admission fence until the stop response and conditional durable confirmation commit.

#### Scenario: Pipe failure is retained
- **WHEN** the dispatch pipe cannot deliver an outbox record
- **THEN** the failed record is sent to the durable DLQ for later reconciliation

#### Scenario: Dispatcher failure reaches the pipe
- **WHEN** the dispatcher cannot complete its invocation handoff
- **THEN** the synchronous Lambda failure is returned to the pipe for retry or DLQ rather than acknowledged as a completed dispatch

#### Scenario: Ambiguous invocation is fenced
- **WHEN** the invocation outcome is uncertain and its lease expires
- **THEN** recovery requests a stop for the recorded session and does not admit a replacement before stop confirmation

#### Scenario: Final transcript recovery precedes expiry failure
- **WHEN** an expired attempt has a valid final transcript and exact staged workspace
- **THEN** the dispatcher requests factory-side recovery before failing the attempt or requesting a remote stop

#### Scenario: Recovery failure is not acknowledgement
- **WHEN** the factory recovery invocation fails transiently
- **THEN** the dispatcher returns the failure to the Pipe and does not fail the attempt or stop a possibly live session

#### Scenario: Terminal duplicate finishes workflow admission
- **WHEN** a successful terminal attempt lacks its deterministic next workflow child and its Pipe delivery is duplicated
- **THEN** the dispatcher requests idempotent factory recovery and does not acknowledge until that child is durable

#### Scenario: Stale recovery response is fenced
- **WHEN** a recovery response does not match the current attempt revision, status or stop state
- **THEN** the dispatcher returns an error instead of acknowledging the expired attempt or requesting a stop

### Requirement: Dispatcher permissions are scoped
The dispatcher SHALL receive only the DynamoDB permissions required for attempt/outbox transitions, exact `lambda:InvokeFunction` access to the internal factory recovery function, and AgentCore invoke/stop permissions for the recorded base runtime and exact qualified runtime-endpoint resource. It SHALL NOT receive S3 or Secrets Manager read permissions. The custom runtime execution role SHALL NOT receive direct DynamoDB state-table access or a broad AgentCore invoke grant.

#### Scenario: Runtime role remains constrained
- **WHEN** the custom runtime execution role is provisioned
- **THEN** it receives only its required S3 and secret-read permissions and no direct state-table or broad invoke access

#### Scenario: Evidence access stays behind the factory recovery boundary
- **WHEN** the dispatcher requests expired-attempt recovery
- **THEN** only the internal factory recovery function reads S3 evidence and derives the attempt credential; the dispatcher receives only identity fields and a non-secret outcome
