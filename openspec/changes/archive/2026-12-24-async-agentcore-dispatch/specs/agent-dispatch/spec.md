# Spec Delta

## MODIFIED Requirements

### Requirement: Choosing the dispatch backend

`spinloop factory` SHALL take a `--dispatch` flag naming the backend
every launch the run makes uses, one of `bare`, `docker`, `fargate` or
`agentcore`. Where the flag is not given, factory.yaml's own `dispatch`
(see "Configuring the factory with factory.yaml") SHALL be the run's choice
where it names one; where neither says anything, the run SHALL use `bare`.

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
- **THEN** every item it admits runs through the custom AgentCore Runtime V2 backend

#### Scenario: factory.yaml names the backend

- **WHEN** the operator runs the command with no `--dispatch` flag, and
  factory.yaml carries a `dispatch`
- **THEN** every item it admits runs through the backend factory.yaml names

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

## REMOVED Requirements

### Requirement: The agentcore backend
**Reason**: Managed harness invocation is replaced by the custom AgentCore Runtime V2 backend.
**Migration**: Use `agentcore` and a runtime deployed by `spinloop runtime deploy`.

### Requirement: A missing project, harness, or deployment fails the command
**Reason**: The managed project and harness deployment contract is removed.
**Migration**: Configure and validate the custom runtime project and runtime name instead.

### Requirement: The agentcore backend resolves the deployed harness
**Reason**: Managed harness ARN resolution is replaced by custom runtime resolution.
**Migration**: Resolve the deployed AgentCore Runtime V2 ARN and region.

### Requirement: An agentcore item runs as one invocation
**Reason**: Managed `InvokeHarness` invocation is replaced by asynchronous custom-runtime dispatch.
**Migration**: Use durable attempt admission and completion through `agentcore`.

### Requirement: The agentcore item's log is the invocation's JSON
**Reason**: The managed invocation transcript contract is removed.
**Migration**: Read the custom runtime's durable attempt transcript and result from the log store.

### Requirement: Stopping an agentcore item ends the local invocation
**Reason**: Managed invocation stopping is replaced by custom-runtime cancellation and fencing.
**Migration**: Use the custom runtime stop and completion contract without assuming remote termination.

### Requirement: An agentcore failure fails the item alone
**Reason**: The managed invocation failure contract is replaced by durable runtime attempt failures.
**Migration**: Use the custom runtime attempt failure and recovery contract.

### Requirement: factory.yaml configures the agentcore backend
**Reason**: Managed harness project and harness-name configuration is removed.
**Migration**: Use the custom runtime project, runtime name and `agentcore` dispatch configuration.

### Requirement: The deployed harness speaks only its deployed model
**Reason**: The managed harness model override contract is removed.
**Migration**: Configure the custom runtime's model and gateway endpoint explicitly.

## ADDED Requirements

### Requirement: The custom AgentCore runtime backend

`agentcore` SHALL run each admitted item on the spinloop-deployed
AgentCore Runtime V2 using the custom agent and its own tools. It SHALL use the
runtime ARN and region recorded by `spinloop runtime deploy`, not a managed
harness ARN.

#### Scenario: An item runs on the custom runtime
- **WHEN** the run admits an item under `agentcore`
- **THEN** the item runs on the deployed custom AgentCore Runtime V2 with its own agent loop and tools

#### Scenario: A missing runtime deployment fails before admission
- **WHEN** the custom runtime project has no recorded deployment
- **THEN** the command fails naming the project and the deploy fix before working an item

### Requirement: Asynchronous admission and completion

The backend SHALL acknowledge admission after recording the attempt and
dispatch intent, without waiting for the agent's final response. The runtime
SHALL report completion, result and log location through the factory API; the
factory API SHALL commit the shared state. The factory SHALL observe that state
rather than relying on `InvokeHarness` or `after_invocation`.

#### Scenario: Admission returns before the agent finishes
- **WHEN** the custom runtime accepts an item
- **THEN** the factory records the attempt and returns admission while the agent continues

#### Scenario: Completion advances the durable item
- **WHEN** the runtime finishes an item or workflow step
- **THEN** the durable record carries the result and log location and the next workflow step can be admitted

#### Scenario: Late completion cannot revive a removed item
- **WHEN** a completion arrives after the item's removal fence
- **THEN** the completion is ignored and the removed state remains authoritative

### Requirement: Runtime attempt fencing and recovery

Each attempt SHALL carry a unique attempt ID, invocation state and bounded
lease/claim. The factory API SHALL accept completion, heartbeat and abort reports
only when that identity and the current claim match; the runtime SHALL NOT write
state directly. A duplicate delivery or stale attempt SHALL not start or
overwrite work. Recovery SHALL watch an ambiguous invocation, recover its final
transcript when present, or fail an expired or never-invoked claim without
starting a duplicate.

#### Scenario: A duplicate completion is ignored
- **WHEN** two completions arrive for one attempt
- **THEN** only the completion matching the active attempt identity changes the record

#### Scenario: An abort fences late completion
- **WHEN** an abort or removal precedes a runtime completion
- **THEN** the late completion cannot overwrite the aborted or removed state

#### Scenario: An interrupted attempt is recovered once
- **WHEN** a runtime attempt is interrupted before completion
- **THEN** recovery resumes or fails that attempt without starting a duplicate agent

### Requirement: Custom runtime configuration

`factory.yaml` and its flags SHALL configure the custom runtime project,
runtime name, model and gateway endpoint, instructions, workspace and
per-invocation limits. Managed harness configuration, including
`dispatch-agentcore-harness`, SHALL be refused as unknown rather than aliased;
`dispatch: agentcore` selects the custom runtime.

#### Scenario: Custom runtime configuration is resolved
- **WHEN** the operator supplies the custom runtime project, name, model and gateway settings
- **THEN** deployment and dispatch use those values field by field

#### Scenario: Managed configuration is not silently accepted
- **WHEN** factory.yaml carries removed managed harness configuration such as `dispatch-agentcore-harness`
- **THEN** the command fails naming the custom runtime configuration instead of invoking a managed harness

### Requirement: Runtime logs and stop behaviour

The runtime SHALL write the attempt transcript and result to the durable log
store, using a relative key beneath the configured prefix and recording the
exact S3 location in the final transcript. The exact location SHALL be used for
subsequent reads and recovery, and the logs SHALL be exposed through the existing
work-list log API. Stopping an item SHALL cancel the runtime invocation where
supported and fence any late completion; it SHALL NOT assume the remote agent
has stopped.

#### Scenario: The runtime log remains available
- **WHEN** the custom runtime attempt ends
- **THEN** its transcript and result are available through the durable log API

#### Scenario: A local stop does not claim remote termination
- **WHEN** the factory stops an item while the runtime is still active
- **THEN** the stop is fenced and any later completion is handled by the attempt contract
