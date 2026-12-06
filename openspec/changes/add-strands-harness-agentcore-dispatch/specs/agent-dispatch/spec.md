## MODIFIED Requirements

### Requirement: Choosing the dispatch backend

`spinloop orchestrator` SHALL take a `--dispatch` flag naming the backend
every launch the run makes uses, one of `bare`, `docker` or `agentcore`.
Where the flag is not given, harness.yaml's own `dispatch` (see "Configuring
the harness with harness.yaml") SHALL be the run's choice where it names
one; where neither says anything, the run SHALL use `bare`. A name neither
the flag nor harness.yaml's field recognises SHALL fail the command before
it works an item, naming whichever of the two named it, the value, and the
accepted set. The choice is the run's: every item the run launches goes
through the same backend, not a choice per node or per item.

#### Scenario: The default is the bare backend

- **WHEN** the operator runs the command with no `--dispatch` flag and no
  harness.yaml naming a dispatch
- **THEN** every item it admits runs through the bare backend

#### Scenario: Docker is named

- **WHEN** the operator runs the command with `--dispatch docker`
- **THEN** every item it admits runs through the docker backend

#### Scenario: Agentcore is named

- **WHEN** the operator runs the command with `--dispatch agentcore`
- **THEN** every item it admits runs through the agentcore backend

#### Scenario: harness.yaml names the backend

- **WHEN** the operator runs the command with no `--dispatch` flag, and
  harness.yaml carries a `dispatch`
- **THEN** every item it admits runs through the backend harness.yaml
  names

#### Scenario: An explicit flag wins over harness.yaml's

- **WHEN** the operator runs the command with `--dispatch`, and
  harness.yaml also carries a `dispatch` naming a different backend
- **THEN** every item it admits runs through the flag's backend

#### Scenario: An unrecognised backend stops the command

- **WHEN** the operator runs the command with `--dispatch`, or harness.yaml
  with no `--dispatch` given, naming anything but `bare`, `docker` or
  `agentcore`
- **THEN** the command fails before it works an item, naming whichever of
  the two named it, the value, and the accepted set

## ADDED Requirements

### Requirement: The agentcore backend

The agentcore backend SHALL run an admitted item's harness on a deployed
Bedrock AgentCore harness, invoked via the AgentCore CLI from the operator's
project — the same admission and matching as any other backend, the gateway
the run's only view of the fleet, and the item's own directory holding the
kept log. The project is configured by `--dispatch-agentcore-project <dir>`
(flag) or harness.yaml's `dispatch-agentcore-project` field — a flag naming
a directory wins over the file — and the harness is configured by
`--dispatch-agentcore-harness <name>` (flag) or harness.yaml's
`dispatch-agentcore-harness` field — a flag naming a harness wins over the
file. A missing project, a missing harness name, or a missing AgentCore CLI
SHALL fail the command before it works an item.

The backend SHALL invoke `agentcore invoke --harness <name> --prompt
<instructions>` with `cwd` = the project directory, the prompt the item's
instructions. The harness carries the model and tools the wrapper was
deployed with — the node's model is NOT applied to the harness, and the
item's workspace is NOT used as the agent's working directory (nothing runs
there). The startup and shutdown scripts and the harness.yaml `env` SHALL
NOT apply — there is no local process to wrap, and the deployed harness
carries its own configuration. Stopping the item SHALL stop the local CLI
process the invocation runs under; the remote invocation is not interrupted
by it. An invocation failure — the CLI missing, the harness unreachable, the
project misconfigured — SHALL fail the item alone, naming the item and the
cause, the rest of the backlog going on.

#### Scenario: An item runs on the deployed harness

- **WHEN** the run admits an item under the agentcore backend
- **THEN** `agentcore invoke` runs with the item's instructions as the
  prompt, with the project directory as its working directory, and the
  invocation's output is the item's kept log

#### Scenario: A missing project or harness fails the command before an item is worked

- **WHEN** the operator runs the command with `--dispatch agentcore` and no
  project configured, or a project directory that does not exist, or no
  harness name configured
- **THEN** the command fails before it works an item, naming the project
  directory, the harness name, and the fix

#### Scenario: An invocation failure fails the item alone

- **WHEN** the AgentCore CLI is absent, the harness is unreachable, or the
  invocation fails
- **THEN** the item is failed, naming the item and the cause, and the rest
  of the backlog goes on

#### Scenario: Stopping an item stops the CLI, not the harness

- **WHEN** a running item is aborted under the agentcore backend
- **THEN** the local CLI process is stopped the polite way first, then the
  hard end, and the remote invocation is not interrupted by it

### Requirement: harness.yaml configures the agentcore backend

harness.yaml MAY carry a `dispatch-agentcore-project` field naming the
project directory the agentcore backend invokes, and a
`dispatch-agentcore-harness` field naming the harness to invoke — the way
`dispatch-image` configures the docker backend. An explicit
`--dispatch-agentcore-project` flag SHALL win over the file, and an explicit
`--dispatch-agentcore-harness` flag SHALL win over the file. The file MAY
carry `dispatch` naming the backend, exactly the way it does for `bare` and
`docker`.

#### Scenario: harness.yaml names the project and the harness

- **WHEN** the operator runs the command with no
  `--dispatch-agentcore-project` flag and no `--dispatch-agentcore-harness`
  flag, and harness.yaml carries both
- **THEN** every item it admits runs through the agentcore backend,
  invoking the harness harness.yaml names

#### Scenario: An explicit flag wins over the file

- **WHEN** the operator runs the command with
  `--dispatch-agentcore-project` or `--dispatch-agentcore-harness`, and
  harness.yaml also carries the same field
- **THEN** the flag's value is used
