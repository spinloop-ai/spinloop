# Spec Delta

## MODIFIED Requirements

### Requirement: The bare backend

The bare backend SHALL run an admitted item's harness as a process on the
factory's own host, in its own process group, working in a `workspace`
subdirectory of the item's own directory — the attempt's scratch,
mirrored fresh from the item's workspace store at every launch. Its
config is the harness's host config file, written with the gateway's
provider before the launch. Stopping the item SHALL stop the process
group: the polite signal first, then the hard end where grace runs out.

#### Scenario: An item runs as a bare process

- **WHEN** the run admits an item under the bare backend
- **THEN** the harness runs as a process on the factory's host,
  working in the item's own `workspace` subdirectory, its inference
  pointed at the gateway

#### Scenario: The retry starts from the store, not the wreck

- **WHEN** a bare item's attempt dies mid-edit and is retried
- **THEN** the retried agent works a scratch re-mirrored from the store,
  without the wreck's half-written files

### Requirement: An agentcore item runs as one invocation

Each admitted item SHALL run as one `InvokeHarness` on the data plane per
step it runs: the step's instructions as the prompt — the item's, where it
names no workflow — under a fresh session, under the harness's deployed
configuration. The session's working directory is the attempt's scratch,
provisioned from the workspace store and synced back per that
capability's contract, and the step's prompt SHALL name it. Startup and
shutdown scripts and factory.yaml `env` SHALL NOT apply.

#### Scenario: An item runs on the deployed harness

- **WHEN** the run admits an item under the agentcore backend
- **THEN** the item runs as one `InvokeHarness` with the item's instructions
  as the prompt, under a fresh session, and the invocation's transcript is
  the item's kept log

#### Scenario: A workflow item's steps each invoke the harness

- **WHEN** the run admits a workflow item under the agentcore backend
- **THEN** each step runs as its own invocation, in order, with that
  step's instructions as its prompt

#### Scenario: The step names its directory

- **WHEN** an agentcore step's session mirrors a scratch to
  `/workspace/add-retry`
- **THEN** the step's prompt names `/workspace/add-retry` as the place to
  work

### Requirement: Configuring the factory with factory.yaml

`spinloop factory` SHALL read `factory.yaml` beside the items file by
default, or the file `--factory-config` names where the flag is given;
where neither the named file nor the default is present, the run SHALL
proceed exactly as it does without one.

The file MAY carry a `dispatch`, naming the backend the way `--dispatch`
does — see "Choosing the dispatch backend" for how the two are
reconciled — and a `workspace` section naming the workspace store,
independently of the dispatch.

#### Scenario: No factory.yaml changes nothing

- **WHEN** the operator runs the command with no `--factory-config` flag
  and no `factory.yaml` beside the items file
- **THEN** every launch proceeds exactly as it would with no factory.yaml
  at all

#### Scenario: An explicit file is read instead of the default

- **WHEN** the operator runs the command with `--factory-config` naming a
  file
- **THEN** that file is read, whether or not `factory.yaml` exists beside
  the items file
