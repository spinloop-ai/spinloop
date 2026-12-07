# Spec Delta: agent-dispatch

## MODIFIED Requirements

### Requirement: The dispatch block SHALL be keyed and named by the gateway

The provider block a dispatch writes SHALL be keyed and named by the
gateway, under the same key and display shape a launch routed through the
same gateway is configured under, so a second gateway gets its own block and
no dispatch leaves a per-node block behind. The block's model SHALL be the
item's model: the item decides what the agent asks for, and the gateway
routes.

#### Scenario: A dispatch is configured under its gateway

- **WHEN** the run admits an item under the bare backend
- **THEN** the harness config's provider block is keyed and named for the
  gateway — "Gateway (<label>)", the label the fleet file's `gateway`
  section gives by `name`, or the gateway's address where it gives none —
  carrying the item's model, and no per-node block is written

#### Scenario: A second gateway keeps its own block

- **WHEN** a run against a second gateway dispatches an item
- **THEN** the second gateway's block is written alongside the first's, and
  neither overwrites the other

## ADDED Requirements

### Requirement: The concurrency the run works at

harness.yaml MAY carry a `concurrency` section: the pace the run works its
backlog at, declared in the run's own config, not the fleet file, because it
bounds work items, not nodes. The section MAY set a `total`, the most items
in flight at once, and a `tags` mapping from a tag to the most in-flight
items carrying it. `--concurrency` SHALL name the total and win over the
section's where both are given. Where neither declares a limit, the run
SHALL admit without a declared bound.

#### Scenario: harness.yaml declares the pace

- **WHEN** harness.yaml carries a `concurrency` total of two, and the run
  works a larger backlog
- **THEN** the run admits at most two items in flight at once

#### Scenario: The flag wins over the section

- **WHEN** the run is given `--concurrency 3`, and harness.yaml carries a
  `concurrency` total of two
- **THEN** the run admits at most three items in flight at once, and the
  section's per-tag limits, where it declares any, still bound the items
  carrying their tags

#### Scenario: A per-tag limit bounds its own items

- **WHEN** harness.yaml's `concurrency` sets a limit of two on `gpu=a100`,
  and two in-flight items carry it
- **THEN** a third item carrying it waits, while an item carrying no such
  tag may still be admitted

#### Scenario: No limit declared, no bounding

- **WHEN** neither the flag nor harness.yaml declares a limit
- **THEN** the run admits the backlog without a declared bound

#### Scenario: A limit that is not a positive whole number is refused

- **WHEN** harness.yaml's `concurrency` declares a total or a per-tag limit
  of zero, a negative number, or something that is not a whole number, or a
  tag key that is not a `key=value` pair
- **THEN** the command fails, naming the entry, before it works an item