# Spec Delta

## Purpose

Provides datastore-triggered dispatch of factory work to the custom AgentCore Runtime V2 while preserving durable attempt ownership, authenticated completion, and recovery.

## ADDED Requirements

### Requirement: Outbox writes trigger AgentCore dispatch
The hosted factory SHALL consume eligible DynamoDB outbox changes through Streams and EventBridge Pipe and SHALL read the full attempt row before invoking the custom runtime.

#### Scenario: Eligible outbox row starts one dispatcher
- **WHEN** an eligible outbox row names an attempt
- **THEN** the dispatcher reads that attempt and starts at most one AgentCore dispatch for it

#### Scenario: Incomplete or foreign row is refused
- **WHEN** an outbox row lacks a valid attempt identity or names another namespace
- **THEN** no runtime invocation occurs and the row remains available for diagnosis and reconciliation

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

#### Scenario: Ambiguous invocation is fenced
- **WHEN** the invocation outcome is uncertain and its lease expires
- **THEN** recovery requests a stop for the recorded session and does not admit a replacement before stop confirmation

### Requirement: Dispatcher permissions are scoped
The dispatcher SHALL receive only the DynamoDB, S3, Secrets Manager, and AgentCore invoke/stop permissions required for its selected backend. The custom runtime execution role SHALL NOT receive direct DynamoDB state-table access or a broad AgentCore invoke grant.

#### Scenario: Runtime role remains constrained
- **WHEN** the custom runtime execution role is provisioned
- **THEN** it receives only its required S3 and secret-read permissions and no direct state-table or broad invoke access
