## MODIFIED Requirements

### Requirement: The factory command

`spinloop factory` SHALL run as a long-running foreground process, the
way `spinloop gateway` and `spinloop serve` do: its lifecycle is the
process's, and it is a top-level command beside them. It SHALL take the
address of a fleet's gateway and the path of its work items file, and
open the workload the `workload:` section of `factory.yaml` names last
among its startup questions: a backlog another factory holds, or a table
that does not answer, fails the command naming the fix, creating
nothing.

#### Scenario: A gateway and an items file drive the command

- **WHEN** the operator runs the command naming a reachable gateway and an
  items file, with the gateway's token in the environment
- **THEN** it checks the gateway answers and works the items file's backlog

#### Scenario: A fleet file names the gateway

- **WHEN** the operator runs the command naming no gateway, and the fleet
  file — the one the fleet flag or `SPINLOOP_FLEET` names, or the file in the
  working directory — names a gateway in its section
- **THEN** the command works against that gateway, authenticating under the
  section's token variable where the token flag was not given, the token's
  value read from the environment first, then the `.env` beside the file

#### Scenario: An unreachable shared backlog fails startup

- **WHEN** the section names a DynamoDB backlog whose table the identity
  cannot reach
- **THEN** the command fails naming the table and the fix before it works
  an item, having created nothing

### Requirement: Work items

The backlog a run works SHALL declare a list of items — by default in
a work items file, or in a shared workload's rows — under one grammar
wherever it stands. Each item SHALL carry a unique `id`, instructions or
a `workflow`, a directory, and a `model`; it MAY carry tags and a
numeric priority, higher first, defaulting to last among equals by
backlog order. A duplicate id SHALL be an error naming the collision.

#### Scenario: A minimal item

- **WHEN** the backlog lists an item with an id, instructions, a
  working directory, a model, and nothing else
- **THEN** the item enters the backlog at the lowest priority, counting
  only against the total limit

#### Scenario: An item naming a workflow

- **WHEN** the backlog lists an item with an id, a `workflow` naming a
  defined workflow, a working directory, a model, and no instructions
- **THEN** the item enters the backlog, and the factory runs its steps the
  way the work-workflows capability requires

#### Scenario: An item's model is what it runs against

- **WHEN** the run admits an item naming a model
- **THEN** its agent's requests to the gateway name that model, and the
  gateway routes them to whichever node serves it

#### Scenario: Duplicate ids are rejected

- **WHEN** a backlog lists two items with the same id
- **THEN** the command fails, naming the duplicated id, and works no
  item

#### Scenario: Priority defaults to file order among equals

- **WHEN** two items carry no priority
- **THEN** the one earlier in the backlog runs first

### Requirement: Running an item

An admitted item SHALL run as a one-shot agent: the active harness, in
its non-interactive single-task form, given the item's or the step's
instructions, working in a `workspace` subdirectory of the item's
directory, inference pointed at the gateway and the item's model. A
workflow item SHALL run one step at a time. Output SHALL be kept where
the workload keeps logs, per item or per step. Where a launch names a
session, the record saved with the launch SHALL carry it.

#### Scenario: An admitted item runs against the gateway

- **WHEN** the factory admits an item
- **THEN** its agent runs in a `workspace` subdirectory of the item's
  directory, one-shot, with its inference pointed at the gateway and the
  item's model

#### Scenario: A missing directory fails the item alone

- **WHEN** an admitted item's directory does not exist
- **THEN** the item is failed, naming it, and other items still run

#### Scenario: A workflow item's step runs against the gateway

- **WHEN** the factory admits a workflow item's step
- **THEN** the step's agent runs in the item's `workspace` subdirectory,
  one-shot, with its inference pointed at the gateway and the item's model

#### Scenario: The session is durable before the next thing that can fail

- **WHEN** an agentcore launch returns a session id
- **THEN** the item's record is saved naming that session before the run
  does anything else that can die

