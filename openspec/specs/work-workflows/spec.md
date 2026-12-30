# work-workflows Specification

## Purpose

Workflows for work items: a named, ordered sequence of steps — design,
implementation, review, and the like — that the factory runs one step at a
time, each step as its own agent invocation in the item's workspace, with
per-step state so a restart or a retry resumes where the work stopped
instead of failing the item.

## Requirements

### Requirement: Named workflows in workflows.yaml

Workflow definitions live in `workflows.yaml`: a map of workflow name to
an ordered list of steps, read at startup and held for the run. Each
step SHALL carry a `name` — unique within the workflow and safe as a file
name — and its `instructions`, and MAY carry `tags`. A file that does not
parse, a step missing its name or instructions, a duplicate or unsafe
step name, or a malformed tag SHALL fail the command before an item is
worked, naming the file, the workflow and the fault.

#### Scenario: A workflow definition is read

- **WHEN** workflows.yaml carries a workflow of three ordered steps
- **THEN** the run holds that workflow, and an item naming it runs its
  three steps in the order the file declares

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

- **WHEN** no workflows.yaml stands where the run looks and no
  `workflow.default` is configured
- **THEN** the run holds no workflow definitions, and items that name no
  workflow are worked exactly as they were

#### Scenario: A definition change takes effect on a restart

- **WHEN** workflows.yaml is edited while the run works
- **THEN** the run keeps the definitions it started with, until it is
  restarted

### Requirement: An item names a workflow

A work item MAY carry `workflow`, naming the workflow whose steps the factory
runs in its place. An item MAY carry `instructions` alongside it: they are
appended after the first step's own instructions, the item's brief setting
the context the whole sequence works in. Before the run works an item, the
command SHALL check every item names a defined workflow: an item naming an
undefined workflow fails the command, naming the item and the name; one
gained mid-run fails alone when it is admitted.

#### Scenario: An item naming a defined workflow enters the backlog

- **WHEN** an items file lists an item with an id, a workflow the
  definitions define, and a working directory
- **THEN** the item enters the backlog, paced the way any item is paced

#### Scenario: An item's instructions are appended to the first step

- **WHEN** an item carries `instructions` and `workflow` at once
- **THEN** the first step's agent is given the step's own instructions
  with the item's appended after, and every later step its own alone

#### Scenario: An item carrying neither without a default is refused

- **WHEN** an item carries neither `instructions` nor `workflow` and no
  `workflow.default` is configured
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
model the item names, given that step's instructions as its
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

### Requirement: A step is paced on its own tags

A step SHALL be paced on its effective tags: the tags the step declares, or
— where it declares none — the tags the item carries. Each step is paced
independently: the item counts, for its in-flight step, against the limits
carrying the step's effective tags, and against nothing between its steps.

#### Scenario: A step's own tags pace the step

- **WHEN** a step declares `gpu=a100` and the limit on it is full
- **THEN** that step waits on that limit, though the item's own tags carry
  no such bound

#### Scenario: A step with no tags uses the item's

- **WHEN** a step declares no tags, and the item carries tags
- **THEN** the step is paced under those tags' limits

#### Scenario: One step's tag does not pace the next

- **WHEN** the first step was paced on `gpu=a100` and the second step's
  effective tags carry no such tag, and the `gpu=a100` limit is full
- **THEN** the second step is admitted on the pass the limits allow,
  uncoupled from the first step's tag

### Requirement: An item's record carries its step progress

The record beside the items file SHALL carry, for a workflow item, which step
it is on and each step's state — pending, running, done or failed — with its
times. The item's state stands over its steps: running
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

- **WHEN** the work list carries a plain item with no workflow and no
  `workflow.default` configured
- **THEN** its view carries no step, and the steps' progress with it

### Requirement: An item counts against the limits only while a step runs

A workflow item SHALL count against the run's limits only while a step is
in flight: against the run's total, and against every tag its in-flight
step's effective tags carry. Between steps the item is not in flight and
counts against nothing. The next step of an item recorded running whose
steps are not all done, and that is not in flight, SHALL be admitted through
the same limits machinery as any backlog item, on an
admission pass that sees the step's end.

#### Scenario: An in-flight step counts against the limits

- **WHEN** a workflow item's step is in flight with effective tags carrying
  `gpu=a100`
- **THEN** the item counts against the run's total and against the
  `gpu=a100` limit

#### Scenario: Between steps the item holds no slot

