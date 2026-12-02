# Spec Delta

## REMOVED Requirements

### Requirement: Status shows a start in progress

**Reason**: The lock was the only in-flight signal, and a start waiting between attempts held no lock, so a second client saw an idle node. The state now carries the lifecycle record's phase, retry time and seed id, so the requirement is restated as a start-and-stop rule.

### Requirement: A stop during a start ends the start

**Reason**: A start and a stop are now never in flight together — each refuses the other — with the abort as the escape hatch. The prompt "a stop during a start ends the start" is replaced by symmetric arbitration.

## ADDED Requirements

### Requirement: Status shows a lifecycle in progress

The state of an environment SHALL show that a start or stop is in progress while an unexpired start lock exists or a lifecycle record is fresh, whichever client began the action. While a start is in progress and the instance is absent, stopped or still pending, the reported state SHALL be `starting`; while a stop is in progress, the reported state SHALL be `stopping`. In every reply while a lifecycle action is in progress, including when the instance is already running and its model is still loading, the reply SHALL carry `start_in_progress: true` for a start (and `start_in_progress: false` otherwise), and SHALL carry the record's phase, its time written, its nominal retry time and its seed id when one is present. A lock or a record whose freshness has passed SHALL NOT count. A failure to read the lock or the record SHALL NOT fail the read of the environment's state: the failed side is treated as absent, and the reply is given as if that side showed no action.

#### Scenario: A second client sees a start another client began

- **WHEN** one client has started an environment that has no instance yet and a second client reads the environment's state
- **THEN** the state is `starting` and `start_in_progress` is true

#### Scenario: A loading model is still reported as a start

- **WHEN** the instance is running and its model is still loading under a start that holds the lock
- **THEN** the state is the instance's own (`running`), healthy is false, and `start_in_progress` is true

#### Scenario: No lifecycle action, no flag

- **WHEN** no start holds the lock and no lifecycle record is fresh
- **THEN** the state is the instance's own and `start_in_progress` is false

#### Scenario: An abandoned lock is not a lifecycle in progress

- **WHEN** the lock's expiry has passed and no record is fresh
- **THEN** the state read does not report a lifecycle in progress

#### Scenario: A capacity-waiting start is in progress

- **WHEN** a start found no capacity and is waiting to retry, and its record is fresh
- **THEN** the environment is reported as starting, `start_in_progress` is true, and the reply carries the phase and the nominal retry time

#### Scenario: An expired record is not a lifecycle in progress

- **WHEN** a start found no capacity and is waiting to retry, and its record has expired
- **THEN** the environment is not reported as starting between attempts

#### Scenario: An unreadable lock does not fail the read

- **WHEN** the lock cannot be read and no record is fresh
- **THEN** the state is still returned, without a lifecycle in progress

#### Scenario: An unreadable record does not fail the read

- **WHEN** the record cannot be read and no lock is held
- **THEN** the state is still returned, without a lifecycle in progress

#### Scenario: A stop is reported as stopping

- **WHEN** a stop is in flight — the stop Lambda is running — and the environment's state is read
- **THEN** the reported state is `stopping` and the reply carries the stop's phase

#### Scenario: A fresh record carries the seed id

- **WHEN** a start is waiting for the weights to seed and a client reads the environment's state
- **THEN** the reply carries the seed id the start recorded

### Requirement: A start records its state and continues via a scheduled one-shot

When a start returns a retryable reply — a capacity refusal, a seeding state, a stopped-under-start, a terminal state, a deadline, or the like — the control plane SHALL record the action (`start`), the reply's phase, the time the record was written, the nominal retry time, the seed id (when one is present) and the retention deadline the start was given (when one is present), so every client sees the environment as starting while the start waits to retry, not only the client that began it. The record SHALL be refreshed while the start works, and SHALL expire shortly after the wait it named. The record is the one durable carrier a scheduled retry reads back, so the retention deadline rides it: the scheduled invocation re-applies it to the instance it wakes, which is what keeps a `--keep` alive across the retry the trigger alone started. When the start finishes, or fails without a retryable reply, the record SHALL be cleared, so a finished start is never reported as in progress. On every retryable reply, the control plane SHALL schedule a one-shot re-invocation of the start Lambda at the reply's retry time, so the start continues after the client that began it is gone; a scheduled invocation re-checks the record first and is a no-op when the record is absent, stale or names a stop. The retry schedule SHALL NOT match the user-defined schedule prefix, so the schedule reconciler leaves it alone, and SHALL be deleted when the start completes or is aborted.

