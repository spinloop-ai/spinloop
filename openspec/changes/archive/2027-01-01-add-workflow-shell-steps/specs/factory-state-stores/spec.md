# Spec Delta

## MODIFIED Requirements

### Requirement: The backlog's rows carry the items file's grammar

Under a shared state the backlog SHALL be one row per item carrying the
items grammar — `prompt` or workflow, directory, model, tags and priority.
Load SHALL preserve backlog order, rewrites SHALL replace it whole, and the
grammar's validation SHALL govern rows as it does files. Change checks SHALL
report real changes so passes reread only then. The old item-level
`instructions` field SHALL NOT alias `prompt`.

#### Scenario: A rewritten backlog is seen in order

- **WHEN** an item is added to a shared backlog and the run's next pass
  checks for change
- **THEN** the pass sees the change, reloads, and admits the item in the
  backlog's order among its priority's equals

#### Scenario: A removed item drops out

- **WHEN** an item is removed from a shared backlog
- **THEN** it stands in no row the next load returns, and its record
  keeps its finished end the way a dropped file item's does

#### Scenario: The old item field is not persisted

- **WHEN** a shared row carries `instructions` instead of `prompt`
- **THEN** loading fails naming the item and the old field rather than
  silently changing the item's input

## ADDED Requirements

### Requirement: Durable workflow launches carry their input

A durable dispatch intent SHALL carry the resolved workflow step's `prompt`
or multiline `run`, together with its step identity, so recovery and hosted
supervisors execute the same input.

#### Scenario: An agent step's prompt survives recovery

- **WHEN** a workflow agent step is dispatched and later recovered
- **THEN** the durable launch carries the same prompt and step identity

#### Scenario: A shell step's commands survive recovery

- **WHEN** a workflow step with multiline `run` is dispatched and later recovered
- **THEN** the durable launch carries the complete command text and step identity

#### Scenario: An authored model removal is fenced

- **WHEN** an authored item's model is removed or changed after its intent was written
- **THEN** the stale intent is refused even when the effective model or an empty value would otherwise inherit a default

#### Scenario: A workflow launch cannot omit resolved metadata

- **WHEN** a workflow launch contains only authored item fields and no resolved step identity, input fingerprint, or definition snapshot
- **THEN** durable decoding refuses it with migration guidance instead of admitting an empty step
