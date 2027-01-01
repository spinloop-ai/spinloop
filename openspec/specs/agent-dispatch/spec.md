# agent-dispatch Specification

## Purpose

How the factory runs an admitted item's harness process or custom AgentCore Runtime V2 agent: the backend
it chooses, and what each backend guarantees the agent and its isolation
from the host. A bare process on the factory's own host is one
backend; a docker container is another, with a stronger sandbox and a
remote host as later additions behind the same choice.

## Requirements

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

### Requirement: The custom AgentCore runtime backend

`agentcore` SHALL run each admitted item on the spinloop-deployed AgentCore Runtime V2 using the custom agent and its own tools. It SHALL use the runtime ARN, region and deployment target recorded by `spinloop factory deploy`, not a managed harness ARN.

#### Scenario: An item runs on the custom runtime
- **WHEN** the run admits an item under `agentcore`
- **THEN** the item runs on the deployed custom AgentCore Runtime V2 with its own agent loop and tools

#### Scenario: A missing runtime deployment fails before admission
- **WHEN** the custom runtime project has no recorded deployment
- **THEN** the command fails naming the project and the `factory deploy` fix before working an item

### Requirement: AgentCore target qualifiers are coherent

For dispatch and remote stop, the recorded default target SHALL map to AgentCore's
`DEFAULT` qualifier; a non-default recorded target SHALL be passed as the qualifier
only where supported and SHALL otherwise be explicitly refused. Neither operation
SHALL silently use `DEFAULT` when the recorded target is different.

#### Scenario: A recorded non-default target is not replaced by DEFAULT
- **WHEN** dispatch or remote stop uses a recorded non-default target that the AgentCore API cannot represent
- **THEN** the operation fails explicitly instead of invoking or stopping `DEFAULT`

### Requirement: AgentCore AWS calls use recorded identity

Invocation and stop AWS calls SHALL use the recorded identity and explicit bounded
deadlines.

#### Scenario: An AgentCore call uses its recorded bound
- **WHEN** dispatch or remote stop exceeds its explicit deadline
- **THEN** the operation fails with that deadline instead of using an unbounded call

### Requirement: Asynchronous admission and completion are durable

The backend SHALL acknowledge admission after recording the attempt and dispatch
intent, without waiting for the agent's final response. The factory API SHALL
commit the shared state. The factory SHALL observe that state rather than relying
on `InvokeHarness` or `after_invocation`.

#### Scenario: Admission returns before the agent finishes
- **WHEN** the custom runtime accepts an item
- **THEN** the factory records the attempt and returns admission while the agent continues

#### Scenario: Late completion cannot revive a removed item
- **WHEN** a completion arrives after the item's removal fence
- **THEN** the completion is ignored and the removed state remains authoritative

### Requirement: Runtime execution is claimed before work

Before workspace or agent work, the runtime SHALL obtain an execution claim through
`POST /v1/attempts/{attemptID}/start` with the attempt, claim, session and
idempotency key, and execute only after `started: true`; while running it SHALL
renew the claim through `/heartbeat`.

#### Scenario: The execution claim precedes workspace work
- **WHEN** a runtime process receives an attempt delivery
- **THEN** it obtains the durable execution claim before mirroring or synchronising a workspace

### Requirement: Runtime credentials use secret references

For credential delivery, the invocation payload SHALL carry only the factory API
secret reference and no raw credential; the runtime SHALL derive the attempt
credential in memory. The trusted control-plane configuration rules in
`factory-api` apply to this reference.

#### Scenario: The runtime derives its attempt credential
- **WHEN** the runtime receives the invocation payload
- **THEN** it uses only the secret reference and derives the credential in memory

### Requirement: Custom-runtime completion uses durable evidence

The runtime SHALL report completion, result and durable evidence through the
factory API; a successful custom-runtime completion SHALL carry the exact final
log location and immutable staged workspace location.

#### Scenario: Completion advances the durable item
- **WHEN** the runtime finishes an item or workflow step
- **THEN** the durable record carries the result and log location and the next workflow step can be admitted

### Requirement: Runtime execution has a durable owner

Each attempt SHALL carry an independent runtime execution state. The runtime
SHALL obtain an atomic execution claim through the factory API before workspace
mirror-in, agent execution or workspace synchronization. A duplicate delivery
SHALL NOT repeat those side effects.

