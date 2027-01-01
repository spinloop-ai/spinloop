# Spec Delta

## MODIFIED Requirements

### Requirement: Work items

The backlog a run works SHALL declare a list of items — by default in
a work items file, or in a shared state's rows — under one grammar
wherever it stands. Each item SHALL carry a unique `id`, `prompt` or
a `workflow`, a directory, and a `model`; it MAY carry tags and a
numeric priority, higher first, defaulting to last among equals by
backlog order. A duplicate id SHALL be an error naming the collision.
The old item-level `instructions` field SHALL NOT be accepted as an alias
for `prompt`.

#### Scenario: A minimal item

- **WHEN** the backlog lists an item with an id, a prompt, a
  working directory, a model, and nothing else
- **THEN** the item enters the backlog at the lowest priority, counting
  only against the total limit

#### Scenario: An item naming a workflow

- **WHEN** the backlog lists an item with an id, a `workflow` naming a
  defined workflow, a working directory, a model, and no prompt
- **THEN** the item enters the backlog, and the factory runs its steps the
  way the work-workflows capability requires

#### Scenario: The old item field is refused

- **WHEN** the backlog lists an item carrying `instructions` instead of `prompt`
- **THEN** the command fails naming the item and the old field, and works no item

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

### Requirement: An item whose instructions or working directory

An item carrying neither `prompt` nor `workflow`, or with no working
directory, SHALL be an error naming the item. A missing model SHALL be
resolved by the run or refused naming both sources. Untagged items count
only against the total. An unparseable file SHALL stop the command naming
the file. An item brief SHALL reach the first subsequent agent step and SHALL
be refused where no such step exists. The old `instructions` field SHALL NOT
satisfy the prompt requirement.

#### Scenario: An item with no model is refused

- **WHEN** an items file lists an item with an id, a prompt, and a
  working directory and no model, and the run's factory.yaml sets no
  default
- **THEN** the command fails, naming the item, its item field, and
  factory.yaml, and works no item

#### Scenario: A new item in the file enters the backlog

- **WHEN** the items file gains an item the factory has not seen, while
  it runs
- **THEN** the item enters the backlog and is eligible for admission on
  the next pass

#### Scenario: An item carrying both runs with its brief on the first step

- **WHEN** an item carries `prompt` and `workflow` at once
- **THEN** the item runs the workflow: the first step's agent is given
  the step's own prompt with the item's appended, and every later
  agent step is given its own alone

#### Scenario: An item brief skips a leading shell step

- **WHEN** an item carries `prompt` and its workflow starts with `run`
- **THEN** the shell step runs unchanged and the next agent receives the
  item's prompt appended to its own

#### Scenario: The old field does not satisfy validation

- **WHEN** an item carries `instructions` and no `prompt` or `workflow`
- **THEN** the command fails naming the item and the old field

### Requirement: Running an item

Plain items and agent workflow steps SHALL run one-shot through the active
harness with the item's or step's `prompt`, in the item's `workspace`, with
gateway and model inference. A step with `run` SHALL execute its multiline
shell command in that same workspace and dispatch environment without a
harness. Workflow steps SHALL run one at a time; output SHALL be kept per item
or step, and session IDs SHALL be recorded where launches name them.

#### Scenario: An admitted item runs against the gateway

- **WHEN** the factory admits an item
- **THEN** its agent runs in a `workspace` subdirectory of the item's
  directory, one-shot, with its inference pointed at the gateway and the
  item's model

#### Scenario: A missing directory fails the item alone

- **WHEN** an admitted item's directory does not exist
- **THEN** the item is failed, naming it, and other items still run

#### Scenario: A workflow item's step runs against the gateway

- **WHEN** the factory admits a workflow item's agent step
- **THEN** the step's agent runs in the item's `workspace` subdirectory,
  one-shot, with its inference pointed at the gateway and the item's model

#### Scenario: A workflow item's shell step runs in the same environment

- **WHEN** the factory admits a workflow step carrying `run`
- **THEN** the shell command runs in the item's workspace through the selected
  dispatch backend, and its output is kept with the step

#### Scenario: The session is durable before the next thing that can fail

- **WHEN** an agentcore launch returns a session id
- **THEN** the item's record is saved naming that session before the run
  does anything else that can die

### Requirement: An added item carries its instructions

The work list API's add path SHALL carry plain items: an item added through
the API carries its `prompt`. A request naming a workflow SHALL be
refused as a bad request, naming that an item naming a workflow enters
through the items file. The old JSON `instructions` field SHALL NOT be accepted
as an alias for `prompt`.

#### Scenario: A request naming a workflow is refused

- **WHEN** a request posts an item that names a workflow
- **THEN** the API refuses it as a bad request, naming that workflow items
  enter through the items file, and no item is added

#### Scenario: A plain item is added as before

- **WHEN** a request posts an item carrying its prompt
- **THEN** the item is added the way the add path has always added it

#### Scenario: The old JSON field is refused

- **WHEN** a request posts a plain item carrying `instructions` instead of `prompt`
- **THEN** the API refuses it as a bad request naming the old field, and no item is added

### Requirement: The run notes an item's state changes in its kept log

While working an item, every state change the factory makes SHALL be
appended to the item's kept log as a timestamped `spinloop: ` line,
interleaved with the step's output. Notes SHALL include launch, launch
failure, end, abort, retry, backlog return, restart recovery, and workflow
step launch and end. Agent launches note the model; shell launches note the
step and command without claiming model use. Notes SHALL go through the store.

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

#### Scenario: A shell workflow launch does not claim a model

- **WHEN** a workflow item's shell step is admitted
- **THEN** the launch note names the step and command without saying the
  step runs against a model

#### Scenario: A workflow item's step end is noted with the step

- **WHEN** a workflow item's step's agent ends
- **THEN** the item's log carries a `spinloop: ` line naming the step, and
  whether it is done or failed, with the reason where it failed

#### Scenario: A mirrored log carries the notes too

- **WHEN** a shared run notes a change and the state is saved
- **THEN** the log's durable mirror carries the note, after the agent's
  words and not over them

### Requirement: An item that ends in error while the gateway is down returns to the backlog

Where an item's agent ends in error while the run is in the degraded state,
the item SHALL return to the backlog rather than be recorded failed: the
outage is the environment's fault, not the item's. The return SHALL be
noted in the item's log naming the gateway outage, and the item SHALL be
eligible for admission the way any backlog item is once the gateway answers
again. This SHALL NOT apply to a shell step: a `run` command's non-zero exit
SHALL fail the item even while the gateway is down.

#### Scenario: A gateway-blamed failure is not the item's

- **WHEN** the gateway is down and an in-flight item's agent ends in error
- **THEN** the item shows backlog, not failed, its log notes the gateway
  outage, and the recovered run works it again by itself

#### Scenario: A workflow step dies in the outage and keeps its progress

- **WHEN** a workflow item's step's agent ends in error while the gateway
  is down
- **THEN** the item is back in the backlog at that step, its completed
  steps stand done, and the recovered run resumes it at the step it died on

#### Scenario: A shell failure is not blamed on the gateway

- **WHEN** the gateway is down and a workflow shell command exits non-zero
- **THEN** the item is recorded failed at that step rather than returned to
  the backlog as a gateway outage

#### Scenario: An ordinary failure still stands failed

- **WHEN** an item's agent ends in error while the gateway answers its
  health check
- **THEN** the item is recorded failed with its reason, as always
