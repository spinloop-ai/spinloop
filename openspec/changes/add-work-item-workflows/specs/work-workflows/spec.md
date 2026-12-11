# Spec Delta

## Purpose

Workflows for work items: a named, ordered sequence of steps — design,
implementation, review, and the like — that the factory runs one step at a
time, each step as its own agent invocation in the item's workspace, with
per-step state so a restart or a retry resumes where the work stopped
instead of failing the item.

## ADDED Requirements

### Requirement: Named workflows in factory.yaml

factory.yaml MAY carry a `workflows` section: a map of workflow name to an
ordered list of steps. Each step SHALL carry a `name` — unique within the
workflow, and safe as a file name — and its `instructions`, and MAY carry
`tags`. A section that does not parse, a step missing its name or
instructions, a duplicate or unsafe step name, or a malformed tag SHALL fail
the command before it works an item, naming the workflow and the fault.
Definitions are read at startup and held for the run.

#### Scenario: A workflow definition is read

- **WHEN** factory.yaml carries a `workflows` section naming a workflow of
  three ordered steps
- **THEN** the run holds that workflow, and an item naming it runs its three
  steps in the order the section declares

#### Scenario: A step with no instructions fails the command

- **WHEN** a workflow carries a step with a name and no instructions
- **THEN** the command fails before it works an item, naming the workflow
  and the step at fault

#### Scenario: A step named twice is refused

- **WHEN** a workflow names two steps with the same name
- **THEN** the command fails before it works an item, naming the workflow
  and the duplicated step name

#### Scenario: A step name that is not a file name is refused

- **WHEN** a workflow carries a step whose name holds a path separator
- **THEN** the command fails before it works an item, naming the workflow
  and the step name

#### Scenario: No workflows section changes nothing

- **WHEN** factory.yaml carries no `workflows` section
- **THEN** the run holds no workflow definitions, and items that name no
  workflow are worked exactly as they were

#### Scenario: A definition change takes effect on a restart

- **WHEN** factory.yaml's `workflows` section is edited while the run works
- **THEN** the run keeps the definitions it started with, until it is
  restarted

### Requirement: An item names a workflow

A work item MAY carry `workflow`, naming the workflow whose steps the factory
runs in its place, instead of `instructions`; an item SHALL carry exactly one
of the two. Before the run works an item, the command SHALL check every item
names a defined workflow: an item naming an undefined workflow fails the
command, naming the item and the name; one gained mid-run fails alone when it
is admitted.

#### Scenario: An item naming a defined workflow enters the backlog

- **WHEN** an items file lists an item with an id, a workflow the
  definitions define, and a working directory
- **THEN** the item enters the backlog, matching the way any item matches

#### Scenario: An item carrying both instructions and a workflow is refused

- **WHEN** an item carries `instructions` and `workflow` at once
- **THEN** the command fails, naming the item, and works no item

#### Scenario: An item carrying neither is refused

- **WHEN** an item carries neither `instructions` nor `workflow`
- **THEN** the command fails, naming the item, and works no item

#### Scenario: An unknown workflow fails the command before any work

- **WHEN** an item names a workflow the definitions do not define
- **THEN** the command fails before it works an item, naming the item and
  the name

#### Scenario: An unknown workflow added mid-run fails the item alone

- **WHEN** the items file gains an item naming an undefined workflow while
  the run works
- **THEN** the item is failed when it is admitted, naming the item and the
  name, and the other items still run

### Requirement: A workflow an item changes under a running record

While an item's record holds step progress, the record's steps are the
workflow the item works. Where the file changes the item to name a workflow
whose steps do not match the recorded steps — a different workflow, or one
that is not defined — or the definitions change across a restart, the item
SHALL be failed on the next admission, naming the change. The run works the
steps the record holds until the record is gone.

#### Scenario: A workflow change under progress fails the item

- **WHEN** an item with recorded step progress has its `workflow` field
  changed to name a different workflow
- **THEN** the item is failed on the next admission, naming the item and the
  change, and no further step of the old workflow runs

