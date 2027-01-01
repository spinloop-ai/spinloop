# Spec Delta

## MODIFIED Requirements

### Requirement: Named workflows in workflows.yaml

Workflow definitions in `workflows.yaml` SHALL be a map of names to ordered
steps, read at startup. Each step SHALL have a unique, filename-safe `name`
and exactly one of `prompt` for an agent or `run` for a multiline shell step,
and MAY have `tags`. Parse faults, missing or duplicate inputs, the old
`instructions` field, duplicate or unsafe names, and malformed tags SHALL fail
before work, naming the file, workflow and fault.

#### Scenario: A workflow definition is read

- **WHEN** workflows.yaml carries a workflow of three ordered steps
- **THEN** the run holds that workflow, and an item naming it runs its
  three steps in the order the file declares

#### Scenario: A step with no instructions fails the command

- **WHEN** a workflow carries a step with a name and neither `prompt` nor `run`
- **THEN** the command fails before it works an item, naming the workflow
  and the step at fault

#### Scenario: A step with both prompt and run fails the command

- **WHEN** a workflow carries a step carrying both `prompt` and `run`
- **THEN** the command fails before it works an item, naming the workflow
  and the step at fault

#### Scenario: The old step field is refused

- **WHEN** a workflow carries a step with `instructions` instead of `prompt`
- **THEN** the command fails before it works an item, naming the workflow,
  the step and the old field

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

An item MAY name a `workflow` and MAY carry `prompt`, which is appended to the
first subsequent agent step's prompt; shell steps do not consume it. A brief
with no subsequent agent step SHALL be refused. Where no default workflow is
configured, an item carrying neither `prompt` nor `workflow` SHALL be refused.
Before work, every item's workflow SHALL be defined; an unknown workflow fails
at startup or alone on mid-run admission. The old item-level `instructions`
field SHALL NOT alias `prompt`.

#### Scenario: An item naming a defined workflow enters the backlog

- **WHEN** an items file lists an item with an id, a workflow the
  definitions define, and a working directory
- **THEN** the item enters the backlog, paced the way any item is paced

#### Scenario: An item's instructions are appended to the first step

- **WHEN** an item carries `prompt` and `workflow` at once
- **THEN** the first step's agent is given the step's own prompt with the
  item's appended after, and every later agent step its own alone

#### Scenario: An item brief reaches the next agent after a shell step

- **WHEN** an item carries `prompt` and its workflow starts with `run` before
  an agent step
- **THEN** the shell step runs unchanged, and the next agent receives its own
  prompt with the item's prompt appended

#### Scenario: An item brief with no later agent step is refused

- **WHEN** an item carries `prompt` and every workflow step is a `run` step
- **THEN** the command fails naming the item and the unusable brief, and no
  step runs

#### Scenario: An item carrying neither without a default is refused

- **WHEN** an item carries neither `prompt` nor `workflow` and no
  `workflow.default` is configured
- **THEN** the command fails, naming the item, and works no item

#### Scenario: An item using the old field is refused

- **WHEN** an item carries `instructions` instead of `prompt`
- **THEN** the command fails, naming the item and the old field

#### Scenario: An unknown workflow fails the command before any work

- **WHEN** an item names a workflow the definitions do not define
- **THEN** the command fails before it works an item, naming the item and
  the name

#### Scenario: An unknown workflow added mid-run fails the item alone

- **WHEN** the items file gains an item naming an undefined workflow while
  the run works
- **THEN** the item is failed when it is admitted, naming the item and the
  name, and the other items still run

### Requirement: Each step runs as its own agent invocation

Workflow steps SHALL run sequentially. Each agent step SHALL be a one-shot
harness launch in the item's `workspace`, using the gateway, item model and
step `prompt`, with its own session where applicable. Steps SHALL hand off
files only; no output SHALL feed another agent's prompt. A `run` step is
governed by the shell-step requirement below.

#### Scenario: The steps run in order, each as its own agent