#### Scenario: A duplicate runtime delivery cannot repeat workspace work
- **WHEN** the same attempt is delivered concurrently in another runtime process or after completion
- **THEN** the durable execution claim prevents another workspace mirror, agent run or workspace sync

### Requirement: Runtime start replay is idempotent

A same-key replay while the original attempt remains active SHALL return the
original decision without another execution or lease/revision renewal; a terminal
or fenced replay SHALL return `started: false` and SHALL NOT authorize another
execution.

#### Scenario: A same-key start replay does not renew the claim
- **WHEN** a runtime retries the original start with the same idempotency key while the original attempt remains active
- **THEN** it receives the original decision without another execution or lease/revision renewal

#### Scenario: A terminal start replay does not authorize execution
- **WHEN** a start delivery arrives after the attempt became terminal or fenced
- **THEN** it returns `started: false` without side effects or lease renewal, even if an earlier delivery used the same key

### Requirement: Attempt identity and API fencing

Each attempt SHALL carry a unique attempt ID, invocation and execution state and
a bounded lease/claim. The factory API SHALL accept start, heartbeat and completion
reports only when that identity and current claim match, subject to the API's
same-key and terminal-replay rules; the runtime SHALL NOT write state directly.
Abort and removal are factory-owned item operations, not attempt API routes.

#### Scenario: A new duplicate completion is ignored
- **WHEN** two new completions arrive for one attempt
- **THEN** only the completion matching the active attempt identity changes the record

#### Scenario: An identical terminal completion retry is idempotent
- **WHEN** the same completion body and idempotency key retry after the first transition committed, with no later fence or replacement
- **THEN** the recorded success is returned without another transition

#### Scenario: A terminal completion retry cannot bypass a later fence
- **WHEN** an abort, removal or replacement commits after the first completion but before its identical retry
- **THEN** the retry is refused and the fence remains authoritative

#### Scenario: An abort fences late completion
- **WHEN** an abort or removal precedes a new runtime completion
- **THEN** the new completion cannot overwrite the aborted or removed state

### Requirement: AgentCore remote stops remain fenced

For `agentcore`, a pending remote stop SHALL keep the abort marker and admission
fence until the recorded session stop and its conditional durable confirmation
commit.

#### Scenario: A terminal row does not clear a pending stop
- **WHEN** an attempt row is terminal while its remote-stop confirmation is still pending
- **THEN** recovery retains the fence and completes the recorded stop instead of returning early

### Requirement: Attempt recovery avoids duplicate execution

Recovery SHALL resume a claimed-but-never-invoked attempt with the same atomic
transition and persisted session, watch ambiguous invocations, recover final
transcripts, or fail expired claims without starting a duplicate.

#### Scenario: An interrupted attempt is recovered once
- **WHEN** a runtime attempt is interrupted before completion
- **THEN** recovery resumes or fails that attempt without starting a duplicate agent

### Requirement: Runtime completion transcripts follow upload

The runtime SHALL write a staged intent before the first workspace upload. After
a known successful upload, it SHALL write a post-upload staged intent and then the
final `succeeded` transcript with the exact attempt/claim, `logLocation` and
`workspaceLocation`. The runtime SHALL upload each workspace only to an immutable
attempt/claim-specific staging object and SHALL NOT write the canonical per-item
snapshot or current pointer.

#### Scenario: A pre-upload staged transcript is not successful recovery evidence
- **WHEN** recovery reads a staged intent written before the workspace upload
- **THEN** the runtime does not report successful completion and leaves reconciliation to the factory

#### Scenario: An ambiguous workspace upload remains fenced
- **WHEN** the runtime cannot determine whether the workspace upload succeeded
- **THEN** the upload is not retried or converted into an ordinary failure or success

### Requirement: Factory promotes workspace atomically

`workspaceCommitted: true` SHALL NOT be treated as proof of pointer promotion. The
factory SHALL validate the final transcript and exact log and staged workspace
locations, then promote that object to the item's current snapshot pointer in the
same conditional completion transaction as the attempt outcome. The runtime SHALL
NOT perform pointer promotion. Successful completion and recovery SHALL require
the final transcript and durable pointer commit.

#### Scenario: A transcript flag without a pointer commit is not success
- **WHEN** a final transcript names a staged object but the attempt was aborted before promotion
- **THEN** recovery refuses successful completion and leaves the abort fence authoritative

### Requirement: Failed completion evidence is not success

