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
file, the one the work list API and `work logs` read, best-effort, before the
run's own log exists. A note that cannot be written SHALL NOT change the
item's recorded outcome or stop the run: where the run is logging, the
failure is carried in the run's own log.

#### Scenario: The item's own copy stays in step

- **WHEN** a note is appended and the item's own directory copy of the log
  exists
- **THEN** the copy carries the same line

#### Scenario: A note that cannot be written fails nothing

- **WHEN** appending a note fails
- **THEN** the item's recorded outcome is unchanged, and the run's own log
  carries the failure where the run is logging

### Requirement: A dispatch under a session carries its session ID

Where the active harness's one-shot form runs under a session, the run SHALL
mint a session ID for the launch and dispatch under it — one per launch, so
a retry runs as a new session — and the launch's note SHALL carry it. A
dispatch to such a harness SHALL NOT run without its session ID. opencode's
form runs `--session <id>`, creating the session if it does not exist;
strands' runs `--session-id <id>`, a fresh ID starting a fresh session. The
agentcore backend mints one per invocation, in the shape the service gives.

#### Scenario: An opencode launch runs under its session

- **WHEN** the active harness is opencode and an item is dispatched
- **THEN** the launch carries the session ID the run minted, and the
  launch's note carries that ID

#### Scenario: A strands launch runs under its session

- **WHEN** the active harness is strands and an item is dispatched
- **THEN** the launch carries the session ID the run minted as its
  `--session-id`, and the launch's note carries that ID

#### Scenario: A retry runs as a new session

- **WHEN** an item launched once has ended and is launched again
- **THEN** the second launch carries a session ID of its own

#### Scenario: A harness that takes no session dispatches as before

- **WHEN** the active harness's one-shot form takes no session
- **THEN** the launch carries no session ID, and the launch's note names
  none

#### Scenario: A session that cannot be minted fails the launch

- **WHEN** minting the session ID for a launch under a session fails
- **THEN** the item is failed, naming the item and the cause, and no agent
  is launched