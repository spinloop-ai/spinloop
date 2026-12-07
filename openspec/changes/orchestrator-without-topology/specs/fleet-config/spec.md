# Spec Delta: fleet-config

## ADDED Requirements

### Requirement: A file declaring concurrency is refused

A fleet file that declares a `concurrency` section SHALL fail to parse,
naming the section and the move: the limits are the orchestrator's now,
declared in the orchestrator's harness.yaml. The refusal covers the key
wherever it stands, carrying values or none — the file no longer reads it
at all, and a declared limit silently honoured by nothing would pace the run
at nothing while the operator believes it is paced.

#### Scenario: A declared section is refused

- **WHEN** a fleet file declares a `concurrency` section and the file is read
- **THEN** parsing fails, naming the section and harness.yaml as where the
  limits belong now

#### Scenario: An empty declaration is refused too

- **WHEN** a fleet file declares a `concurrency` key with nothing under it
- **THEN** parsing fails the same way, naming the section

## MODIFIED Requirements

### Requirement: Node tags

The behaviour described here SHALL apply. A node entry MAY declare `tags`: a
mapping of key to value, both non-empty strings. Tags are the operator's
description of what work a node can take on — capability, hardware, or
anything else worth reading about the node. A tag is a claim the file makes
about the node: no node reads it, it never changes what the engine runs, and
no command matches work against it — the gateway routes by model, and the
orchestrator's items pace by their own labels.

#### Scenario: A node carries tags

- **WHEN** a fleet file's node entry declares `tags` with two key/value pairs
  and the file is read
- **THEN** both pairs are available, keyed, to the commands that report the
  fleet's topology

#### Scenario: A duplicate tag key is rejected

- **WHEN** a node's `tags` names the same key twice
- **THEN** parsing fails, naming the node and the duplicated key

### Requirement: Tag keys SHALL be unique within a

Tag keys SHALL be unique within a node's mapping; a duplicate key SHALL be
rejected at parse time. A node declaring no tags SHALL behave exactly as it
does today in every command.

#### Scenario: No tags, no change

- **WHEN** a fleet file's nodes declare no `tags`
- **THEN** nothing about the file's behaviour changes

### Requirement: It SHALL therefore carry none of the

It SHALL therefore carry none of the
settings a fleet file supplies — no activity preference, no wake policy, no
gateway, no fleet-wide key reference — and SHALL take each of those as its
default. Where a command reports which fleet it acted on, it SHALL name the
node and the plane it was resolved on rather than a path.

#### Scenario: A node that cannot be reached is a row

- **WHEN** `spinloop fleet status --node prod` runs and the node cannot
  be reached
- **THEN** the row reports why, and the command still succeeds, exactly as an
  unreachable node in a fleet file does

#### Scenario: Fleet-wide settings are absent, not inherited

- **WHEN** a command acts on a `--node` target
- **THEN** no activity preference, wake policy or gateway is in force, and a
  `fleet.yaml` in the working directory supplies none of them

## REMOVED Requirements

### Requirement: Fleet-wide concurrency limits

**Reason**: The limits bound the orchestrator's admission of work items, not
the fleet's serving — the gateway never enforces them — and the orchestrator
now reads nothing from the fleet file beyond the gateway's address and token
variable. They are the run's pace, declared where the run's own config is
declared.

**Migration**: Declare the same limits in the orchestrator's harness.yaml —
`concurrency.total` and `concurrency.tags`, the same keys and shapes — which
the run reads there; see agent-dispatch's "The concurrency the run works
at". A fleet file declaring `concurrency` stops being honoured.

### Requirement: The behaviour described here SHALL apply

**Reason**: Part of the fleet file's `concurrency` section, which the file no
longer declares: the limits are the orchestrator's, declared in its own
config, because they bound work items rather than nodes.

**Migration**: Move the section to harness.yaml; the run reads it there.

### Requirement: `total`, where declared, SHALL be a positive

**Reason**: Part of the fleet file's `concurrency` section, which the file no
longer declares; the validation moves with it to the config the run reads
the limits from.

**Migration**: harness.yaml's `concurrency` section carries the same
validation — a total and each per-tag limit a positive whole number, tag keys
`key=value` pairs — refused before the run works an item; see agent-dispatch's
"The concurrency the run works at".