A failed completion MAY omit workspace or log objects when their writes failed and
SHALL NOT be treated as successful evidence.

#### Scenario: A failed completion need not invent evidence
- **WHEN** a failed attempt cannot write its workspace or log object
- **THEN** the completion may record the failure without those objects and is not successful recovery evidence

### Requirement: Workspace promotion remains fenced

The factory SHALL refuse promotion after abort, removal or replacement. A late
staging upload SHALL NOT overwrite the current snapshot.

#### Scenario: A late staging upload cannot replace newer work
- **WHEN** an aborted attempt finishes its staging upload after a newer attempt owns the item
- **THEN** the old object remains unreachable from the current snapshot pointer

### Requirement: Custom runtime configuration

`factory.yaml` and its flags SHALL configure the custom runtime project,
runtime name, model and gateway endpoint, `prompt`, workspace and
per-invocation limits. Managed harness configuration, including
`dispatch-agentcore-harness`, SHALL be refused as unknown rather than aliased;
`dispatch: agentcore` selects the custom runtime. The old `instructions`
configuration field and deployment flag SHALL NOT be accepted as aliases for
`prompt`.

#### Scenario: Custom runtime configuration is resolved
- **WHEN** the operator supplies the custom runtime project, name, model and gateway settings
- **THEN** deployment and dispatch use those values field by field

#### Scenario: The old configuration field is refused
- **WHEN** factory.yaml carries `instructions` instead of `prompt` for the custom runtime
- **THEN** the command fails naming the old field and the `prompt` replacement

#### Scenario: Managed configuration is not silently accepted
- **WHEN** factory.yaml carries removed managed harness configuration such as `dispatch-agentcore-harness`
- **THEN** the command fails naming the custom runtime configuration instead of invoking a managed harness

### Requirement: Successful custom-runtime logs have exact locations

For a successful custom-runtime attempt, the runtime SHALL write the attempt
transcript and result beneath the configured log prefix and record the exact S3
location in the final transcript with the exact attempt/claim.

#### Scenario: The runtime log remains available
- **WHEN** the custom runtime attempt ends
- **THEN** its transcript and result are available through the durable log API

### Requirement: Failed runtime transcripts remain recoverable

A failed transcript SHALL remain recoverable as a failure and MAY omit the log
object when its write failed.

#### Scenario: A failed runtime log does not invent an object
- **WHEN** a failed custom-runtime attempt cannot write its log object
- **THEN** recovery retains the failure without treating the missing object as success

### Requirement: Log locations are confined and exposed

Reads and recovery SHALL use the exact location only inside the configured bucket
and prefix, SHALL NOT fall back to arbitrary local files, and SHALL expose the logs
through the existing work-list log API.

#### Scenario: A log location outside the configured prefix is refused
- **WHEN** recovery reads an exact log location outside that prefix
- **THEN** the location is rejected rather than read

### Requirement: Runtime stop behaviour remains fenced until confirmation

Stopping an item SHALL request runtime-session termination where supported, obtain
a successful `StopRuntimeSession` response for the recorded session and commit the
conditional durable confirmation before releasing the admission fence, and fence
any late completion; it SHALL NOT assume the remote agent has stopped. A terminal
item row SHALL NOT bypass a pending stop. A claimed-but-never-invoked attempt needs
no remote stop.

#### Scenario: A local stop does not claim remote termination
- **WHEN** the factory stops an item while the runtime is still active
- **THEN** the stop is fenced and any later completion is handled by the attempt contract

### Requirement: Custom runtime stop intent is durable

For a custom runtime attempt, the abort SHALL persist its attempt/claim-scoped
remote-stop intent and abort marker before calling `StopRuntimeSession`. A pending
stop SHALL remain a durable admission fence even after the item state returns to
backlog, becomes terminal or is deleted.

#### Scenario: A pending remote stop survives recovery
- **WHEN** a factory restarts after writing abort intent but before stop confirmation
- **THEN** recovery reattaches the recorded session, retains the abort marker and admission fence, and does not invoke a replacement agent

### Requirement: Custom runtime stop confirmation retains fencing

Recovery SHALL reattach that stop without another runtime invocation and SHALL NOT
admit a replacement until both a successful remote stop response and its
conditional durable confirmation commit.

