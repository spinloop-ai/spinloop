# agent-dispatch delta

## MODIFIED Requirements

### Requirement: The dispatch block SHALL be keyed and named by the gateway

The provider block a dispatch writes SHALL be keyed and named by the
gateway, under the same key and display shape a launch routed through the
same gateway is configured under, so a second gateway gets its own block and
no dispatch leaves a per-node block behind. The block's model SHALL be the
item's effective model — the item's own, or the run's default where the
item names none: the item decides what the agent asks for where it may,
and the gateway routes.

#### Scenario: A dispatch is configured under its gateway

- **WHEN** the run admits an item under the bare backend
- **THEN** the harness config's provider block is keyed and named for the
  gateway — "Gateway (<label>)", the label the fleet file's `gateway`
  section gives by `name`, or the gateway's address where it gives none —
  carrying the item's model, and no per-node block is written

#### Scenario: A second gateway keeps its own block

- **WHEN** a run against a second gateway dispatches an item
- **THEN** the second gateway's block is written alongside the first's,
  and neither overwrites the other

### Requirement: A missing project, harness, or deployment fails the command

The agentcore backend's project, harness name, recorded deployment, and
model are checked before the run works an item: a missing project, a
missing harness name, a project with no recorded deployment, or a run
whose factory.yaml sets no `model:` SHALL fail the command. The model is
required because the deployed harness asks for the one model it was
deployed with, and factory.yaml's `model:` is the run's only word on
which that is.

#### Scenario: A missing project, harness, or deployment fails the command before an item is worked

- **WHEN** the operator runs the command with `--dispatch agentcore` and no
  project configured, or a project directory that does not exist, or no
  harness name configured, or a project with no recorded deployment, or a
  factory.yaml that sets no `model:`
- **THEN** the command fails before it works an item, naming the project
  directory, the harness name, the deployment, the model, and the fix

## ADDED Requirements

### Requirement: The deployed harness speaks only its deployed model

Under the agentcore backend the deployed harness asks the gateway for the
model `runtime deploy` baked into it, and no item changes what the
session requests. Where the run's default stands, an item naming another
model SHALL be run under the default with a warning naming both models;
an item naming the same model SHALL pass unheard.

#### Scenario: An item's different model is warned over, not followed

- **WHEN** an agentcore run whose factory.yaml sets `model: qwen3-27b`
  admits an item naming `llama-70b`
- **THEN** the item runs on `qwen3-27b` — the harness's name — and the
  run warns naming the item, both models, and factory.yaml

#### Scenario: Agreement needs no words

- **WHEN** the same run admits an item naming `qwen3-27b`
- **THEN** the item runs and the run says nothing of models
