# Spec Delta

## ADDED Requirements

### Requirement: Asynchronous attempts have durable identities

Before admission, an asynchronous dispatch SHALL record its item/step, attempt
ID, session, invocation state, claim/lease, dispatch state and timestamps in
shared state. The record SHALL support recovery after either process ends. An
active attempt SHALL fence later admission even if item state is missing or
names another attempt. Repeating the same session and work SHALL return the
existing active attempt for a watch; different work with that session SHALL be
refused.

#### Scenario: Admission is durable before acknowledgement
- **WHEN** the custom runtime accepts an item
- **THEN** the attempt identity and dispatch intent are committed before the factory acknowledges admission

#### Scenario: A cold start can read the attempt
- **WHEN** a factory restarts while an asynchronous attempt is active
- **THEN** it reads the durable attempt identity and recovers according to that record

#### Scenario: A missing item state cannot hide an active claim
- **WHEN** an active attempt row exists but its item state row is missing or names a newer attempt
- **THEN** admission refuses a second invocation and recovery surfaces the inconsistency

#### Scenario: An admission retry reattaches to its attempt
- **WHEN** the same session and work are admitted again while the attempt is active
- **THEN** the existing attempt and claim are returned for watching without another invocation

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

### Requirement: Final attempt logs have an exact durable location

The runtime SHALL write a relative log key beneath the configured prefix and an
exact S3 location in its final transcript. The transcript SHALL carry the exact
attempt ID and claim; mismatches SHALL be refused. Successful status aliases
SHALL require `workspaceCommitted: true`. Reads SHALL prefer the exact location
over a stale relative key. Recovery SHALL submit that result/location without
invoking the agent again.

#### Scenario: The final object is read exactly
- **WHEN** an attempt record carries both an original log key and a final S3 location
- **THEN** the final object is returned and the original object is not substituted

### Requirement: A successful recovery transcript follows the workspace commit

The runtime SHALL write a staged transcript before uploading the workspace and
SHALL write the final successful transcript only after that upload succeeds. A
staged transcript, or a successful transcript without `workspaceCommitted: true`,
SHALL NOT be treated as a completed workspace/result by recovery. Failed attempt
transcripts remain recoverable as failures.

#### Scenario: A staged transcript is not final evidence
- **WHEN** recovery reads a transcript written before the workspace upload
- **THEN** it does not complete the attempt as a successful result

#### Scenario: A post-commit transcript is final evidence
- **WHEN** recovery reads the successful transcript written after the workspace upload
- **THEN** it can submit the recorded result and exact log location

### Requirement: Asynchronous recovery avoids duplicate execution

Recovery SHALL resume an interrupted attempt, recover a final transcript, or
mark an expired or never-invoked claim failed according to the durable record,
and SHALL NOT start a second agent while the original attempt or its claim
remains active. Expiry failure SHALL be conditional on the observed claim expiry
and attempt revision so a concurrent heartbeat makes recovery retry. Retry and
stale-dispatch handling SHALL preserve the same attempt fencing as foreground
dispatch.

#### Scenario: An interrupted attempt is recovered once
- **WHEN** an asynchronous attempt is interrupted before completion
- **THEN** recovery resumes or fails that attempt without starting a duplicate agent

#### Scenario: A stale dispatch cannot start work twice
- **WHEN** a delayed dispatch event arrives for an attempt already running or completed
- **THEN** the active claim prevents a second agent from starting

#### Scenario: An expired claim is reconciled before failure
- **WHEN** an accepted attempt's lease expires and its final transcript exists
- **THEN** recovery completes that transcript before considering a stale-claim failure

#### Scenario: A heartbeat wins the expiry race
- **WHEN** recovery has observed an expired claim but a heartbeat renews it before the failure transaction
- **THEN** the stale failure is refused and recovery retries with the renewed record
