# Spec Delta: work-commands

## MODIFIED Requirements

### Requirement: Adding an item through the work list API

`spinloop work add` SHALL take the item's fields from flags — its id, its
instructions, its working directory, the model its agent runs against, its
tags, repeatable, and its numeric priority — and send them to the API's add
path as the item to add.

#### Scenario: An item's fields come from flags

- **WHEN** the operator runs add naming an id, instructions, a working
  directory, a model, two tags, and a priority
- **THEN** the command sends the item to the API with those fields

#### Scenario: A field the validation refuses

- **WHEN** the operator runs add with no working directory, no model, or a
  tag that is not a `key=value` pair
- **THEN** the API refuses, and the command fails naming the item and the
  fault

### Requirement: Listing the work from the work list API

`spinloop work list` SHALL read the API's list and show every item the run
holds with its record, in the file's order: each item's id, its state —
backlog, running, done or failed — the model it runs against, and when it
started and ended. An item with no record SHALL show as backlog.

#### Scenario: Every item shows its state

- **WHEN** the API's list carries items the run records running, done, failed
  and not at all
- **THEN** the list shows them, in the file's order, each with the model it
  runs against, running with its start, done and failed with their ends, and
  the unrecorded one backlog

#### Scenario: A piped run gets plain lines

- **WHEN** the operator pipes the list into another program
- **THEN** the pipe carries one plain line per item, in order, with no
  decoration