### Requirement: Item lifecycle and state

Each item SHALL move from the backlog to running to a finished end:
done, or failed. The factory SHALL keep this state in its workload's
store, so on starting it sees which items are done or failed and treats
an item left running as failed — not re-run — save that a workflow item
resumes at its first step not done. The recovery SHALL be one wherever
the state stands, naming any session an interrupted item's agent may
still be working.

#### Scenario: An item's ends are recorded

- **WHEN** an item's agent ends successfully, and another's ends in error
- **THEN** the first is recorded done and the second failed, and both stay
  recorded across a factory restart

#### Scenario: A restart does not re-run an item

- **WHEN** the factory starts again and its state says an item naming no
  workflow was running when it last stopped
- **THEN** that item is recorded failed, naming the interruption, and is
  not re-run

#### Scenario: A restart resumes a workflow item

- **WHEN** the factory starts again and its state says an item naming a
  workflow was running when it last stopped
- **THEN** the item resumes at its first step not done, and is not recorded
  failed

#### Scenario: The recovery names a session left working

- **WHEN** a restart recovers a plain item whose record names the session
  it launched under
- **THEN** the failure it records names the interruption and that session,
  so the operator knows where an agent may still be working

### Requirement: An abort marker stops a running item

Where an ask stands on the workload for an item — a marker beside the
items file, or a row of the shared backlog — the run SHALL take it up on
its pass: the item's agent stopped the way a clean interrupt stops it,
the record removed from the state, and the ask consumed, so the item is
back in the backlog. A workflow item's step progress stands: its
in-flight step is back to pending. The run SHALL NOT admit the item
again on the pass that took the ask up.

#### Scenario: A marker stops the item

- **WHEN** a marker for a running item stands beside the file, and the run's
  pass comes
- **THEN** the item's agent is stopped, its record is gone from the state,
  and the marker is taken up

#### Scenario: The pass that aborts does not re-admit

- **WHEN** the run takes up a marker for an item on a pass
- **THEN** the item is not admitted on that pass, and is eligible on the
  next

#### Scenario: An aborted workflow item keeps its completed steps

- **WHEN** a marker stops a workflow item running a step after its first
- **THEN** the item is back in the backlog with its completed steps standing
  done, and the marker's item is eligible again at the step it was on

#### Scenario: A shared backlog carries the ask across machines

- **WHEN** the ask was asked from a machine that runs no factory
- **THEN** the run that holds the lease takes it up on its pass as though
  the marker had been written beside its own files

### Requirement: The run notes an item's state changes in its kept log

While working an item, every state change the factory makes SHALL be
appended to the item's kept log as a timestamped `spinloop: ` line,
interleaved with the agent's own output. The noted changes SHALL
include: launched, with the model; failed to launch, with the cause;
ended, with its reason; aborted, retried, or back in the backlog; a
restart's recovery; and a workflow step's launch and end. The note SHALL
go through the store, so a mirrored log carries it.

#### Scenario: A launched item's log notes the launch

- **WHEN** an item is admitted and its agent launched
- **THEN** the item's log carries a `spinloop: ` line noting it runs
  against the model it names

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

- **WHEN** the factory notes a state change in an item's log
- **THEN** the line begins with `spinloop: ` and a timestamp, telling it from
  the agent's own output in the same file

#### Scenario: A workflow item's launch is noted with its step

- **WHEN** a workflow item's step is admitted and its agent launched
- **THEN** the item's log carries a `spinloop: ` line naming the step, and
  the model it runs against

#### Scenario: A workflow item's step end is noted with the step

- **WHEN** a workflow item's step's agent ends
- **THEN** the item's log carries a `spinloop: ` line naming the step, and
  whether it is done or failed, with the reason where it failed

#### Scenario: A mirrored log carries the notes too

- **WHEN** a shared run notes a change and the state is saved
- **THEN** the log's durable mirror carries the note, after the agent's
  words and not over them