#### Scenario: A custom runtime stop is confirmed before replacement
- **WHEN** an abort requests a custom runtime session stop
- **THEN** the admission fence remains until `StopRuntimeSession` returns success and the conditional durable confirmation commits; an unconfirmed stop is retried without admitting a replacement

### Requirement: Custom runtime stop calls use recorded identity

Stop calls SHALL use the recorded runtime ARN, region and target qualifier with a
bounded deadline; the default target maps to `DEFAULT`, and an unsupported
non-default target SHALL be refused rather than replaced by `DEFAULT`.

#### Scenario: A stop call uses its recorded bound
- **WHEN** a stop call exceeds its explicit deadline
- **THEN** it fails with that deadline instead of making an unbounded request

### Requirement: Expiry requests stop confirmation

An expired ambiguous invocation SHALL request `StopRuntimeSession` rather than
polling forever or admitting work behind it.

#### Scenario: Expiry does not prove remote termination
- **WHEN** an ambiguous runtime session outlives its claim lease
- **THEN** the running factory requests `StopRuntimeSession` and retains the fence until a successful response and durable confirmation instead of polling forever or admitting work behind it

### Requirement: Deterministic steps use the dispatch environment

A workflow step with `run` SHALL execute through the selected dispatch backend
in the item's workspace, using the existing process, container, supervisor or
custom-runtime lifecycle, logs and stop fencing. Startup and shutdown scripts
SHALL apply where the backend applies them to agent steps.

#### Scenario: Bare shell steps use the host workspace
- **WHEN** a bare workflow step carries a multiline `run`
- **THEN** its commands run in the item's workspace with the metadata environment and lifecycle scripts, and stopping the step stops its process group

#### Scenario: Docker shell steps use the container workspace
- **WHEN** a Docker workflow step carries a multiline `run`
- **THEN** its commands run in the mounted container workspace with the metadata environment and lifecycle wrappers, and stopping the step stops the container

#### Scenario: Fargate shell steps use the supervisor
- **WHEN** a Fargate workflow step carries a multiline `run`
- **THEN** the supervisor executes the commands with the S3 workspace contract and durable logs, and aborts them through the ECS task lifecycle

#### Scenario: AgentCore shell steps use the custom runtime
- **WHEN** an AgentCore workflow step carries a multiline `run`
- **THEN** the custom runtime executes the commands in its staged workspace after the same execution claim and reports completion through the factory API

#### Scenario: An unisolated AgentCore runtime refuses a shell step
- **WHEN** the runtime is neither root nor able to create a Linux user/PID/mount namespace with `unshare` and drop its capabilities with `setpriv`
- **THEN** it refuses the step with redeploy/isolation guidance instead of executing a same-UID shell that could read supervisor credentials through `/proc` or reverse its mount protection

#### Scenario: A shell cannot replace the workspace root
- **WHEN** a shell step renames its workspace root or replaces it with a symbolic link
- **THEN** the backend refuses the workspace commit instead of reading or archiving a tree outside the staged workspace

### Requirement: Shell steps receive only non-secret metadata

Shell steps SHALL receive `SPINLOOP_WORKFLOW`, `SPINLOOP_STEP`,
`SPINLOOP_ITEM_ID`, `SPINLOOP_WORKSPACE`, `SPINLOOP_STEP_INDEX` (1-based),
`SPINLOOP_STEP_COUNT`, and `SPINLOOP_DISPATCH`. They SHALL NOT receive
credentials, tokens, AWS or factory secrets, harness configuration, or an
unfiltered factory or process environment.

#### Scenario: Workflow metadata is available to commands
- **WHEN** a shell step runs in workflow `release`, step `create-pr`, item `pr-1`, step 2 of 3, under Docker
- **THEN** the command environment carries the corresponding workflow, step, item, workspace, index, count and dispatch values

#### Scenario: Credentials are not forwarded
- **WHEN** the factory or backend environment contains provider, gateway, AWS or factory credentials
- **THEN** the shell step receives none of those values or an unfiltered copy of that environment

### Requirement: Context is materialised before every backend launch
For bare, Docker, and Fargate dispatch, the factory SHALL materialise selected context repositories under `.spinloop/context/` and skills under `.agents/skills/` in the attempt workspace after workspace mirror-in and before startup or harness execution. Retries and later workflow steps SHALL receive the selected context without syncing it back as user work.

#### Scenario: A bare harness sees the context
- **WHEN** a workflow item launches under the bare backend with selected context
- **THEN** the harness working directory contains the context repository and selected skills

