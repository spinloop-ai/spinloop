# agent-dispatch Specification

## Purpose

How the factory runs an admitted item's harness process: the backend
it chooses, and what each backend guarantees the agent and its isolation
from the host. A bare process on the factory's own host is one
backend; a docker container is another, with a stronger sandbox and a
remote host as later additions behind the same choice.

## Requirements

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

### Requirement: The docker backend

The docker backend SHALL run an admitted item's harness inside a container
from the official spinloop agent image. A gateway address bound to the
factory host's own loopback SHALL reach the container by
`host.docker.internal` instead — never a change to the fleet file or the
gateway flag — so it answers from inside the container the way it does a
bare process; a gateway already on a routable address is reachable from the
container's own network unchanged.

#### Scenario: An item runs inside a container

- **WHEN** the run admits an item under the docker backend
- **THEN** a container starts from the official agent image, the item's
  own `workspace` subdirectory mounted as the harness's working
  directory, and the harness's inference reaches the gateway

#### Scenario: A loopback gateway reaches the container

- **WHEN** the gateway is bound to the factory host's own loopback,
  and the run admits an item under the docker backend
- **THEN** the container's harness reaches it by `host.docker.internal`,
  with nothing changed in the fleet file or the gateway flag

### Requirement: The container SHALL carry two

The container SHALL carry two mounts, both from subdirectories of the item's
own directory (created fresh where not already there): a `workspace`
subdirectory as the harness's working directory, and a `config` subdirectory
holding a config generated fresh for that one launch, carrying only that
launch's provider — never the factory host's own harness configuration
— mounted where the harness resolves its own config to inside the container.

#### Scenario: The container's config carries only this launch

- **WHEN** the run admits an item under the docker backend
- **THEN** the container's mounted config carries this launch's provider
  alone, and no other configuration the factory host's own harness
  config carries

#### Scenario: Stopping a containerized item

- **WHEN** a containerized item is aborted, or the run's own shutdown
  stops it
- **THEN** the container is stopped the polite way first, and killed where
  the grace runs out before it has

### Requirement: The token the provider needs SHALL reach

The token the provider needs SHALL reach the agent in a form the config
loader resolves: through the container's environment under the docker
backend, and through the provider block's reference to the managed token
file under the bare backend (see the provider catalogue). Stopping the item
SHALL stop the container: the polite signal first, then, where the grace
runs out, the hard end. A docker failure SHALL fail the item alone, naming
the item and the cause, the rest of the backlog going on.

#### Scenario: The container resolves the token in its own environment

- **WHEN** an item is launched under the docker backend
- **THEN** the token reaches the container through its environment, which
  the container's own harness config resolves there

#### Scenario: A docker failure fails the item alone

- **WHEN** the docker daemon does not answer, or the agent image is not
  present, when the run tries to launch an item under the docker backend
- **THEN** the item is failed, naming the item and the cause, and the rest
  of the backlog goes on

#### Scenario: The token reaches the agent whatever loads its config

- **WHEN** the run admits an item under the bare backend, and the process
  that loads the harness's config holds no gateway token in its environment
- **THEN** the agent's requests still carry the gateway's token, because the
  provider block references the managed token file the loader reads itself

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

### Requirement: The agentcore backend

The agentcore backend SHALL run an admitted item's harness on a deployed
Bedrock AgentCore harness, invoked through the AgentCore data plane
(`InvokeHarness`) — the same admission and matching as any other backend, the
gateway the run's only view of the fleet, and the item's own directory holding
the kept log. No AgentCore CLI SHALL be needed to run an item: the CLI deploys
the project — as `spinloop runtime deploy` drives it — and the data plane runs
it.

#### Scenario: An item runs without the AgentCore CLI

- **WHEN** the run admits an item under the agentcore backend and the AgentCore
  CLI is not installed
- **THEN** the item still runs: the invocation goes through the data plane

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

### Requirement: The agentcore backend resolves the deployed harness

The backend SHALL resolve the deployed harness's ARN from the project's own
record of its deployment — the stack the project deployed to exports the
harness's ARN, the way the AgentCore CLI's own invoke finds it — once per
run, caching it for every item, and sign with the region the project's
deployment targets record.

#### Scenario: The harness ARN is resolved once per run

- **WHEN** the run admits items one after another
- **THEN** the ARN is resolved from the project's deployment record for the
  first item, and every later item reuses the cached ARN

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

### Requirement: The agentcore item's log is the invocation's JSON

Each step's kept output SHALL be the invocation's JSON — the session, how
the agent's turn ended, its usage and latency, and the turn's transcript —
the shape the AgentCore CLI's own invoke renders. The item's kept log — the
one the work list API answers, as the work-workflows capability requires —
shows the steps' invocations' JSON in step order, where the item names a
workflow.

#### Scenario: The kept log is the invocation's JSON

- **WHEN** an item's invocation completes
- **THEN** the item's kept log carries the invocation's JSON: the session,
  how the agent's turn ended, its usage and latency, and the turn's
  transcript