#### Scenario: A definition change under progress fails the item

- **WHEN** the factory restarts with definitions whose steps no longer match
  a recorded item's steps
- **THEN** the item is failed on the next admission, naming the item and the
  change, and the rest of the backlog goes on

### Requirement: Each step runs as its own agent invocation

An admitted workflow item SHALL run its steps in the order the definition
declares them, one at a time. Each step SHALL run as a one-shot agent of the
active harness, in the item's `workspace`, pointed at the gateway and the
model of the node it matched to, given that step's instructions as its
prompt. Each step is its own launch, with a session ID of its own where the
harness runs under a session. The steps are linked by their files alone: no
output is fed to another step's agent.

#### Scenario: The steps run in order, each as its own agent

- **WHEN** a workflow item with three steps is admitted
- **THEN** the first step's agent runs in the item's workspace with the
  first step's instructions, and where it ends successfully the second
  step's agent runs in the same workspace with the second step's
  instructions, and then the third

#### Scenario: A step's files are visible to the step after it

- **WHEN** a step's agent writes a file in the workspace
- **THEN** the next step's agent runs in a workspace that holds that file

#### Scenario: No output is fed into the next step's prompt

- **WHEN** a step's agent ends
- **THEN** the next step's agent is given its own instructions alone: no
  step's output is passed into any other step's prompt

#### Scenario: Each step carries a session of its own

- **WHEN** the active harness's form runs under a session, and a two-step
  item is worked
- **THEN** each step's launch carries a session ID of its own

#### Scenario: The last step ends the item

- **WHEN** the last step's agent ends successfully
- **THEN** the item is recorded done

### Requirement: A step matches the nodes it names

A step SHALL match a node only on its effective tags: the tags the step
declares, or — where it declares none — the tags the item carries. Each step
matches independently: a later step may run on a different node than the
step before it, and a step may wait while its predecessor stands done. A
step whose effective tags match no node SHALL wait, not fail: the fleet may
change, and a node may come up, or be tagged, later.

#### Scenario: A step's own tags place the step

- **WHEN** a step declares tags that only one node carries
- **THEN** that step matches only that node

#### Scenario: A step with no tags uses the item's

- **WHEN** a step declares no tags, and the item carries tags
- **THEN** the step matches the nodes the item's tags match

#### Scenario: Steps may run on different nodes

- **WHEN** the first step runs on one node, and the second step's effective
  tags match only a different node
- **THEN** the second step runs on the different node

#### Scenario: A step nothing matches waits

- **WHEN** a step's effective tags match no node
- **THEN** the item waits with that step pending, and is tried again as the
  fleet changes

### Requirement: An item's record carries its step progress

The record beside the items file SHALL carry, for a workflow item, which step
it is on and each step's state — pending, running, done or failed — with the
node it ran on and its times. The item's state stands over its steps: running
while any step is in progress or pending, done where the last stands done,
failed where a step has failed. The run's view SHALL carry the current step
and the steps' progress, so the API's list and the table show them.

#### Scenario: The record tracks the step in flight

- **WHEN** a workflow item's first step is running
- **THEN** its record says running, and shows the first step running and the
  steps after it pending

#### Scenario: Between steps the item shows its next step

- **WHEN** a step ends successfully and the next step has not been admitted
- **THEN** the record shows the item running with the next step pending, and
  the view carries that step as the item's current one

#### Scenario: A done item shows its steps done

- **WHEN** the last step ends successfully
- **THEN** the record says done, and every step stands done

#### Scenario: A plain item shows no step

- **WHEN** the work list carries an item that names no workflow
- **THEN** its view carries no step, and the steps' progress with it

### Requirement: An item counts against the limits only while a step runs

A workflow item SHALL count against the fleet's limits only while a step is
in flight: against the fleet's total, and against every tag its in-flight
step's effective tags carry. Between steps the item is not in flight and
counts against nothing. The next step of an item recorded running whose
steps are not all done, and that is not in flight, SHALL be admitted through
the same matching, limits and wake machinery as any backlog item, on an
admission pass that sees the step's end.

