# Spec Delta

## MODIFIED Requirements

### Requirement: Work items

A work items file SHALL declare a list of items. Each item SHALL carry a
unique `id`, the instructions its agent is given — or the name of a workflow
whose steps the factory runs in their place — and the directory the agent
works in; an item SHALL carry exactly one of the two. An item MAY carry tags
— `key=value` pairs, the way node tags are named — describing the nodes it
can run on, and a numeric priority, higher first. A duplicate id SHALL be an
error naming the collision.

#### Scenario: A minimal item

- **WHEN** an items file lists an item with an id, instructions, and a
  working directory and nothing else
- **THEN** the item enters the backlog, matching any node, at the lowest
  priority

#### Scenario: An item naming a workflow

- **WHEN** an items file lists an item with an id, a `workflow` naming a
  defined workflow, and a working directory, and no instructions
- **THEN** the item enters the backlog, and the factory runs its steps the
  way the work-workflows capability requires

#### Scenario: Duplicate ids are rejected

- **WHEN** an items file lists two items with the same id
- **THEN** the command fails, naming the duplicated id, and works no item

#### Scenario: Priority defaults to file order among equals

- **WHEN** two items carry no priority
- **THEN** the one earlier in the file runs first

### Requirement: An item whose instructions or working directory

An item carrying neither `instructions` nor `workflow`, one carrying both at
once, or one whose working directory is missing SHALL be an error naming the
item. An item that names no tags SHALL match any node. A file the factory
cannot parse SHALL stop the command naming the file, working no item.

#### Scenario: A new item in the file enters the backlog

- **WHEN** the items file gains an item the factory has not seen, while it
  runs
- **THEN** the item enters the backlog and is eligible for admission on the
  next pass

#### Scenario: An item carrying both is refused

- **WHEN** an item carries `instructions` and `workflow` at once
- **THEN** the command fails, naming the item, and works no item

### Requirement: Matching an item to a node

An item SHALL match a node only where every tag the item carries is a tag
the node carries. Where an item names a workflow, it matches — for the step
it is to run — on that step's effective tags: the tags the step declares, or
the item's where it declares none. Among matching nodes, a node that is
running and whose engine has answered SHALL be preferred over a node that
would have to be started, and matching nodes SHALL be ranked the way the
fleet file's preference ranks them.

#### Scenario: An item takes a node carrying all its tags

- **WHEN** an item carries two tags and two nodes each carry one of them,
  while a third node carries both
- **THEN** the item matches only the third node

#### Scenario: A running node is offered before a stopped one

- **WHEN** an item matches one running node and one stopped node, and the
  fleet wakes
- **THEN** the running node is offered first

#### Scenario: A step's own tags match its step

- **WHEN** a workflow item's step declares tags that one node carries and
  the item's own tags do not name
- **THEN** the step matches only that node, for that step

### Requirement: Admitting items under the limits

The factory SHALL admit an item to run only while every limit the item
counts against has room: the fleet's total, where declared, and each per-tag
limit, against the items in flight carrying the tag. A workflow item counts
against the total and the effective tags of its in-flight step only, while
that step runs; between steps it counts against nothing, and its next step
is admitted through the same machinery. Where no limits are declared, the
factory admits as many items as nodes will take.

#### Scenario: The total bounds the in-flight

- **WHEN** the fleet's total is three and three items are in flight
- **THEN** no further item is admitted, whatever its tags

#### Scenario: A tag limit bounds its own items

- **WHEN** the limit on `gpu=a100` is two and two in-flight items carry it
- **THEN** a third item carrying it waits, while an item carrying no such
  tag may still be admitted

#### Scenario: A workflow item counts only while its step runs

- **WHEN** a workflow item's step has ended and its next step has not been
  admitted
- **THEN** the item counts against no limit, and another item may be
  admitted in its place

### Requirement: Running an item

An admitted item SHALL run as a one-shot agent: the active harness, in its
non-interactive single-task form, given the instructions of the work it is
to do — the item's, or where it names a workflow the step it is to run's —
working in a `workspace` subdirectory of the item's own directory, with its
inference pointed at the gateway and the matched node's model. A workflow
item SHALL run one step at a time. The agent's output SHALL be kept beside
the items file, per item or per step.

#### Scenario: An admitted item runs against the gateway

- **WHEN** the factory admits an item matched to a node
- **THEN** its agent runs in a `workspace` subdirectory of the item's
  directory, one-shot, with its inference pointed at the gateway and the
  node's model

#### Scenario: A missing directory fails the item alone

- **WHEN** an admitted item's directory does not exist
- **THEN** the item is failed, naming it, and other items still run

#### Scenario: A workflow item's step runs against the gateway

- **WHEN** the factory admits a workflow item's step matched to a node
- **THEN** the step's agent runs in the item's `workspace` subdirectory,
  one-shot, with its inference pointed at the gateway and the node's model

### Requirement: Item lifecycle and state