#### Scenario: A workflow item's log shows each step's JSON in order

- **WHEN** a workflow item has run two steps under the agentcore backend
- **THEN** the item's kept log carries the first step's invocation's JSON
  followed by the second's

### Requirement: Stopping an agentcore item ends the local invocation

Stopping the item SHALL end the local invocation; the agent's turn, once the
service holds it, is not interrupted by it.

#### Scenario: Stopping an item ends the local invocation, not the harness's turn

- **WHEN** a running item is aborted under the agentcore backend
- **THEN** the local invocation is ended — the polite stop and the hard end
  alike — and the agent's turn, once the service holds it, is not interrupted
  by it

### Requirement: An agentcore failure fails the item alone

A resolution or invocation failure — the harness ARN unresolvable, the harness
unreachable, the project misconfigured — SHALL fail the item alone, naming the
item and the cause, the rest of the backlog going on.

#### Scenario: An invocation failure fails the item alone

- **WHEN** the harness ARN cannot be resolved, the harness is unreachable, or
  the invocation fails
- **THEN** the item is failed, naming the item and the cause, and the rest
  of the backlog goes on

### Requirement: The official agent image

Spinloop SHALL publish an image the docker backend's containers run from,
carrying opencode, Pi and strands' one-shot forms and the runtimes
they need, the `gh` CLI, and none of any operator's own harness configuration: a
container from it, before the docker backend mounts a launch's config in,
has no provider configured.

#### Scenario: The image carries no baked-in configuration

- **WHEN** a container starts from the official agent image with nothing
  else mounted in
- **THEN** the harnesses it carries have no provider configured

#### Scenario: gh is on the image

- **WHEN** a container starts from the official agent image
- **THEN** `gh` runs in it, for an item's instructions that want it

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

### Requirement: The harness named in factory.yaml

An explicit `--harness` flag SHALL win over a `harness` in the file.

The file MAY carry a `harness`, naming the harness the way `--harness`/`-H` does; an explicit `--harness` wins over it outright, and where neither says anything the harness is resolved the way it always has been (the `HARNESS` environment variable, then the stored preference, then the default).

#### Scenario: factory.yaml names the harness

- **WHEN** the operator runs the command with no `--harness` flag, and
  factory.yaml carries a `harness`
- **THEN** every item it admits runs against the harness factory.yaml
  names

#### Scenario: An explicit harness flag wins over factory.yaml's

- **WHEN** the operator runs the command with `--harness`, and
  factory.yaml also carries a `harness` naming a different one
- **THEN** every item it admits runs against the flag's harness

### Requirement: baseDir resolves item directories

The file MAY carry a `baseDir`: an item's own `dir`, where it is not already absolute, SHALL resolve against it rather than the directory the factory command happens to be started from; a relative `baseDir` itself resolves against `factory.yaml`'s own directory.

#### Scenario: factory.yaml's baseDir resolves a relative item dir

- **WHEN** factory.yaml carries a `baseDir`, and an admitted item's `dir`
  is relative
- **THEN** the item's directory is that `dir` resolved against `baseDir`,
  not the directory the factory command was started from

#### Scenario: baseDir does not affect an absolute item dir

- **WHEN** factory.yaml carries a `baseDir`, and an admitted item's `dir`
  is already absolute
- **THEN** the item's directory is that `dir`, unchanged

### Requirement: Environment entries and scripts in factory.yaml

The file MAY carry an `env` map, each entry added to every launch's environment, under both backends alike.
An entry naming the variable the resolved token is presented under SHALL be refused, naming it, before the command works an item.
The file MAY also carry `startup` and `shutdown`, each a multiline shell script — see "The startup and shutdown scripts".

#### Scenario: factory.yaml's env reaches the launch

- **WHEN** factory.yaml carries an `env` entry
- **THEN** every item's launch, under the bare or docker backend, carries
  that variable in its environment

#### Scenario: An env entry colliding with the token is refused

- **WHEN** factory.yaml's `env` names the same variable the resolved
  token is presented under
- **THEN** the command fails before it works an item, naming the variable

### Requirement: factory.yaml configures the agentcore backend

factory.yaml MAY carry a `dispatch-agentcore-project` field naming the
project directory the agentcore backend invokes, and a
`dispatch-agentcore-harness` field naming the harness to invoke — the way
`dispatch-image` configures the docker backend. An explicit
`--dispatch-agentcore-project` flag SHALL win over the file, and an explicit
`--dispatch-agentcore-harness` flag SHALL win over the file. The file MAY
carry `dispatch` naming the backend, exactly the way it does for `bare` and
`docker`.

#### Scenario: factory.yaml names the project and the harness

- **WHEN** the operator runs the command with no
  `--dispatch-agentcore-project` flag and no `--dispatch-agentcore-harness`
  flag, and factory.yaml carries both
- **THEN** every item it admits runs through the agentcore backend,
  invoking the harness factory.yaml names