#### Scenario: An in-flight step counts against the limits

- **WHEN** a workflow item's step is running on a node tagged `gpu=a100`
- **THEN** the item counts against the fleet's total and against the
  `gpu=a100` limit

#### Scenario: Between steps the item holds no slot

- **WHEN** a step has ended and the next step has not been admitted
- **THEN** the item counts against no limit, and another item may be
  admitted in its place

#### Scenario: The next step competes like any item

- **WHEN** the next step's effective tags match a node and the limits have
  room
- **THEN** the pass admits it, and where the limits are full the step waits
  for a slot the way any backlog item waits

### Requirement: A failed step fails the item

Where a step's agent ends in error, the item SHALL be failed, naming the
step and the reason; no later step runs, and the item is not retried on its
own. The failure is noted in the item's kept log the way any failure is
noted.

#### Scenario: A failed step fails the item

- **WHEN** a step's agent ends in error
- **THEN** the item is recorded failed, naming the step and the reason, and
  the steps after it never run

#### Scenario: The rest of the backlog goes on

- **WHEN** a workflow item fails at a step
- **THEN** the other items still run

### Requirement: A retry resumes the failed step

A retried workflow item SHALL return to the backlog at its failed step: the
failed step is pending again, the steps before it stand done, and the item's
next admission runs the failed step. The completed steps are not run twice.

#### Scenario: Retry resumes at the failed step

- **WHEN** an item fails at its second step of three and is retried
- **THEN** the item is back in the backlog with the first step standing
  done, and the next admission runs the second step

#### Scenario: The retried step's new output stands beside the attempt before it

- **WHEN** the failed step runs again
- **THEN** the item's kept log carries the new attempt's output after the
  run's notes that marked the failure and the retry, and the step's own log
  holds the new attempt's output

### Requirement: An interrupt or a restart resumes where the work stopped

On a clean interrupt, a workflow item's in-flight step SHALL go back to
pending, the steps before it stand done, and the item be back in the backlog.
A restart finding a workflow item recorded running SHALL resume it at its
first step not done — the interrupted step runs again — and SHALL NOT record
it failed; the recovery is noted in the item's kept log, naming the step. A
plain item's recovery is unchanged.

#### Scenario: A clean interrupt keeps the progress

- **WHEN** the operator interrupts a workflow item running its second step
  of three
- **THEN** the item is back in the backlog with the first step standing
  done, and the next start runs the second step

#### Scenario: A restart resumes a workflow item

- **WHEN** the factory starts again and its state records a workflow item
  running at a step
- **THEN** the item resumes at that step, and is not recorded failed

#### Scenario: The interrupted step runs again

- **WHEN** a restart resumes an item at the step it left running
- **THEN** that step runs again: the half-finished attempt is not treated
  as done

#### Scenario: A plain item still fails on restart

- **WHEN** the state records a plain item running
- **THEN** it is recorded failed, naming the interruption, and is not
  re-run

### Requirement: Each step's output is kept, and the item's log reads in step order

Each step's agent output SHALL be kept beside the items file: the step's own
log holds its latest attempt's output, live while the step runs. The item's
kept log — the one the work list API answers, `work logs` prints, follow
tails and the board shows — SHALL show the workflow's output in step order,
with the run's notes in the order they were made, and while a step runs, its
output as it arrives. A step's re-run stands beside the attempt before it.

#### Scenario: The item's log shows every step in order

- **WHEN** a two-step workflow item has run its first step and is running
  its second
- **THEN** the item's kept log carries the first step's output followed by
  the second's as it arrives, with the run's notes between them and within
  each

#### Scenario: A step's re-run stands beside the attempt before it

- **WHEN** a failed step is retried and runs again
- **THEN** the item's kept log carries the new attempt's output after the
  run's notes that marked the failure and the retry

#### Scenario: No output yet is empty, not a fault

- **WHEN** a workflow item has not run any step
- **THEN** the work list API answers its log as empty, not a fault
