# Spec Delta

## ADDED Requirements

### Requirement: The run notes an item's state changes in its kept log

While working an item, every state change the orchestrator makes SHALL be
appended to the item's kept log as one line prefixed `spinloop: ` and
timestamped, interleaved with the agent's own output, never mistaken for it.
The noted changes SHALL include: the item launched, on its node; the item
failed to launch, with the cause; the item ended, done or failed with its
reason; the item aborted, retried, or put back in the backlog; and a
restart's recovery recording a left-running item failed.

#### Scenario: A launched item's log notes the launch

- **WHEN** an item is admitted and its agent launched
- **THEN** the item's log carries a `spinloop: ` line noting it runs on the
  node it matched to

#### Scenario: A finished item's log notes its end

- **WHEN** an item's agent ends successfully
- **THEN** the item's log carries a `spinloop: ` line noting it is done

#### Scenario: A failed item's log notes its failure and why

- **WHEN** an item's agent ends in error
- **THEN** the item's log carries a `spinloop: ` line noting it failed, with
  the reason

#### Scenario: A failed launch is noted

- **WHEN** an admitted item cannot be launched
- **THEN** the item's log carries a `spinloop: ` line noting the launch
  failed, with the cause

#### Scenario: An item back in the backlog is noted

- **WHEN** an item is aborted, retried, or put back in the backlog by a
  clean interrupt
- **THEN** the item's log carries a `spinloop: ` line noting it is back in
  the backlog

#### Scenario: A restart's recovery is noted

- **WHEN** a restarted run records an item it left running as failed
- **THEN** the item's log carries a `spinloop: ` line naming the interruption

#### Scenario: The prefix tells the run's lines from the agent's

- **WHEN** the orchestrator notes a state change in an item's log
- **THEN** the line begins with `spinloop: ` and a timestamp, telling it from
  the agent's own output in the same file

### Requirement: The notes' placement is best-effort and in step

Where the item's own directory copy of the log exists, the notes made while
the run works the item SHALL be appended to it too, so the two stay in step;
the restart's recovery note is appended to the canonical log beside the items
file, the one the work list API and `work logs` read. A note that cannot be
written SHALL NOT change the item's recorded outcome: it is logged to the
run's own log, and the run goes on.

#### Scenario: The item's own copy stays in step

- **WHEN** a note is appended and the item's own directory copy of the log
  exists
- **THEN** the copy carries the same line

#### Scenario: A note that cannot be written fails nothing

- **WHEN** appending a note fails
- **THEN** the item's recorded outcome is unchanged, and the run's own log
  carries the failure