# fleet-factory delta

## MODIFIED Requirements

### Requirement: Work items

A work items file SHALL declare a list of items. Each item SHALL carry a
unique `id`, the instructions its agent is given or the name of a
`workflow` whose steps the factory runs in their place, the directory
the agent works in, and a `model` — its own or the run's default. An
item MAY carry tags — `key=value` pairs the run's concurrency limits
count — and a numeric priority, higher first, defaulting to last among
equals by file order. A duplicate id SHALL be an error naming the
collision.

#### Scenario: A minimal item

- **WHEN** an items file lists an item with an id, instructions, a
  working directory, a model, and nothing else
- **THEN** the item enters the backlog at the lowest priority, counting
  only against the total limit

#### Scenario: An item naming a workflow

- **WHEN** an items file lists an item with an id, a `workflow` naming a
  defined workflow, a working directory, a model, and no instructions
- **THEN** the item enters the backlog, and the factory runs its steps the
  way the work-workflows capability requires

#### Scenario: An item's model is what it runs against

- **WHEN** the run admits an item naming a model
- **THEN** its agent's requests to the gateway name that model, and the
  gateway routes them to whichever node serves it

#### Scenario: Duplicate ids are rejected

- **WHEN** an items file lists two items with the same id
- **THEN** the command fails, naming the duplicated id, and works no
  item

#### Scenario: Priority defaults to file order among equals

- **WHEN** two items carry no priority
- **THEN** the one earlier in the file runs first

### Requirement: An item whose instructions or working directory

An item carrying neither `instructions` nor `workflow`, or one whose
working directory is missing, SHALL be an error naming the item. An item
naming no model is the run's to resolve; one neither it nor the run can
name is refused naming the item and both places the operator can set it.
An item that names no tags counts only against the total limit. A file
the factory cannot parse SHALL stop the command naming the file, working
no item.

#### Scenario: An item with no model is refused

- **WHEN** an items file lists an item with an id, instructions, and a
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

- **WHEN** an item carries `instructions` and `workflow` at once
- **THEN** the item runs the workflow: the first step's agent is given
  the step's own instructions with the item's appended, and every later
  step is given its own alone

## ADDED Requirements

### Requirement: The run's model default

factory.yaml's `model:` SHALL be the run's default: an item naming no
model SHALL run under it, and an item neither source can name SHALL be
refused at intake. The items file SHALL keep a model-less item
model-less: the run's rewrites of the file carry the authored words, so
a default another run sets still takes the item.

#### Scenario: An item inherits the run's default

- **WHEN** a run whose factory.yaml sets `model: qwen3-27b` admits an
  item naming no model
- **THEN** the item is admitted, listed, and worked under `qwen3-27b`,
  and the items file on disk still names no model for it

#### Scenario: The default never pins the file

- **WHEN** the run rewrites the items file — an add, a priority change —
  while a model-less item is resolved under its default
- **THEN** the file's copy of that item still names no model, and a
  later run with a different default resolves it under the new one

#### Scenario: No source names one

- **WHEN** an item names no model and the run's factory.yaml sets none
- **THEN** the item is refused at intake — at startup for a file's item,
  in the refusal for an added one — naming the item, the item field, and
  factory.yaml