#### Scenario: A container harness sees the same context
- **WHEN** a workflow item launches under Docker or Fargate with selected context
- **THEN** the mounted attempt workspace contains the same context before the harness starts

#### Scenario: A retry receives context again
- **WHEN** an attempt is retried after its workspace is mirrored
- **THEN** the selected context is materialised before startup or harness execution

### Requirement: Harness adapters load selected skills
Each supported one-shot harness SHALL load the selected agentskills.io skills from `.agents/skills/` through its supported discovery mechanism or an equivalent launch-scoped adapter. Prompt text alone SHALL NOT be the only skill delivery mechanism.

#### Scenario: Opencode receives skills
- **WHEN** an opencode launch selects a skill context item
- **THEN** the launch makes that skill available to opencode

#### Scenario: Pi receives skills
- **WHEN** a Pi launch selects a skill context item
- **THEN** the launch makes that skill available to Pi

#### Scenario: Strands receives skills
- **WHEN** a Strands launch selects a skill context item
- **THEN** the launch makes that skill available to the generated Strands agent

#### Scenario: Strands on Fargate receives skills
- **WHEN** a foreground or hosted Fargate Strands launch selects a skill context item
- **THEN** the launch supplies the workspace skill-discovery directory so the generated agent loads the selected skill

### Requirement: AgentCore receives context through its attempt workspace
AgentCore dispatch SHALL provide selected context as an attempt-scoped workspace bundle that the runtime extracts into its attempt workspace and SHALL NOT depend on the factory host's local Git cache. Hosted dispatch SHALL reattach staged assets during replay and invocation, and SHALL preserve that context through workflow recovery. The runtime SHALL load selected skills before invoking the agent.

#### Scenario: A remote runtime sees context repositories
- **WHEN** an AgentCore attempt selects a context repository
- **THEN** the runtime extracts that repository into its attempt workspace without using the factory host's Git cache

#### Scenario: A remote runtime loads skills
- **WHEN** an AgentCore attempt selects a skill context item
- **THEN** the runtime loads the skill before the agent invocation

### Requirement: Context failures do not silently launch without context
An unavailable or invalid selected context SHALL fail the affected attempt before startup or harness execution, naming the context ID and source. The launch SHALL NOT silently continue without the selected context.

#### Scenario: A context repository cannot be fetched
- **WHEN** a selected context repository cannot be fetched or cloned
- **THEN** the affected attempt fails before the harness starts, naming the context ID and source

#### Scenario: A selected skill is invalid
- **WHEN** a selected skill fails agentskills.io validation
- **THEN** the affected attempt fails before the harness starts, naming the skill and fault

#### Scenario: Other backlog items retain their failure policy
- **WHEN** one attempt fails because its context is unavailable
- **THEN** other items continue according to the existing backlog failure policy

### Requirement: Large foreground Fargate launches use an S3 reference
Foreground Fargate launches SHALL inline credential-free launch JSON while the complete ECS override fits 8192 characters. Larger launches SHALL require S3 workspace storage at the attempt-scoped launch key and a version 1 `SPINLOOP_FARGATE_LAUNCH_REF` carrying `bucket`, `prefix`, relative `key`, and SHA-256; the inline variable SHALL be empty. Small launches SHALL not upload, and ambiguous `RunTask` results SHALL NOT delete the object.

#### Scenario: A large valid context uses a small ECS reference
- **WHEN** a foreground launch with valid context makes its complete ECS override exceed 8192 characters
- **THEN** the exact credential-free launch JSON is stored at `<workspace-prefix>/attempts/<url.PathEscape(attemptID)>/launch.json` and the rebuilt ECS override carries only the hashed reference

#### Scenario: A small foreground launch remains inline
- **WHEN** a foreground launch's complete ECS override fits the limit
- **THEN** its launch JSON remains in `SPINLOOP_FARGATE_LAUNCH`, its reference override is empty, and no launch object is uploaded

### Requirement: Referenced Fargate launches are verified and bound
The supervisor SHALL fetch the exact referenced bytes, verify their SHA-256 digest, and reject attempt-key or workspace-destination mismatches before executing the harness.

#### Scenario: A referenced launch cannot be retargeted
- **WHEN** a reference names a different attempt key or workspace destination than the fetched launch
- **THEN** the supervisor refuses it before executing the harness
