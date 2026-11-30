# Spec Delta

## MODIFIED Requirements

### Requirement: Status shows a start in progress

The state of an environment SHALL show that a start is in progress while an unexpired start lock exists or a start's record is fresh, whichever client began the start. While a start is in progress and the instance is absent, stopped or still pending, the reported state SHALL be `starting`. In every reply while a start is in progress, including when the instance is already running and its model is still loading, the reply SHALL carry `start_in_progress: true`; it SHALL carry `start_in_progress: false` otherwise. A lock that has expired SHALL NOT count, and neither SHALL a record whose freshness has passed. A failure to read the lock or the record SHALL NOT fail the read of the environment's state: the failed side is treated as absent, and the reply is given as if that side showed no start.

A start waiting for GPU capacity, or for any other retry, holds no lock between attempts, and SHALL be shown as in progress through its record.

#### Scenario: A second client sees a start another client began

- **WHEN** one client has started an environment that has no instance yet and a second client reads the environment's state
- **THEN** the state is `starting` and `start_in_progress` is true

#### Scenario: A loading model is still reported as a start

- **WHEN** the instance is running and its model is still loading under a start that holds the lock
- **THEN** the state is the instance's own (`running`), healthy is false, and `start_in_progress` is true

#### Scenario: No start, no flag

- **WHEN** no start holds the lock and no start's record is fresh
- **THEN** the state is the instance's own and `start_in_progress` is false

#### Scenario: An abandoned lock is not a start in progress

- **WHEN** the lock's expiry has passed and no record is fresh
- **THEN** the state read does not report a start in progress

#### Scenario: A start waiting for capacity is not in progress

- **WHEN** a start found no capacity and is waiting to retry, and its record has expired
- **THEN** the environment is not reported as starting between attempts

#### Scenario: An unreadable lock does not fail the read

- **WHEN** the lock cannot be read and no record is fresh
- **THEN** the state is still returned, without a start in progress

#### Scenario: A start waiting for capacity is in progress

- **WHEN** a start found no capacity and is waiting to retry, and its record is fresh
- **THEN** the environment is reported as starting and `start_in_progress` is true

#### Scenario: An unreadable record does not fail the read

- **WHEN** the record cannot be read and no lock is held
- **THEN** the state is still returned, without a start in progress

## ADDED Requirements

### Requirement: A start records its state between attempts

When a start returns a retryable reply — a capacity refusal, a seeding state, a stopped-under-start, a terminal state or the deadline — the control plane SHALL record that a start is in progress, so every client sees the environment as starting while the start waits to retry, not only the client that began it. The record SHALL expire on its own shortly after the reply's own retry time, so a start that dies before its reply is not reported as in progress for longer than the wait it named. When the start finishes, or fails without a retryable reply, the record SHALL be cleared, so a finished start is never reported as in progress.

#### Scenario: A capacity-waiting start is visible to every client

- **WHEN** one client has started an environment, the launch was refused for want of capacity, and the client is waiting to retry, and a second client reads the environment's state
- **THEN** the state is `starting` and `start_in_progress` is true

#### Scenario: The record expires

- **WHEN** a start records a state and then dies before its next attempt
- **THEN** the environment is not reported as starting once the record's freshness has passed

#### Scenario: The record is cleared when the start finishes

- **WHEN** a start succeeds
- **THEN** the record is cleared and the environment is not reported as starting

#### Scenario: The record is cleared when the start fails without retry

- **WHEN** a start fails without a retryable reply (for example a boot that died, or a launch whose failure is not retryable)
- **THEN** the record is cleared and the environment is not reported as starting