#### Scenario: A capacity-waiting start is visible to every client

- **WHEN** one client has started an environment, the launch was refused for want of capacity, and the client is waiting to retry, and a second client reads the environment's state
- **THEN** the state is `starting` and `start_in_progress` is true

#### Scenario: A retry is scheduled at the reply's retry time

- **WHEN** a start returns a retryable reply naming a retry time of two minutes
- **THEN** the start Lambda is re-invoked at that time

#### Scenario: A scheduled retry re-checks the record

- **WHEN** a scheduled retry fires and the record is absent, stale or names a stop
- **THEN** the retry is a no-op: nothing is launched and nothing is replied

#### Scenario: The record is cleared when the start finishes

- **WHEN** a start succeeds
- **THEN** the record is cleared and the environment is not reported as starting

#### Scenario: The record is cleared when the start fails without retry

- **WHEN** a start fails without a retryable reply
- **THEN** the record is cleared and the environment is not reported as starting

#### Scenario: The record expires

- **WHEN** a start records a state and then dies before its next attempt
- **THEN** the environment is not reported as starting once the record's freshness has passed

### Requirement: A start can be aborted from any client

A client SHALL be able to abort a start in progress from any session, on any machine, by asking the start Lambda to abort the environment's start. An abort SHALL delete the record and the pending retry schedule, and SHALL NOT stop the instance: a launching instance is left running and the idle sweep stops it later. A running start SHALL see the record gone on its next poll iteration and end promptly with a reply naming the abort. A start that is not in progress — the record absent, stale or naming a stop — is not aborted: the abort answers `200` with an `ignored` state and drives nothing. The abort is the escape hatch for a start that cannot finish on its own, and it is not a stop: the operator who wants the instance down SHALL stop it.

#### Scenario: An abort cancels a waiting start

- **WHEN** a client aborts an environment whose start is waiting to retry
- **THEN** the record is cleared, the pending retry schedule is deleted, and the environment is no longer reported as starting

#### Scenario: An abort cancels a running start

- **WHEN** a client aborts an environment whose start is in flight — the wake polling a boot
- **THEN** the wake ends promptly, the lock is released, and the reply names the abort

#### Scenario: An abort leaves a launched instance running

- **WHEN** a client aborts an environment whose start launched an instance
- **THEN** the instance is left running: the abort is not a stop

#### Scenario: An abort with nothing to abort is ignored

- **WHEN** a client aborts an environment whose record is absent, stale or names a stop
- **THEN** the abort answers `200` with an `ignored` state and drives nothing

### Requirement: A start and a stop are never in flight together

The control plane SHALL refuse a start while a stop is in flight, and refuse a stop while a start is in flight: a start trigger whose record names a stop, or a stop whose record names a start, SHALL be refused with a retryable reply naming the action in flight. The stop Lambda SHALL record the action (`stop`), the phase and the nominal wait at the start of the stop and clear the record when the stop returns. A stop that lands anyway — the idle sweep, a race, a scheduled stop — SHALL still end a start promptly: the polling loops SHALL see the instance in a gone state and end the start with a retryable reply naming the state, releasing the lock. A stop and a start in flight together are never the normal path; the abort is the operator's escape hatch.

#### Scenario: A start is refused while a stop is in flight

- **WHEN** a stop is in flight — the stop Lambda is running — and a start trigger arrives
- **THEN** the start is refused, the reply names the stop, and nothing is launched

#### Scenario: A stop is refused while a start is in flight

- **WHEN** a start is in flight — a start's record is fresh — and a stop arrives
- **THEN** the stop is refused, the reply names the start, and nothing is stopped

#### Scenario: A stop that lands anyway ends the start

- **WHEN** a start is running and the instance is stopped by a pause, a scheduled stop or the idle sweep
- **THEN** the start ends promptly with a retryable reply naming the state it saw, and the lock is released

#### Scenario: A stop records its state and clears it on return

- **WHEN** a stop is in flight
- **THEN** the environment is reported as `stopping`, and the record is cleared when the stop returns

#### Scenario: The lock is never held by a stop

- **WHEN** a stop is in flight
- **THEN** the stop takes no wake lock and does not block a start that does not exist yet