- **WHEN** a workflow item with three agent steps is admitted
- **THEN** the first step's agent runs in the item's workspace with the
  first step's prompt, and where it ends successfully the second step's
  agent runs in the same workspace with the second step's prompt, and then
  the third

#### Scenario: A step's files are visible to the step after it

- **WHEN** a step's agent writes a file in the workspace
- **THEN** the next step's agent runs in a workspace that holds that file

#### Scenario: No output is fed into the next step's prompt

- **WHEN** a step's agent ends
- **THEN** the next step's agent is given its own prompt alone: no step's
  output is passed into any other step's prompt

#### Scenario: Each step carries a session of its own

- **WHEN** the active harness's form runs under a session, and a two-step
  agent item is worked
- **THEN** each step's launch carries a session ID of its own

#### Scenario: The last step ends the item

- **WHEN** the last step's agent ends successfully
- **THEN** the item is recorded done

### Requirement: A failed step fails the item

Where a step ends in error, whether its agent or shell command, the item SHALL
be failed, naming the step and the reason; no later step runs, and the item is
not retried on its own. The failure is noted in the item's kept log the way any
failure is noted.

#### Scenario: A failed step fails the item

- **WHEN** a step's agent or shell command ends in error
- **THEN** the item is recorded failed, naming the step and the reason, and
  the steps after it never run

#### Scenario: The rest of the backlog goes on

- **WHEN** a workflow item fails at a step
- **THEN** the other items still run

### Requirement: Each step's output is kept, and the item's log reads in step order

Each step's output SHALL be kept beside the items file: the step's own log
holds its latest attempt's output, live while the step runs. The item's kept
log — the one the work list API answers, `work logs` prints, follow tails and
the board shows — SHALL show the workflow's output in step order, with the
run's notes in the order they were made, and while a step runs, its output as
it arrives. A step's re-run stands beside the attempt before it.

#### Scenario: The item's log shows every step in order

- **WHEN** a two-step workflow item has run its first step and is running
  its second
- **THEN** the item's kept log carries the first step's output followed by
  the second's as it arrives, with the run's notes between them and within
  each

#### Scenario: A shell step's output is kept

- **WHEN** a workflow step with `run` writes to stdout or stderr
- **THEN** the step's own log and the item's kept log carry that output in
  step order

#### Scenario: A step's re-run stands beside the attempt before it

- **WHEN** a failed step is retried and runs again
- **THEN** the item's kept log carries the new attempt's output after the
  run's notes that marked the failure and the retry

#### Scenario: No output yet is empty, not a fault

- **WHEN** a workflow item has not run any step
- **THEN** the work list API answers its log as empty, not a fault

## ADDED Requirements

### Requirement: A shell step runs deterministically in the step environment

A workflow step with `run` SHALL execute its multiline command with `/bin/sh -c`
in the same workspace and dispatch environment as an agent step, without
launching a harness or feeding output into another prompt. Steps SHALL run
sequentially and use the existing tags, logs, retry, abort and restart rules.

#### Scenario: Multiline commands run in order in the workspace

- **WHEN** a workflow runs a multiline `run` step followed by an agent step
- **THEN** every command runs in order in the item's workspace, and the next
  agent step sees the files the shell step left

#### Scenario: A shell failure stops the sequence

- **WHEN** a command in a `run` step exits non-zero
- **THEN** the item fails naming the step and the command's failure, and no
  later step runs

### Requirement: A step input change under progress fails the item

While an item has recorded step progress, changing a step from `prompt` to
`run`, from `run` to `prompt`, or editing its input SHALL fail the item on the
next admission rather than silently executing a different action.

#### Scenario: A prompt becomes a shell step under progress

- **WHEN** a recorded workflow step's `prompt` is changed to `run` before the
  step runs
- **THEN** the item fails naming the definition change and no new action runs

#### Scenario: A shell script is edited under progress

- **WHEN** a recorded shell step's `run` text changes before that step runs
- **THEN** the item fails naming the definition change rather than running
  the edited script