Each item SHALL move from the backlog to running to a finished end: done,
where its work ended successfully — for a workflow item, where its last step
did — or failed, where a step did not, or where it could not be launched.
The factory SHALL keep this state beside the items file, so that on starting
it sees which items are done and which are failed, and treats an item it
last left running as failed, not re-run. A workflow item is the exception: a
restart resumes it at its first step not done.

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

### Requirement: An item that fails SHALL NOT be

An item that fails SHALL NOT be retried on its own: it stays failed until
the operator acts. On a clean interrupt, the factory SHALL stop the agents it
launched and put their items back in the backlog, so no work is lost and none
runs twice. Where an item names a workflow, its completed steps stand
recorded: the item returns to the backlog at its first step not done, and no
completed step runs twice, as the work-workflows capability requires.

#### Scenario: A clean interrupt loses no work

- **WHEN** the operator interrupts a running factory
- **THEN** its agents are stopped, their items return to the backlog, and
  the next start picks them up again

#### Scenario: An interrupted workflow item keeps its completed steps

- **WHEN** the operator interrupts a workflow item running a step after its
  first
- **THEN** the item returns to the backlog with its completed steps standing
  done, and the next start runs the step it was on

### Requirement: An abort marker stops a running item

Where a marker for an item stands beside the items file, asking the run to
abort it, the run SHALL take it up on its pass: the item's agent stopped the
way a clean interrupt stops it — the polite signal, the grace, then the hard
end — the item's record removed from the state, and the marker taken up, so
the item is back in the backlog. A workflow item's step progress stands: its
in-flight step is back to pending. The run SHALL NOT admit the item again on
the pass that took the marker up.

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

### Requirement: Retrying a failed item through the work list API

The work list API SHALL serve `POST /v1/items/{id}/retry`, which puts a
failed item back in the backlog: the item's record is removed from the run's
view and the state, so the item is backlog, and the run's loop admits it on
a later pass the way it admits any backlog item. Where the item names a
workflow, its record is not removed: the failed step is back to pending, the
steps before it stand done, and the item is back in the backlog at the failed
step, as the work-workflows capability requires.

#### Scenario: A failed item returns to the backlog

- **WHEN** a request retries an item the run records failed
- **THEN** the item shows backlog to a request that reads the list, and the
  loop's next pass may admit it

#### Scenario: An item that has not failed is refused

- **WHEN** a request retries an item that is running, done, or backlog
- **THEN** the API answers a conflict naming the item and its state, and the
  run's view is unchanged

#### Scenario: A retried workflow item resumes its failed step

- **WHEN** a request retries a workflow item the run records failed at a
  step after its first
- **THEN** the item shows backlog to a request that reads the list, its
  completed steps stand done, and the next admission runs the failed step

### Requirement: The run notes an item's state changes in its kept log

While working an item, every state change the factory makes SHALL be
appended to the item's kept log as one line prefixed `spinloop: ` and
timestamped, interleaved with the agent's own output. The noted changes
SHALL include: the item launched, on its node; failed to launch, with the
cause; the item ended, done or failed with its reason; the item aborted,
retried, or put back in the backlog; a restart's recovery; and, where the
item names a workflow, the step each launch and end belongs to.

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

- **WHEN** the factory notes a state change in an item's log
- **THEN** the line begins with `spinloop: ` and a timestamp, telling it from
  the agent's own output in the same file

#### Scenario: A workflow item's launch is noted with its step

- **WHEN** a workflow item's step is admitted and its agent launched
- **THEN** the item's log carries a `spinloop: ` line naming the step, and
  the node it runs on

#### Scenario: A workflow item's step end is noted with the step

- **WHEN** a workflow item's step's agent ends
- **THEN** the item's log carries a `spinloop: ` line naming the step, and
  whether it is done or failed, with the reason where it failed

### Requirement: The notes' placement is best-effort and in step

Where the item's own directory copy of the log exists, the notes made while
the run works the item SHALL be appended to it too, so the two stay in step;
the restart's recovery note is appended to the canonical log beside the items
file, best-effort, before the run's own log exists. A note that cannot be
written SHALL NOT change the item's recorded outcome or stop the run: where
the run is logging, the failure is carried in the run's own log.

#### Scenario: The item's own copy stays in step

- **WHEN** a note is appended and the item's own directory copy of the log
  exists
- **THEN** the copy carries the same line

#### Scenario: A note that cannot be written fails nothing

- **WHEN** appending a note fails
- **THEN** the item's recorded outcome is unchanged, and the run's own log
  carries the failure where the run is logging

## ADDED Requirements

### Requirement: An added item carries its instructions

The work list API's add path SHALL carry plain items: an item added through
the API carries its instructions. A request naming a workflow SHALL be
refused as a bad request, naming that an item naming a workflow enters
through the items file.

#### Scenario: A request naming a workflow is refused

- **WHEN** a request posts an item that names a workflow
- **THEN** the API refuses it as a bad request, naming that workflow items
  enter through the items file, and no item is added

#### Scenario: A plain item is added as before

- **WHEN** a request posts an item carrying its instructions
- **THEN** the item is added the way the add path has always added it
