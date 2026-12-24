# Spec Delta

## MODIFIED Requirements

### Requirement: Choosing the dispatch backend

`spinloop factory` SHALL take a `--dispatch` flag naming the backend
every launch the run makes uses, one of `bare`, `docker`, `fargate` or
`agentcore`. Where the flag is not given, factory.yaml's own `dispatch` (see
"Configuring the factory with factory.yaml") SHALL be the run's choice where it
names one; where neither says anything, the run SHALL use `bare`.

#### Scenario: The default is the bare backend

- **WHEN** the operator runs the command with no `--dispatch` flag and no
  factory.yaml naming a dispatch
- **THEN** every item it admits runs through the bare backend

#### Scenario: Docker is named

- **WHEN** the operator runs the command with `--dispatch docker`
- **THEN** every item it admits runs through the docker backend

#### Scenario: Fargate is named

- **WHEN** the operator runs the command with `--dispatch fargate`
- **THEN** every item it admits runs through the fargate backend

#### Scenario: Agentcore is named

- **WHEN** the operator runs the command with `--dispatch agentcore`
- **THEN** every item it admits runs through the agentcore backend

#### Scenario: factory.yaml names the backend

- **WHEN** the operator runs the command with no `--dispatch` flag, and
  factory.yaml carries a `dispatch`
- **THEN** every item it admits runs through the backend factory.yaml
  names

### Requirement: A name neither the flag

A name neither the flag nor factory.yaml's field recognises SHALL fail the
command before it works an item, naming whichever of the two named it, the
value, and the accepted set. The choice is the run's: every item the run
launches goes through the same backend, not a choice per node or per item.

#### Scenario: An explicit flag wins over factory.yaml's

- **WHEN** the operator runs the command with `--dispatch`, and
  factory.yaml also carries a `dispatch` naming a different backend
- **THEN** every item it admits runs through the flag's backend

#### Scenario: An unrecognised backend stops the command

- **WHEN** the operator runs the command with `--dispatch`, or factory.yaml
  with no `--dispatch` given, naming anything but `bare`, `docker`, `fargate`
  or `agentcore`
- **THEN** the command fails before it works an item, naming whichever of
  the two named it, the value, and the accepted set

## ADDED Requirements

### Requirement: The Fargate backend

The Fargate backend SHALL run an admitted item's harness as an ECS Fargate
supervisor task using the same container launch, workspace, log and state
contract as the Docker backend. It SHALL start through ECS `RunTask`, mirror the
S3 workspace before launch and sync it back only after a clean attempt, ship
output to durable log storage, and stop through the ECS task lifecycle.

#### Scenario: An item runs on Fargate

- **WHEN** the run admits an item under the Fargate backend
- **THEN** the harness runs in an ECS Fargate supervisor task with its
  workspace and inference pointed at the gateway

#### Scenario: Fargate output remains durable

- **WHEN** a Fargate supervisor task ends or is interrupted
- **THEN** its harness output remains available from the durable log store

Hosted workflow supervisors SHALL write each attempt to an attempt-specific
`<item>/<step>/<attempt>.log` object and maintain the legacy
`<item>/<step>.log` object as the latest-attempt view. The durable item-log
reader SHALL assemble the canonical item log and every retained attempt object
in workflow-step and attempt-creation order, including objects for steps that
are pending after an abort or retry. Legacy fixed-key objects SHALL remain a
fallback when no attempt index exists.

#### Scenario: A workflow retry keeps the earlier attempt

- **WHEN** a hosted workflow step is retried
- **THEN** the item log contains the earlier and new attempt output in order,
  while the legacy step object names only the latest attempt's view

#### Scenario: An ECS stop request is not treated as termination

- **WHEN** an abort or foreground stop requests an ECS task stop
- **THEN** the lifecycle waits for a `DescribeTasks` observation of `STOPPED`
  within its bounded stop wait, including when the stop response is lost or the
  task was already stopped

#### Scenario: An unconfirmed foreground stop remains fenced
- **WHEN** ECS remains `RUNNING` past the stop-confirmation deadline
- **THEN** the foreground abort returns an error, retains its admission fence and any abort marker, and does not admit a replacement; a later retry can complete after `STOPPED` is observed