#### Scenario: An explicit flag wins over the file

- **WHEN** the operator runs the command with
  `--dispatch-agentcore-project` or `--dispatch-agentcore-harness`, and
  factory.yaml also carries the same field
- **THEN** the flag's value is used

### Requirement: The startup and shutdown scripts

A `startup` script SHALL run before the harness, under the bare and docker
backends alike, in the item's own `workspace` subdirectory — the container's
`/item/workspace` for the docker backend — under the launch's full
environment — factory.yaml's `env` and everything the launch already sets. A
`startup` script that exits non-zero SHALL fail the item, naming the
script's failure, before the harness ever runs.

#### Scenario: Startup runs before the harness

- **WHEN** factory.yaml names a startup script and the run admits an item
- **THEN** the script runs before the harness, in the launch's environment

#### Scenario: A failing startup script fails the item

- **WHEN** the startup script exits non-zero
- **THEN** the item is failed, naming the script's failure, and the
  harness never runs

### Requirement: A `shutdown` script SHALL run once the

A `shutdown` script SHALL run once the harness has ended — a clean finish, a
failure, or an abort alike — provided a `startup` script ran at all, whether
or not that script itself succeeded: shutdown exists to tear down whatever
startup set up, which a failed startup may have partly done. Where the item
is aborted, the run's own answer to the abort SHALL wait for the shutdown
script the way it already waits for the harness itself, bound by the same
grace.

#### Scenario: Shutdown runs after a clean finish

- **WHEN** factory.yaml names a shutdown script and the harness ends on
  its own
- **THEN** the shutdown script runs before the item is recorded done or
  failed

#### Scenario: Shutdown runs after an abort

- **WHEN** factory.yaml names a shutdown script and a running item is
  aborted
- **THEN** the harness is stopped, the shutdown script then runs, and the
  abort is answered once it has, bound by the same grace the harness's own
  stop already has

### Requirement: Both scripts' output SHALL join the harness's

Both scripts' output SHALL join the harness's own in the item's kept log, in
the order they ran: startup's, then the harness's, then shutdown's.

#### Scenario: Shutdown runs even where startup failed

- **WHEN** factory.yaml names both scripts and startup exits non-zero
- **THEN** the shutdown script still runs before the item is recorded
  failed

#### Scenario: Script output joins the kept log

- **WHEN** factory.yaml names a startup or shutdown script
- **THEN** the script's own output is in the item's kept log, in the order
  it ran relative to the harness's own output

### Requirement: An item's own copy of its log

Once an admitted item's agent has ended — whatever the outcome — its kept
log SHALL also be carried into the item's own directory, under every backend
alike. This copy is not live: while the agent runs, the item's kept log
beside the items file is the one that streams; for a plain item the copy is
written once, after the agent ends. Where the item names a workflow, the
copy carries the workflow's output in step order, rewritten each time a
step's agent ends.

#### Scenario: The log is copied once the agent ends

- **WHEN** an admitted item naming no workflow's agent ends, under any
  backend
- **THEN** the item's own directory carries a copy of the item's kept log,
  matching it

#### Scenario: A workflow item's copy carries every finished step's output

- **WHEN** a workflow item's first step ends, under any backend
- **THEN** the item's own directory carries a copy of the item's kept log
  holding the first step's output, and after the second step ends the copy
  holds both steps' output in order

### Requirement: The concurrency the run works at

factory.yaml MAY carry a `concurrency` section: the pace the run works its
backlog at, declared in the run's own config, not the fleet file, because it
bounds work items, not nodes. The section MAY set a `total`, the most items
in flight at once, and a `tags` mapping from a tag to the most in-flight
items carrying it. `--concurrency` SHALL name the total and win over the
section's where both are given. Where neither declares a limit, the run
SHALL admit without a declared bound.

#### Scenario: factory.yaml declares the pace

- **WHEN** factory.yaml carries a `concurrency` total of two, and the run
  works a larger backlog
- **THEN** the run admits at most two items in flight at once

#### Scenario: The flag wins over the section

- **WHEN** the run is given `--concurrency 3`, and factory.yaml carries a
  `concurrency` total of two
- **THEN** the run admits at most three items in flight at once, and the
  section's per-tag limits, where it declares any, still bound the items
  carrying their tags

#### Scenario: A per-tag limit bounds its own items

- **WHEN** factory.yaml's `concurrency` sets a limit of two on `gpu=a100`,
  and two in-flight items carry it
- **THEN** a third item carrying it waits, while an item carrying no such
  tag may still be admitted

#### Scenario: No limit declared, no bounding

- **WHEN** neither the flag nor factory.yaml declares a limit
- **THEN** the run admits the backlog without a declared bound

#### Scenario: A limit that is not a positive whole number is refused

- **WHEN** factory.yaml's `concurrency` declares a total or a per-tag limit
  of zero, a negative number, or something that is not a whole number, or a
  tag key that is not a `key=value` pair
- **THEN** the command fails, naming the entry, before it works an item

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
