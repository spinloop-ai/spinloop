# Spec Delta

## ADDED Requirements

### Requirement: Asynchronous attempts have durable identities

An asynchronous runtime dispatch SHALL record its item or workflow step, unique
attempt ID, runtime session, invocation state, claim/lease expiry, dispatch state
and timestamps in the shared state before admission is acknowledged. The record
SHALL be sufficient to recover the attempt after the factory or runtime process
ends. An active durable attempt SHALL fence every later admission for its item,
even if the item state row is missing or names another attempt.

#### Scenario: Admission is durable before acknowledgement
- **WHEN** the custom runtime accepts an item
- **THEN** the attempt identity and dispatch intent are committed before the factory acknowledges admission

#### Scenario: A cold start can read the attempt
- **WHEN** a factory restarts while an asynchronous attempt is active
- **THEN** it reads the durable attempt identity and recovers according to that record

#### Scenario: A missing item state cannot hide an active claim
- **WHEN** an active attempt row exists but its item state row is missing or names a newer attempt
- **THEN** admission refuses a second invocation and recovery surfaces the inconsistency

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

The runtime SHALL write a relative attempt log key beneath the configured log
prefix and include the exact S3 location in its final transcript. When both the
relative key and exact location are present, reads SHALL use the exact location;
a stale original object SHALL NOT win. Recovery SHALL be able to submit the
recorded result and location without invoking the agent again.

#### Scenario: The final object is read exactly
- **WHEN** an attempt record carries both an original log key and a final S3 location
- **THEN** the final object is returned and the original object is not substituted

### Requirement: Asynchronous recovery avoids duplicate execution

Recovery SHALL resume an interrupted attempt, recover a final transcript, or
mark an expired or never-invoked claim failed according to the durable record,
and SHALL NOT start a second agent while the original attempt or its claim
remains active. Retry and stale-dispatch handling SHALL preserve the same
attempt fencing as foreground dispatch.

#### Scenario: An interrupted attempt is recovered once
- **WHEN** an asynchronous attempt is interrupted before completion
- **THEN** recovery resumes or fails that attempt without starting a duplicate agent

#### Scenario: A stale dispatch cannot start work twice
- **WHEN** a delayed dispatch event arrives for an attempt already running or completed
- **THEN** the active claim prevents a second agent from starting

#### Scenario: An expired claim is reconciled before failure
- **WHEN** an accepted attempt's lease expires and its final transcript exists
- **THEN** recovery completes that transcript before considering a stale-claim failure