- **WHEN** a step has ended and the next step has not been admitted
- **THEN** the item counts against no limit, and another item may be
  admitted in its place

#### Scenario: The next step competes like any item

- **WHEN** the limits have room for the next step's effective tags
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

### Requirement: The definitions file the run reads

The command SHALL read its workflow definitions from the file
`--workflows` names; otherwise it SHALL read `workflows.yaml` beside the
factory.yaml the run loaded — beside the items file where no factory.yaml
was read. Where neither stands, the run holds no definitions.

#### Scenario: --workflows names the definitions file

- **WHEN** the operator runs the factory with `--workflows` naming a file
  elsewhere
- **THEN** the run reads its definitions from that file, wherever the
  factory.yaml stands

#### Scenario: The default follows the factory.yaml

- **WHEN** `--factory-config` names a factory.yaml with a workflows.yaml
  beside it and the items file's directory holds another
- **THEN** the run reads the definitions beside factory.yaml, not the
  items file's neighbour

### Requirement: A stale workflows section in factory.yaml is refused

A factory.yaml that carries a `workflows` section SHALL be refused
before the run works an item, naming `workflows.yaml` as the fix — a
definition on disk is never silently ignored. Other keys factory.yaml
does not know keep being tolerated as they were.

#### Scenario: A factory.yaml carrying a workflows section is refused

- **WHEN** factory.yaml still carries a `workflows` section while the run
  starts
- **THEN** the command fails before it works an item, naming factory.yaml
  and pointing the section at workflows.yaml

### Requirement: Qualified repository workflow references

A work item's `workflow` field SHALL accept either a local name defined in `workflows.yaml` or a qualified repository/path workflow ID. A qualified ID SHALL be resolved through the workflow repository cache, fetching the repository when necessary; existing local names SHALL retain their current behaviour.

#### Scenario: Local name still resolves

- **WHEN** an item names a workflow defined in the run's `workflows.yaml`
- **THEN** the item runs that local definition exactly as before

#### Scenario: Short repository ID resolves

- **WHEN** an item names `spinloop-ai/spinloop-workflows/design-build-review`
- **THEN** the factory fetches or uses the cached definition at that repository path and runs its steps

#### Scenario: SSH repository ID resolves

- **WHEN** an item names `git@github.com:another-org/some-workflows/some-workflow`
- **THEN** the factory resolves the definition from that SSH repository and path

#### Scenario: Remote definition is unavailable

- **WHEN** a qualified workflow cannot be fetched or parsed
- **THEN** the factory fails naming the item, workflow ID, and the `spinloop workflow pull` command that can repair the cache

#### Scenario: Remote definition is held for the run

- **WHEN** a remote workflow is resolved and the repository changes while the factory is running
- **THEN** the running item keeps the definition it resolved unless the item is admitted again after a restart

### Requirement: A default workflow is applied at dispatch

`factory.yaml` MAY carry `workflow.default`, a local `workflows.yaml` name or qualified repository/path ID. At dispatch, it SHALL apply only to a copy of an item with no explicit `workflow`; an item's own workflow SHALL win. No default SHALL change existing behaviour. The authored items file, durable item row, and API view SHALL NOT acquire the default.

#### Scenario: Local default is inherited by an item with instructions

- **WHEN** `workflow.default` names a workflow defined in `workflows.yaml` and an item has instructions but no `workflow`
- **THEN** the dispatch runs that local workflow's steps while the authored item remains unchanged

#### Scenario: Qualified default is resolved through the repository cache

- **WHEN** `workflow.default` is a qualified repository/path ID and an item has no explicit `workflow`
- **THEN** the factory resolves the default through the workflow repository cache and runs its steps at dispatch

#### Scenario: Explicit item workflow wins

- **WHEN** an item names its own workflow and `workflow.default` names another
- **THEN** the item runs its own workflow and the default is not applied

#### Scenario: No default changes nothing

- **WHEN** `workflow.default` is absent or empty
- **THEN** items without an explicit workflow retain their existing plain-item behaviour and validation

#### Scenario: Default-only item is admitted when a default exists

- **WHEN** an item carries neither instructions nor a workflow and `workflow.default` names a defined workflow
- **THEN** the item enters the backlog and runs the default workflow at dispatch

#### Scenario: Default-only item is still refused without a default

- **WHEN** an item carries neither instructions nor a workflow and no default is configured
- **THEN** the existing error naming the item is preserved
