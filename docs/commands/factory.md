# spinloop factory

Run a software factory. Give it a file of tasks and it works through them,
running a coding agent on each one. You control how many run at once and
which model each task uses.

```sh
spinloop factory
spinloop factory --gateway http://gateway.internal:4000
spinloop factory --gateway http://gateway.internal:4000 --items ./work.yaml
spinloop factory --fleet ./fleet.yaml -H pi
```

It runs in the foreground, the way [`spinloop gateway`](gateway.md) does: the
signal stops its agents and puts their items back in the backlog, none
lost, none run twice. A gateway that does not answer degrades the run with
a warning rather than ending it, unless `--gateway-patience` is outlasted.
An item that has ended is not run again on a restart.

The `agentcore` backend is asynchronous. The factory records a durable attempt,
its claim or lease and its dispatch intent before acknowledging admission. The
custom runtime accepts the invocation and continues in the background while the
factory waits for the attempt's durable completion. A clean interrupt or abort
writes a durable abort and remote-stop intent before cancelling the local wait.
If a remote session may be live, the factory calls `StopRuntimeSession` for the
recorded session and retains the abort marker and admission fence until a
successful stop response and the conditional durable confirmation commit.
Recovery reattaches that pending stop without another invocation; a new late
completion is fenced.

While it works, it serves the [work list API](#the-work-list-api) on its own
listener, the gateway's server pattern: an address and a token, and loopback
the bind that needs neither beyond the machine.

Where no `--gateway` is given, it reads the [fleet file](fleet.md), the one
`--fleet` or `SPINLOOP_FLEET` names, or `./fleet.yaml`, for the gateway's
address and the section's token variable, and nothing else: the gateway is the
run's only view of the fleet, and it does not hold a node token or an engine key. For
bare, Docker and Fargate, what the run holds is one credential, the gateway's
bearer token, from the environment variable `--token-env` names, or the
section's `tokenEnv` where the gateway comes from the file and no flag is given
(`OPENAI_API_KEY` by default); where the gateway comes from the file, the value
is read the way the file reads its secrets, the environment first, then the
`.env` beside it, and that token reaches each agent as its key. The custom
AgentCore runtime receives its gateway endpoint and credential configuration
through the custom runtime deployment; its execution role has scoped gateway
access, and no credential is written into the project or deployment package.

## The items file

A list of items, each with an id, the prompt its agent is given, its
own directory, and the model it runs against:

```yaml
- id: fix-the-parser
  prompt: fix the failing tests
  dir: ./parser
  model: qwen3-27b

- id: bump-the-deps
  prompt: run the dependency upgrade and resolve the breakages
  dir: ./
  model: qwen3-27b
  priority: 10          # optional; higher first
  tags:                 # optional; pacing labels the run's limits count
    - kind=batch
```

- **`id`**, unique in the file; the state and the per-item log are keyed by it.
  It must be a non-empty name without path separators or dot segments, so log
  and workspace keys cannot escape their directories.
- **`prompt`**, the task the agent is given, whole. Beside a
  `workflow`, the item's brief is appended to the first subsequent agent
  step; shell steps do not consume it.
- **`workflow`**, a local [workflow](#workflows-an-items-steps-in-order) name
  from workflows.yaml, or a qualified repository/path ID from the
  [workflow catalogue](workflow.md): a named sequence of agent or shell steps
  in the item's workspace. An item carries `prompt`, a `workflow`, or both.
  with both, the item's prompt is appended to the first subsequent agent
  step's own prompt; later agent steps carry their definitions alone, and
  shell steps run unchanged. An item with neither is a fault naming the item
  unless `factory.yaml` sets
  [`workflow.default`](#factoryyaml-environment-and-lifecycle-scripts). An item
  brief with no subsequent agent step is refused.
- **`dir`**, the item's own directory: everything the factory keeps
  about that item's launch lives under it (see [What it
  keeps](#what-it-keeps)). A missing directory fails that item and only that
  item; the rest of the backlog goes on. With `--create-item-dirs`, the
  factory creates a missing directory instead.
- **`model`**, the model the item's agent runs against, as the gateway
  serves it. The gateway routes by model, so the item names the one it
  wants, or names none and runs the run's default, factory.yaml's
  [`model:`](#factoryyaml-environment-and-lifecycle-scripts). An item
  and a run that together name no model fail at intake with
  `item … has no model`, naming both places to set it.
- **`priority`**, an integer, higher first; items of one rank go in file
  order.
- **`tags`**, `key=value` pairs, pure pacing labels: the run's
  [concurrency](#factoryyaml-environment-and-lifecycle-scripts) limits count
  the items carrying a tag against that tag's limit, and nothing else reads
  them. An item with no tags counts only against the total.

The file is re-read while the factory runs: a new item enters the
backlog, and an item dropped from the file keeps its recorded end. The old
item-level `instructions` field is refused rather than accepted as an alias
for `prompt`; back up and rewrite affected item and durable-state rows before
starting the new binary.

## Workflows: an item's steps in order

An item can be a named sequence of steps rather than one prompt, design,
then implementation, then review. [The workflows guide](../guides/workflows.md)
carries the per-step tags, the failure and resume semantics, and what a
workflow item keeps and shows; this section is the file's own format.

The definitions live in `workflows.yaml`, found beside the factory.yaml
the run read (or the items file, where there is no factory.yaml), or named
with `--workflows <path>`, and the file is that map itself: a workflow
name to an ordered list of steps. Every step carries exactly one of `prompt`
or `run`:

```yaml
design-build:
  - name: prepare
    run: |
      set -eu
      printf 'starting step %s of %s\n' \
        "$SPINLOOP_STEP_INDEX" "$SPINLOOP_STEP_COUNT"
      printf 'ready\n' > SETUP.txt
  - name: design
    prompt: Use SETUP.txt and design the thing; write the design to DESIGN.md.
  - name: implement
    prompt: Implement the design in DESIGN.md.
    tags: [gpu=a100]
  - name: review
    prompt: Review the implementation against the design.
```

- **`name`**, the step's name: unique within the workflow, and safe as a
  file name, since the step's output is kept under it.
- **`prompt`**, the task that step's agent is given, whole.
- **`run`**, a multiline command executed with POSIX `/bin/sh -c` in the
  step workspace instead of an agent prompt. It does not launch a harness or
  make an inference request.
- **`tags`**, optional `key=value` pairs, the way an item's are: a step
  that declares them is paced, for its own run, under the limits carrying
  them; a step that declares none is paced on the item's own `tags`.

A step with neither input, both inputs, or the old `instructions` field is
refused before work. The old field is not an alias: rename it to `prompt`, or
use `run` for a shell step.

An item references a workflow by name, in place of its own prompt:

```yaml
- id: add-retry
  workflow: design-build
  dir: ./parser
```

A `workflow` value can instead be a qualified repository/path ID such as
`spinloop-ai/spinloop-workflows/design-build-review` or
`git@github.com:another-org/some-workflows/some-workflow`. The factory resolves
it through the same cache as [`spinloop workflow`](workflow.md), fetching a
missing workflow when needed. The [workflows guide](../guides/workflows.md#repository-backed-workflow-ids)
has both forms.

Each agent step runs as its own one-shot invocation, its own launch, its own
session, its own kept log, in the item's own workspace, in the workflow's
order. A `run` step executes its commands in that same workspace and keeps its
own log without a harness or inference. The item's
[workspace store](#the-workspace-store) is the handoff between steps: each
step begins from exactly the files the steps before it ended cleanly with, a
failed or aborted attempt contributes nothing to what comes after, and no
conversation or command output is carried into the next prompt. The item
counts against the run's concurrency limits only while a step is in flight,
and is paced on the step's effective tags, its own where it declares them,
the item's otherwise.

A failed step fails the item, naming the step and the reason; the steps
after it never run, and the failure is noted in the item's log.
[`work retry`](work.md#retrying-a-failed-item) resumes at the failed step:
the steps before it stand done, and the completed steps are not run twice.
For bare, Docker and Fargate, a clean interrupt. Ctrl-C, `work abort`, puts
the item back in the backlog at its in-flight step; a restart finding a
workflow item recorded `running` resumes it at its first step not done, noting
the resumption in the item's log, rather than recording it failed. For
`agentcore`, the interrupt or abort writes a durable abort and remote-stop
intent before cancelling the local wait. Ambiguous or live sessions are requested
to stop with `StopRuntimeSession`; the abort marker and admission fence remain
until a successful stop response and the conditional durable confirmation commit.
Recovery reattaches a pending stop without invoking another agent, and a new late
completion cannot overwrite the aborted state.

Local definitions are read once when the command starts and held for the run:
an item naming a workflow workflows.yaml does not define fails the command
before it works an item, naming the item and the name; an item gained
mid-run naming one fails alone when it is admitted, the rest of the backlog
going on. A qualified repository/path ID is resolved through the workflow
cache at startup or admission; an unavailable remote workflow fails naming
the item, its ID, and `spinloop workflow pull`. Where the file or a resolved
definition changes an item's workflow under a record that holds step progress,
the item is failed on the next admission, naming the change.

## What it keeps

Beside the items file:

```
work.yaml            the items
work.yaml.state.json the record: one entry per item that is running or has ended
work.yaml.lock       what keeps a second factory off the file
work.yaml.logs/      one log per item: its launch's output, and the run's own
                     notes about the item; a workflow item's steps stand under
                     work.yaml.logs/<id>/, one log per step
work.yaml.aborts/    the abort markers left beside the file, while they stand
```

The run notes every state change it makes to an item in its log, as a line
prefixed `spinloop: `, stamped with a timestamp, and naming the item, so it
interleaves with the launch's own output, is never mistaken for it, and reads
as the item's own even where only a copy of the log survives: `running
against <model>` (where a launch that runs under a session also carries the
session ID it ran under. See [How an item runs](#how-an-item-runs)),
`failed to launch: <cause>`, `done` or `failed: <why>`,
`aborted`/`retried`/`interrupted, back in the backlog`. For bare, Docker and
Fargate, the recovery's own line records where a crashed run's left-running
item is recorded failed, or, for a workflow item, resumed: `resumed at step
<step>: <the interruption>`. For `agentcore`, the notes also carry the attempt
ID and the durable completion or failure, with its S3 log location where one was
written. A workflow
item's notes name the step they are about: `step "<name>" running against
<model>`, `step "<name>" done`, `step "<name>" failed: <why>`. The notes are
best-effort: one that cannot be written is carried in the run's own log and
changes nothing about the item.

And inside each item's own directory (`dir` in the items file):

```
<dir>/workspace/        the attempt's local scratch; the custom runtime uses its own workspace
<dir>/workspace-store/  under the local workspace store: the durable half, while it stands
<dir>/relocated-<stamp>/ where a clean start's pre-existing files were moved aside
<dir>/config/           under --dispatch docker/fargate: one item's scoped config, while it runs
<dir>/log               a second copy of the item's kept output, written once the step ends
```

`workspace/` is the attempt's scratch, and it is disposable: every attempt
begins by wiping it and mirroring the item's durable
[workspace store](#the-workspace-store) into it exactly, what earlier steps
left comes back into it, what a failed attempt littered does not. The step
(and the docker container, which mounts it) works that scratch; only an
attempt that ends cleanly syncs it back. Under `--dispatch agentcore` the
step works the custom runtime's own workspace, not this directory, but the
local scratch is created too so the item's directory always holds the same
shape; the operator's own files elsewhere in `dir` are left alone.
`config/` only appears under the docker and fargate backends, and only while
the item runs. For bare, Docker and Fargate, `log` is a static copy, not a live
one: `work logs`/the work list API read the canonical copy beside the items
file, which streams while the step runs; `<dir>/log` is written once the step
ends, so the item's own directory carries everything about its launch on its
own. For `agentcore`, the canonical transcript and result, and any exact log
location, are in S3; a failed attempt may have no object when its write failed.
The work-list log API reads those durable objects; any local `<dir>/log` is a
static copy, not a live stream. The run's state-change notes go to the
canonical durable log always, and to `<dir>/log` too where it already stands,
so the two stay in step. `work remove` takes `config/`, `log` and the local
store's `workspace-store/` out with the item's kept output, `workspace/` and
the `relocated-` directories are left alone, since they can hold real output an
operator wants to keep.

The state holds each item's `running`/`done`/`failed` record, the reason a
failed one failed, and an item with no entry is in the backlog. A workflow
item's record also carries its steps: the step it is on, and each step's state
and times. For `agentcore`, each item or workflow step also carries a unique
attempt ID, runtime session, claim or lease, dispatch state and timestamps.

For bare, Docker and Fargate, a run that ends in a crash leaves its in-flight
items recorded `running`; the next start for the same file records plain items
`failed`, naming the interruption, and does not run them again, and resumes a
workflow item at its first step not done, noting the resumption in the item's
log. A plain item whose record names the session it launched under names it
too: *the factory stopped while it was running, its agent may still be working
session `<id>`*, so you know where an agent may be working unwatched. A clean
interrupt does the re-queueing itself: a plain item simply loses its record,
and a workflow item goes back to the backlog at its in-flight step, the steps
before it standing done.

For `agentcore`, recovery reads the durable attempt identity after a factory or
runtime process ends. It resumes or fails the recorded attempt according to
that record, without starting a second agent while the original attempt or its
claim remains active. Completion is conditional on the attempt ID and current
claim; a duplicate, stale or late completion cannot revive a removed item or
overwrite an aborted or newer attempt. Abort and removal are factory-owned item
operations, not attempt API routes. For `agentcore`, a pending remote stop keeps
the abort marker and admission fence until a successful `StopRuntimeSession`
response for the recorded session and the conditional confirmation commit; a
delayed dispatch for an attempt already running or completed cannot start a
second agent.

One factory per items file: a second one for the same file is refused,
naming the holder.

Where the [state](#where-the-work-stands-the-state-section) is
shared, none of these files exist: the backlog, the record, the abort
asks, asynchronous attempt records and the single-writer contract stand in one
namespace of a DynamoDB table, and the logs are mirrored to S3 as they are
written. The custom runtime writes its transcript and result to S3, records an
exact log location where one was written, and reports completion through the
factory API; it never writes DynamoDB state directly.

## Where the work stands: the `state:` section

By default a factory's durable state is the [files beside the items
file](#what-it-keeps), and the run is tied to the machine that holds
them. The `state:` section of `factory.yaml` puts that state
somewhere the process does not own, so a factory can die, be killed,
restarted, moved to another machine, and the next run picks the work up
with the same eyes. The section's axes are independent; the section's
absence is the whole story today, byte for byte.

```yaml
state:
  store: dynamodb           # file (default) | dynamodb
  table: spinloop-state  # required with dynamodb
  namespace: nightly-sweep  # required with dynamodb: the work's name
  logs-bucket: my-factory-logs
  logs-prefix: factory-logs # default
  scratch: /var/tmp/factory # default: a namespace-named temp directory
```

With `store: dynamodb` the backlog, the per-item records, the abort asks
and the single-writer lease all stand in one namespace of one table:
items as rows the items-file grammar governs, in `pos` order; records as
whole JSON documents, session id included; aborts as rows the run
consumes. For `agentcore`, the records also carry the attempt ID, runtime
session, claim or lease, dispatch state and timestamps. The lease replaces
the pid lock as the thing a second factory is refused by: the run heartbeats
it every pass (30 seconds at a time), a second opener is refused naming its
holder, and a run that loses the lease stops admitting work and ends, naming
whoever took it. A lease its holder crashed away lapses in those 30 seconds
and is simply taken by the next open; a clean end gives it back at once.

The `namespace` names the work, not the machine: the same namespace
opened from any machine that can reach the table is the same backlog.
its items, its records, its logs. The items-file path stays machine-local.
For `agentcore`, this shared DynamoDB namespace is the durable attempt store:
the factory commits the attempt identity, claim or lease and dispatch intent
before acknowledging admission. For credential delivery, the invocation payload
carries the factory API address and only the deployment secret reference
(`factoryApiSecretArn`), never a raw credential. The factory persists the attempt
credential's hash and reference; the runtime reads
the referenced secret and derives the raw attempt-scoped HMAC credential in
memory for `/start`, `/heartbeat` and `/completion`. The API authenticates the
caller, checks the attempt identity and active claim, and commits the result and
any durable evidence in a conditional transaction. The runtime has no direct
DynamoDB state-table access.

The control plane is trusted. Deployment environment values take precedence over
payload compatibility fields; payload values are fallbacks for older deployments.
The runtime does not perform invocation-specific endpoint, ARN or destination-conflict
validation. S3 confinement, credential redaction and durable attempt fencing still
apply to runtime writes and agent output.

The logs stay files for the agent's launcher, under `scratch`; every
state save mirrors to `s3://logs-bucket/logs-prefix/` the logs whose
size or mtime moved, one object per log. Reads fall back to the mirror
where the local scratch never held the log, and appends pull the
durable copy down before writing onto it, so a fresh host continues an
item's log, notes and all, rather than replacing words it never saw.
For bare, Docker and Fargate, without `logs-bucket` the logs live in scratch
alone. The custom AgentCore runtime writes its transcript and result to S3 and
records a durable log location where one was written; the existing work-list log
API exposes that output.

The foreground factory creates nothing. The table, partition key `ns`, sort key
`k`, both strings, and the bucket, with read-write grants for the
run's identity, are the operator's to stand up; a startup that cannot
reach either fails naming it and the fix. The custom runtime's execution role
receives only the S3, factory API and gateway access it needs, not direct
DynamoDB state-table access. `spinloop factory bootstrap` and `factory deploy`
are the exceptions: bootstrap provisions the hosted stack's shared resources,
and deploy starts the selected Fargate supervisors or AgentCore dispatcher. An interrupted local item's recovery works the same
either way, and names the session its agent may still be working where the
record carries one: the contract is that nothing is lost and the work resumes
at its durable boundaries, the workflow steps, not that a dead process's
agent gets watched again. An interrupted `agentcore` attempt instead follows
its durable attempt record and is recovered once, without a duplicate agent
while its claim remains active.

The banner says what you are running: `Working
dynamodb://<table>/<namespace> against <gateway>`, with `Logs mirror to
s3://...` where a bucket stands. Everything else, the work list API,
`spinloop work`, retries, aborts, workflows, is unchanged: where the
work stands is the run's own affair.

## Hosted factory and custom runtime lifecycle on AWS

The foreground `spinloop factory` work loop is unchanged. Its lifecycle
subcommands own the hosted form and the custom AgentCore Runtime V2:

```sh
spinloop factory init myproject       # create the named project and configuration
spinloop factory bootstrap            # provision infrastructure and print the API URL
spinloop factory deploy               # deploy the selected runtime and dispatcher
spinloop factory status               # hosted + custom runtime diagnostics
spinloop factory destroy              # remove hosted compute, retain durable state
```

`factory init <project-name>` creates an empty AgentCore project through the
AgentCore CLI and writes `factory.yaml` and `workflows.yaml`. Existing projects
and configuration files are refused unless `--overwrite` is supplied; overwrite
replaces only the local scaffold and never deletes deployed AWS resources. The
old `--force` flag is not accepted. If `factory deploy` names a missing or
incomplete project, it suggests `spinloop factory init <project-name>` rather
than creating the project itself.

`factory bootstrap` provisions the hosted API, DynamoDB table/outbox/stream,
S3 logs, networking and the dispatcher selected by `dispatch`. It prints the
public Function URL and does **not** require `agentcore/spinloop-runtime.json`,
a deployed custom runtime, or a `work.yaml`; an empty backlog is staged when the
items file is absent. It never invokes the custom runtime or completes work.
Use `--dry-run` to review the plan without AWS changes, or `--yes` to skip the
confirmation prompt.

For `dispatch: agentcore`, `factory deploy` requires that bootstrap phase. It
reads the bootstrapped Function URL first, runs the existing custom Runtime V2
build/deploy flow with that URL as the factory API, then stages the sanitized
`agentcore/spinloop-runtime.json` and configures the dispatcher with non-secret
runtime identity, region, target, qualifier, factory API URL and secret
reference. Runtime deployment failure leaves the bootstrapped infrastructure
and last good metadata available for diagnosis and retry. Fargate retains its
existing supervisor deployment path. `factory status` combines hosted
diagnostics with the custom runtime's live and local facts; if live runtime
status is unavailable, the reason is noted and local facts are still printed.
No command prints bearer tokens or secret values.

Deployment writes the generated application under `app/<runtime>/`, including
a spinloop-managed `spinloop.config.json` carrying non-secret deployment
values and secret references. The validated loader reads that file relative
to the application. Explicit deployment environment values take precedence
over file values; legacy invocation fields are fallbacks only when both
deployment sources omit an optional setting. Credential values are never
written to the configuration, and a hand-written or locally modified
generated configuration is refused rather than overwritten.

The custom runtime's top-level `factory.yaml` field is `prompt`, and the
override is `spinloop factory deploy --prompt`. The old `instructions` field
and `--instructions` flag are refused, not accepted as aliases.

The hosted configuration is deliberately explicit and accepts `dispatch:
fargate` or `dispatch: agentcore`:

```yaml
dispatch: agentcore # or fargate
state:
  store: dynamodb
  table: spinloop-factory
  namespace: nightly-sweep
  logs-bucket: my-factory-logs
workspace:
  store: s3
  bucket: my-factory-workspaces
```

Deployment validates this shape before changing AWS, prints a plan, and stages
the API binary, items, workflows and sanitized configuration without secret
values. Qualified item and default workflows reachable from the authored backlog
are captured in a sanitized `workflows-resolved.json` sidecar. The staged
authored `workflows.yaml` retains only local names; unused qualified entries are
omitted from both files. Hosted loading consults the staged resolver for every
qualified reference without fetching Git on a cold start, and equivalent aliases
must agree. A missing sidecar or late reference fails closed with redeployment
guidance. Dry-run and declined plans do not resolve or fetch repository
workflows. Credential-bearing workflow coordinates and URL query or fragment
components are refused without echoing their values, including errors from durable,
staged, API, and outbox validation. When `context.yaml` is present, deploy also stages
a resolved `context-manifest.json` and immutable per-item working-tree assets
beneath `config/context-assets/`; hosted API, Fargate supervisors and the
AgentCore dispatcher use those assets, not the operator's Git cache or ambient
repository credentials. Binary, existing runtime metadata, context, source-file,
and decoded-secret validation and resolved-workflow preparation finish before
runtime deployment or workspace/log access probes. Dangling or non-regular input
links are refused. YAML aliases are expanded where safe within fixed budgets,
hosted workflow aliases and merge keys are rejected, multiple authored YAML
documents and duplicate keys (including aliased and numeric/string collisions) are
refused, and malformed or normalized-alias structured input is rejected. Secrets in executable identity fields stop
deployment rather than being rewritten. The supervisor image
keeps `/var/task/config` root-owned and read-only. Missing sources and invalid
selected paths fail before runtime deployment, probes, secret creation or CDK
changes. `state.logs-bucket` is required so retained logs keep a stable name.
A real deploy also needs a remotely reachable `--gateway` and its token (through
`--gateway-token` or `--token-env`); loopback gateways are refused because a
hosted dispatcher cannot use the factory host's loopback. The CDK account must
already be bootstrapped. For Fargate, use `--supervisor-image` to select an
existing supervisor image, or let deploy stage the linux/arm64 image from this
binary. AgentCore does not require a supervisor image, Docker, or Fargate VPC
outputs.

The stack provides a stateless API Lambda, an internal IAM-invoked attempt
recovery Lambda, DynamoDB table and outbox, S3 logs, an encrypted EventBridge
Pipe DLQ, and either one-shot ECS Fargate supervisors in private subnets or an
AgentCore dispatcher Lambda, according to `dispatch`. Compatible retained tables and log buckets are imported after
live shape/access checks; incompatible resources are refused rather than
replaced. A fresh deploy that finds pre-existing state resources must pass
`--adopt-existing` explicitly; fresh adoption also requires table encryption
to remain enabled and an S3-managed encrypted log bucket with all
public-access blocks and an SSL-deny policy. Customer-managed KMS keys on the
log bucket are refused; a DynamoDB table using a customer-managed KMS key
instead requires the operator to grant the hosted roles access to that key.
Redeploying the same stack is checked against its live outputs. The API token
and, for Fargate only, the supervisor environment live in namespace-scoped
Secrets Manager objects, and CDK receives only their ARNs. AgentCore bootstrap
does not create an unused supervisor environment secret.
Failures before CDK deploy is attempted roll back only newly created secrets;
once CDK deploy is attempted, secrets are retained for diagnosis and retry.
For Fargate, the harness child does not inherit AWS task-role credential or ECS metadata
variables, factory secret ARN variables or supervisor entrypoint variables;
EC2 metadata credential lookup is disabled, and the harness uses the rendered
gateway provider configuration. A fresh deploy, including `--dry-run`, requires
`--adopt-existing` for unrelated pre-existing state resources. An ordinary
redeploy updates the stack's managed table and bucket in place rather than
importing them. Gateway URLs must not contain userinfo, a query string or a
fragment. The API reads durable state on each request and idempotently seeds only missing
staged backlog/outbox rows after bearer authentication; it does not wrap the
foreground in-memory `WorkList`, take the foreground lease or start a local run
loop. Accepted mutations return `202 Accepted`, meaning the durable change was
committed, not that a step has finished. A removal also commits its durable
removal fence, so a late dispatch cannot start a harness for the removed item.

DynamoDB Streams is the fast dispatch path. The pipe passes only the attempt ID;
the selected dispatcher reads the full outbox row from DynamoDB. For Fargate,
each supervisor mirrors the S3 workspace in, runs the harness, and syncs it back
only after a clean attempt, avoiding ECS's container override size limit. For
AgentCore, the dispatcher conditionally claims the invocation before calling
`InvokeAgentRuntime`, using the recorded runtime identity and secret references;
the API remains the only runtime state-transition boundary. Invoke and stop
permissions cover both the base runtime and its exact qualified runtime-endpoint
resource. On lease expiry, and when a terminal duplicate is missing its
workflow child, the dispatcher calls the internal recovery Lambda with only
attempt, claim and revision identity; that factory-side function reads the final
S3 transcript, commits recovery or hosted workflow admission, and checks the
result against fresh durable state before acknowledgement. The dispatcher itself
has no S3 or Secrets Manager access. Its bounded Lambda timeout allows
invocation-call renewal and the durable returned marker. Hosted workflow
attempts write distinct `<item>/<step>/<attempt>.log` objects and a legacy
latest-step view; the log endpoint assembles canonical and attempt output in
step and attempt order, including output from a step that is pending again after
an abort or retry. SIGTERM leaves the running record, session and workflow
progress for the existing interrupted-item recovery instead of recording a
normal failure. For Fargate, an abort completes only after ECS reports the target
`STOPPED`; a `StopTask` response alone is not proof of termination. The outbox
remains the durable record because stream retention is limited;
[GitHub #362](https://github.com/spinloop-ai/spinloop/issues/362) tracks
reconciliation of missing or stale dispatches. Destroy validates the live
backend before stopping the dispatch pipe, then drains every identified Fargate
or AgentCore backend. AgentCore draining writes a namespace fence that refuses
new hosted admissions and abort requests, re-reads each abort, drains residual
abort controls, and requires clean final attempt/control scans. A successful
AgentCore deploy clears the fence; bootstrap and failed deploys leave it in
place. Destroy removes hosted compute and deploy-time secrets only after that
quiescence, and retains
the DynamoDB table, S3 log bucket and workspace snapshots by default. The shared
custom runtime is not deleted. Cleanup is retryable when the stack is already
absent or secret deletion previously failed; it does not skip an empty namespace. See the [maintainer architecture
note](../maintainer/factory-cloud-architecture.md) for the component and recovery
diagram.

## The work list API


The work list, every item the items file carries, joined with the run's
record for it, is queryable and mutable over HTTP while the run works, so a
client can watch the backlog move and act on it without touching the file. The
run and the API are one pair of hands on the same state: a change the API
accepts reaches the run on its next pass, and a pass the run takes shows in the
list before it returns.

```
Working work.yaml against http://gateway.internal:4000: 4 items in the backlog
Work list on 127.0.0.1:4010

a   backlog  qwen3-27b    -           -                     -
b   running  qwen3-27b    -           2026-09-14T10:00:00Z  -
c   done     qwen3-27b    -           2026-09-14T09:00:00Z  2026-09-14T09:30:00Z
d   running  qwen3-27b    implement   2026-09-14T10:00:00Z  -
```

After the banner, the startup output is the work list itself, the run's own
view of the items at that moment, the same list
[`spinloop work list`](work.md#listing-the-work) reads from the API, in the
same form: a table on a terminal, plain tab-separated lines otherwise. An
item a prior run recorded `done`, `failed` or `running` before this restart
shows in that state, not `backlog`.

| Path | Meaning |
| ---- | ------- |
| `GET /health` | That the factory is up, and whether the gateway is answering: `{"ok":true,"gateway":"ok"}` when it is, or `{"ok":true,"gateway":"down","gatewayDownSince":"<RFC3339>"}` while the run waits out an outage. It touches no file and no work on purpose, it is how you tell the factory down from the fleet down, or merely degraded. The gateway fields are the foreground listener's; the hosted Function URL answers `{"ok":true}` only. |
| `GET /v1/items` | The work list: every item the file carries, in the file's order, each with its record, the item's fields, its `backlog`/`running`/`done`/`failed` state, the model it runs against, when it started and ended, and the reason a failed one failed. A workflow item's view also carries its `workflow`, the `step` it is on, and its `steps`, each one's name, state and times. An item with no record is `backlog`. |
| `GET /v1/items/{id}/log` | The item's kept output, as it was kept, the launch's own, plus the run's `spinloop: `-prefixed state notes. An item that wrote none is answered as having none (`"log": null`), not as a fault. For `agentcore`, this includes the custom runtime's durable S3 transcript and result. |
| `POST /v1/attempts/{attemptID}/start` | Authenticated atomic execution claim using the attempt ID, claim, session ID and `Idempotency-Key`. The first eligible claim returns `202` with `started: true`; a retry with the same key while the original attempt remains active returns the original decision without another execution or lease/revision renewal. A different delivery, or a terminal, aborted, removed, expired or fenced attempt, returns `started: false` without workspace, agent, log or completion side effects or lease renewal; a terminal or fenced replay never authorizes another execution. Unknown attempts return `404`; invalid credentials `401`/`403`; mismatched identity `409`. |
| `POST /v1/attempts/{attemptID}/heartbeat` | Authenticated current-claim lease renewal. A valid heartbeat returns `202 Accepted`; a stale claim returns `409`, and an unknown attempt returns `404`. It does not complete the attempt or change its invocation state. |
| `POST /v1/attempts/{attemptID}/completion` | The custom runtime's terminal attempt status and result, with durable evidence. A new transition requires an active attempt and current claim and returns `202 Accepted`; a stale or replaced attempt returns `409` without changing state, and an unknown attempt returns `404`. An identical retry of an already recorded completion returns the recorded success only while no abort, removal or replacement fence has since committed and no newer dispatch attempt owns the item; otherwise it is refused. A new completion after abort or removal is refused. Successful completion evidence includes the exact final log and immutable staged workspace locations; a failed completion may omit those objects when their writes failed. |
| `POST /v1/items` | Add an item to the file and the backlog: the file's validation on its fields, and the file stays a valid items file after the write. An add naming a workflow is refused a `400`: workflow items enter through the items file, the add path carries plain items. |
| `DELETE /v1/items/{id}` | Take an item out of the work list. Foreground removal takes the items file, its record and its kept output; hosted removal takes the durable item/record and S3 output and commits a removal fence. A removal fence prevents a late runtime completion from reviving the item. |
| `POST /v1/items/{id}/abort` | Stop a running item and put it back in the backlog where the run admits it again on a later pass. Bare, Docker and Fargate use the polite signal, grace and hard end. For `agentcore`, abort first commits the attempt/claim-scoped abort and remote-stop intent. If a remote session may be live, the factory calls `StopRuntimeSession` for the recorded session and retains the abort marker and admission fence until a successful stop response and the conditional durable confirmation commit. Recovery reattaches the pending stop without another invocation; claimed-but-never-invoked attempts need no remote stop. A new late completion remains fenced; an identical retry follows the completion idempotency rule. |
| `POST /v1/items/{id}/retry` | Put a failed item back in the backlog: its record is removed, so the run admits it again on a later pass. A workflow item's record stands instead, its failed step pending again and the steps before it standing done, the retry resumes at the failed step. The items file is unchanged and the failed attempt's output stays until the new attempt writes over it. |
| `POST /v1/items/{id}/priority` | Set the item's priority: the number the request carries, re-written into the items file with the run's view of every other item unchanged, and carried by the view too, so the loop's next admission pass reads the item at the rank the request set. |
| Any other path or method | A `404` naming the paths the API serves. |

A plain-item add uses the items file's grammar in JSON, including `prompt`:

```json
{"id":"fix-parser","prompt":"fix the failing tests","dir":"./parser","model":"qwen3-27b"}
```

The old `instructions` JSON field is refused rather than aliased to `prompt`.
Workflow definitions use `prompt` or `run` in `workflows.yaml`; the add path
does not accept a workflow item.

The hosted Function URL serves the item operations above, including
`DELETE /v1/items/{id}`. Its accepted add, remove, abort, retry and priority
mutations return `202 Accepted` after the durable item/state change and its
outbox record or removal fence commit; the response does not mean an agent has
started or finished. Hosted removal changes DynamoDB and S3 durable state and
does not delete machine-local files. The foreground listener keeps its existing
`201`/`200` responses and `DELETE` behaviour. The start, heartbeat and completion
routes are the factory-API boundary for `agentcore` dispatch, not item-abort
routes. Hosted dispatch is selected explicitly by `dispatch: fargate` or
`dispatch: agentcore`; these routes do not independently enable a backend.

A transient completion API failure leaves the durable attempt available for the
runtime or factory to retry. The runtime retries the same body and idempotency
key after a lost response, within an independent bounded deadline, without
starting the agent again; recovery likewise does not duplicate an active attempt.

The mutations refuse rather than force:

- An **add** is refused a `400` where the item's fields fail the file's
  validation; a `409` where the file already carries the id, naming it, or
  the state records it ended, `done` or `failed`, naming the record.
- A **remove** is refused a `409` where the item is running, naming it and
  the abort that goes first, and a `404` where the items file or durable
  backlog does not carry the id, naming it.
- An **abort** is refused a `409` where the item is not running, naming the
  item and its state, where multiple dispatch attempts are still active
  (pending, running, claiming or aborting), or where the file does not carry
  the id, naming it. A refused ambiguous abort
  does not stop a task, consume its marker or start a replacement behind the
  other attempt.
- A **retry** is refused a `409` where the item is not failed, naming the
  item and its state, and a `404` where the file does not carry the id,
  naming it.
- A **priority** is refused a `404` where the file does not carry the id,
  naming it. An item the file carries is answered regardless of its state.
  the priority is the item's own field, and the admission sort reads it
  wherever the item is backlog again.

### The API's token

Callers present the API's token as a bearer token on every request,
`/health` included, a wrong or missing one is a `401`. The token comes from
one of four places, the same rules the
[daemon's](serve.md#the-control-api-and-spinloop-daemon) token follows.
but over the work list API's own environment variable, not the daemon's.
and giving two of the flags at once is an error rather than a silent
precedence:

| Source | Notes |
| ------ | ----- |
| `--api-token-file <path>` | The file's contents, trimmed. |
| `--api-token <value>` | The token itself, readable by every local user through `ps`, like the daemon's. |
| `SPINLOOP_WORK_API_TOKEN` | The environment, the API's own variable; the daemon's `SPINLOOP_API_TOKEN` and the gateway's `SPINLOOP_GATEWAY_API_TOKEN` are not sources of it. |
| the `.env` beside `factory.yaml` | The same variable, filled only where the environment left it unset, the precedence every `.env` in spinloop keeps. Where no factory.yaml was read, the items file's directory stands in. |

A non-loopback listen with no token refuses to start, naming the address and
the ways to supply one; a loopback listen (`-l`, or `--listen
127.0.0.1:4010`) needs none. The default, `:4010`, binds every interface.

The API's token is a separate credential from the
[gateway's](gateway.md#the-gateways-token): for bare, Docker and Fargate, the
gateway's token, the one `--token-env` names, is what the factory presents
*to* the gateway, and what each agent holds as its key; the API's token is what
a caller presents *to the factory*. One machine can run the two with different
values, and the API's token never reaches a node or an agent.

For `agentcore`, the factory supplies the custom runtime with the factory API
address and only the deployment secret reference in `factoryApiSecretArn`; the
raw attempt credential is not written into the project, deployment package,
command arguments, invocation payload or output. The factory persists the
attempt credential's hash and reference. The runtime reads the referenced
secret and derives the raw attempt-scoped HMAC credential in memory for
`/start`, `/heartbeat` and `/completion`. The API rejects a credential for
another attempt with `401` or `403` and changes no state. The runtime does not
receive direct DynamoDB state-table access.

## How an item runs

Under bare, Docker and Fargate, an admitted item is launched as the harness's
non-interactive single-task form, `opencode run`, `pi --print`, or
`strands --print`, in the item's workspace directory (`<dir>/workspace/`, see
[What it keeps](#what-it-keeps)). The model it runs against is the one the item
names: the gateway, under a provider the factory writes into the harness config
for the run, keyed and named by the gateway, "Gateway (<label>)", the fleet
file's `gateway` `name` where it gives one, the gateway's address otherwise, the
same shape a gateway-routed launch configures, with the gateway's
OpenAI-compatible address as the base URL, its address plus `/v1` where it names
none. Which node serves the request is the gateway's decision, made when the
request arrives: the run never learns of it. The gateway's token is the key,
delivered as a managed token file: the factory writes it owner-only (`0600`)
under spinloop's config directory and the provider block references it by path,
so the harness reads the token itself when it loads its config, whatever the
environment of the process doing the loading, opencode's background service,
typically, was started without the token, and an environment reference would
resolve to nothing. The file's life is the block's: rewritten whenever the block
is written, removed when `spinloop harness remove` takes the block with it. The
docker backend reaches the token differently, through the container's own
environment, which its config resolves there, and the Pi harness, which
resolves its key in the launched agent's own process, keeps the environment
reference and the variable in the agent's environment. A harness with no
single-task form, lucinate, is refused at startup for these backends, naming
it.

Under `--dispatch agentcore` the item is not launched as a local harness at
all: it is dispatched to the deployed custom AgentCore Runtime V2, which
executes agent or shell steps (see [Where an item's step
runs](#where-an-items-step-runs-dispatch)). Agent steps use the configured
model and gateway endpoint; shell steps make no inference request. Workflow
context is delivered as an attempt-scoped S3 bundle with separate bundle and
manifest hashes; the runtime extracts and loads it before invocation. The
dispatcher needs only object-scoped `s3:PutObject` on
`<workspace-prefix>/attempts/<attemptID>/context.tar.gz`; it does not probe or
enumerate workspace objects. Redeploy custom runtimes created before scaffold
contract version 2 with `spinloop factory deploy` before using context-enabled
workflows.

opencode's launch carries `--auto`: with no terminal for a permission prompt
to reach, one otherwise blocks the item forever, or is auto-rejected off a
terminal, silently stopping the agent from doing the item's own work. Every
one-shot agent launch trusts every tool the item's prompt calls for, there is
no way, at dispatch time, to know which ones it will need. Shell steps do not
launch an agent or request those tools.

A local launch that runs under a session carries the session ID the run mints
for it, and the item's log notes the ID beside the model the item runs against,
so the session an item's agent ran as is readable from the kept output.
opencode's launch carries `--session` (the run mints `ses_` plus random hex,
matching opencode's own session schema, and opencode creates the session if
it does not exist); strands' carries `--session-id` (a fresh ID starting a
fresh session, which the harness persists under it); a retry runs as a new
session either way. The mechanism is harness-agnostic: a harness that runs
under a session opts into it in the dispatch's one-shot table; Pi, which has
no way to take a session ID, carries none and notes none. The `agentcore`
backend instead records a unique attempt ID and runtime session with the
attempt's claim or lease; its durable attempt record, not a streaming
invocation response, is the completion boundary.

The run's only view of the fleet is the gateway: it does not read topology, does not hold
a node token, and routes nothing itself. A stopped node is the gateway's
problem to solve, the [wake](../reference/fleet-file.md#waking) the fleet file declares
is what a request against a stopped node does, the same as any other request.

### Shell steps

A workflow step with `run` executes its complete multiline command with
`/bin/sh -c` in the item's workspace through the selected dispatch backend.
The command does not launch a harness, create an agent session, or make an
inference request. Shell-only workflows retain the item model and gateway
prerequisites, but a shell step itself does not make a model request. A non-zero
exit fails the step and stops later steps; only a clean exit syncs the
workspace back.

The step receives these fixed, non-secret metadata variables:

| Variable | Value |
| --- | --- |
| `SPINLOOP_WORKFLOW` | The workflow's name. |
| `SPINLOOP_STEP` | The current step's name. |
| `SPINLOOP_ITEM_ID` | The item's id. |
| `SPINLOOP_WORKSPACE` | The workspace directory visible to the command. |
| `SPINLOOP_STEP_INDEX` | The current step's 1-based position. |
| `SPINLOOP_STEP_COUNT` | The workflow's total number of steps. |
| `SPINLOOP_DISPATCH` | The selected backend: `bare`, `docker`, `fargate` or `agentcore`. |

The factory and backend environments are not forwarded to shell commands.
Credentials, tokens, AWS or factory secrets, provider and gateway configuration,
and harness configuration are not available to them; the command receives no
unfiltered copy of the factory or process environment. Required tools such as
`gh` must already exist in the selected host, container or runtime image.
AgentCore shell steps also require redeploying the generated runtime with
`spinloop factory deploy`; an older deployed runtime refuses `run` rather than
treating it as an agent prompt.

Under `agentcore`, shell steps run with additional isolation. The runtime uses
root with a drop to `nobody`, or Linux user namespaces with `unshare` and a
verified `setpriv` capability drop. A runtime without a working isolation probe
refuses the step rather than exposing same-UID supervisor credentials. For root
execution, the staging parent is root-owned and traverse-only, and the snapshot
archive is not writable by the shell; a replaced workspace root is refused
before sync.

### Where an item's step runs: `--dispatch`

`--dispatch` chooses how an admitted item's agent or shell step actually runs,
for the whole run, not per node, not per item:

- **`bare`** (the default), a process on the factory's own host, in
  its own process group, the harness's config the host's own, exactly
  what running spinloop directly has always done.
- **`docker`**, a container from the official spinloop agent image
  (opencode, Pi, strands and `gh`), on its own network. A gateway bound to the
  factory host's own loopback (`localhost`, `127.0.0.1`, what a
  gateway run on the same machine usually is) reaches the container by
  `host.docker.internal` instead: nothing to change in the fleet file or
  `--gateway`, and no reliance on a Docker Desktop setting most operators
  do not have on for `--network host` to reach the real host on macOS or
  Windows. A gateway already on a routable address is unaffected. The
  container mounts the item's own `workspace/` and `config/` directories
  (see [What it keeps](#what-it-keeps)), the config scoped to that one
  launch alone, never the host's own harness config, carrying just the
  provider this launch needs. `docker version` is checked once, at
  startup: an unreachable daemon stops the command before it works an
  item, naming the fix. `--dispatch-image` names the image to run,
  defaulting to `ghcr.io/spinloop-ai/agent:<spinloop's own version>`, the
  image built alongside that release.
- **`fargate`**, an ECS Fargate supervisor task, started through ECS `RunTask`
  by the hosted factory's event-driven dispatch. It shares the container
  launch, workspace and log contract with `docker`, but needs no local Docker
  daemon. Hosted deployment requires this backend together with DynamoDB state
  and an S3 workspace store. Foreground launches keep their credential-free
  launch JSON inline while the complete ECS override fits 8192 characters. A
  larger launch requires the S3 workspace and is stored at
  `<workspace-prefix>/attempts/<url.PathEscape(attemptID)>/launch.json`; ECS
  receives a small hashed `SPINLOOP_FARGATE_LAUNCH_REF` instead of the inline
  document. The host
  needs object-scoped `s3:PutObject`, and the supervisor needs only
  `s3:GetObject` on that attempt launch object.
- **`agentcore`**, a spinloop-deployed Node.js 22 TypeScript Strands agent on
  AgentCore Runtime V2, with custom agent-loop and tool code. It uses the
  runtime ARN, region and deployment target recorded by `spinloop factory
  deploy`, not a managed harness ARN. For both `InvokeAgentRuntime` and
  `StopRuntimeSession`, the recorded default target maps to AgentCore's
  `DEFAULT` qualifier; a non-default recorded target is passed as the qualifier
  only where supported and is otherwise refused explicitly. Dispatch and remote
  stop must never silently use `DEFAULT` when the recorded target is different. It needs the project.
  `--dispatch-agentcore-project` or `dispatch-agentcore-project` in
  [`factory.yaml`](#factoryyaml-environment-and-lifecycle-scripts), and the
  runtime name, `--dispatch-agentcore-runtime` or
  `dispatch-agentcore-runtime` in the same file. The removed managed field
  `dispatch-agentcore-harness` and its flag are refused as unknown rather than
  aliased. `dispatch: agentcore` always selects this custom runtime; no managed
  compatibility path is retained. The project must already have a recorded
  custom runtime deployment: that record is checked before any item is admitted,
  and a missing deployment stops the command, naming the project and the
  `factory deploy` fix.

  Admission is durable and asynchronous. Before `InvokeAgentRuntime`, the
  factory commits a unique attempt ID, its claim or lease and the dispatch
  intent. The runtime's `/invocations` handler returns an acceptance response
  immediately and starts a background task; before workspace or step work that
  task calls `POST /v1/attempts/{attemptID}/start` with the attempt, claim,
  session and idempotency key, and executes only after `started: true`. A
  different duplicate, or a terminal, aborted, removed, expired or fenced
  delivery, performs no workspace, agent, log or completion side effects and does
  not renew the lease; a same-key retry while the original attempt remains active
  returns the original decision without another execution or lease/revision
  renewal. A terminal or fenced replay never authorizes another execution. While
  the step runs it renews the claim through
  `/heartbeat`. The runtime writes its transcript and result to S3, records an
  exact log location where one was written, and calls
  `POST /v1/attempts/{attemptID}/completion` with the attempt-scoped credential
  derived from the secret reference. The factory API
  authenticates that credential, checks the attempt ID and active claim, and
  commits completion to DynamoDB in a conditional transaction. The runtime
  never writes DynamoDB state directly. Async-task health tracking only drives
  the runtime's health protocol; it is not a completion signal, and
  `after_invocation` does not mean the background step has finished.

  The custom runtime's model, gateway endpoint, prompt, workspace and
  per-invocation limits are configured explicitly through the custom runtime
  configuration. There is no managed harness whose deployed model silently
  overrides the item's configuration. The lifecycle wrapper and
  `factory.yaml`'s `env` never apply, there is no local process to wrap. Each
  attempt has its own attempt ID and runtime session, and its kept log is the
  durable S3 transcript and result exposed through the work-list log API, not
  an invocation JSON stream.

  The item's files use the S3 [workspace store](#the-workspace-store) through
  the runtime execution role's scoped S3 access. The store must be `s3`, the
  factory host's local store is out of the custom runtime's reach, and the
  combination is refused at startup. Stopping an item first commits the
  attempt/claim-scoped abort and remote-stop intent, then cancels the local
  wait. If a remote session may be live, the factory calls `StopRuntimeSession`
  for the recorded session and retains the abort marker and admission fence
  until a successful stop response and conditional durable confirmation commit.
  Recovery reattaches a pending stop without another invocation; any late
  completion is fenced. It does not assume that the remote step has terminated.

[`factory.yaml`](#factoryyaml-environment-and-lifecycle-scripts) can also
name the backend, with `dispatch:`, useful for keeping the choice with
the rest of an item's environment rather than in a wrapper script that
adds the flag. An explicit `--dispatch` on the command line wins over it.
The agentcore backend's project and runtime flags behave the same way: an
explicit `--dispatch-agentcore-project`/`--dispatch-agentcore-runtime` wins
over the file's own fields.

For bare, Docker and Fargate, stopping an item, an abort, or the run's own
clean interrupt, stops it the same way: the polite signal first, then, where
the grace runs out, the hard end. For `agentcore`, the durable remote-stop fence
described above applies instead: no replacement is admitted until a successful
response for the recorded session stop and its conditional confirmation commit.
A local stop or an unconfirmed `StopRuntimeSession` response is not proof of
remote termination.
See [`images/agent/README.md`](https://github.com/spinloop-ai/spinloop/blob/main/images/agent/README.md)
for what the official image carries.

### The agentcore invocation contract

Under `agentcore`, the factory supplies the runtime with the attempt ID,
claim, session ID, the resolved input, and only the deployment's factory API
secret reference. It never supplies the secret itself or a derived credential.

A prompt invocation has this shape:

```json
{
  "attemptId": "attempt-123",
  "claim": "claim-456",
  "sessionId": "session-789",
  "prompt": "Implement the requested change",
  "factoryApiUrl": "https://factory.example",
  "factoryApiSecretArn": "<factory-api-secret-arn>",
  "itemId": "item-789"
}
```

A workflow invocation carries exactly one of `prompt` or `run`. For a shell
step, `run` contains the complete multiline command and the workflow and step
identity travels with it:

```json
{
  "attemptId": "attempt-124",
  "claim": "claim-457",
  "sessionId": "session-790",
  "run": "set -eu\nprintf 'ready\\n' > SETUP.txt",
  "workflow": "release",
  "step": "prepare",
  "stepIndex": 1,
  "stepCount": 3,
  "itemId": "item-789",
  "factoryApiUrl": "https://factory.example",
  "factoryApiSecretArn": "<factory-api-secret-arn>"
}
```

Before execution, the runtime calls `POST /v1/attempts/{attemptID}/start` and
executes only on a `started: true` decision. Completion is durable factory
state, not the `/invocations` response or `/ping` health state.

## The workspace store

Two axes shape where an item's work happens, chosen independently of each
other: **where the step runs**, `bare`, `docker`, `fargate`, `agentcore`, per
[`--dispatch`](#where-an-items-step-runs-dispatch), and **where its
files live between attempts**, the `workspace` section of
[`factory.yaml`](#factoryyaml-environment-and-lifecycle-scripts), the
item's durable *workspace store*. Every attempt works a **scratch**
mirrored from the store, and the store is written back only when an
attempt ends cleanly. The guide
[The workspace store](../guides/workspace-store.md) walks the lifecycle,
the migration and the per-backend mechanics; this section is the
command's own contract.

- **An item starts clean.** Its store is empty until its first clean
  attempt, whatever was ever standing in its directory. If the item's
  `workspace/` already holds files when it is admitted for the very first
  time, an old pre-seeded checkout, a manual run's remains, they are
  moved to `<dir>/relocated-<stamp>/` intact, never deleted, and the move
  is noted in the item's log. An item that needs a repository clones it:
  its prompt says so, and the clone lands in the scratch and is
  stored by the attempt that made it. A shell step can create the same files
  with its `run` commands. (See
  [the software factory guide](../guides/software-factory.md).)
- **The scratch is disposable; the store is the contract.** Every
  attempt wipes the scratch and mirrors the store into it exactly, so a
  failed attempt's half-written litter never reaches the agent again.
  the retry sees the store as it stood, not the wreck.
- **Only a clean end syncs back, and it syncs exactly.** A clean attempt
  replaces the store with the scratch, deletion included: a file a step
  removed is gone from the store and from every later step. A failed,
  aborted or interrupted attempt syncs nothing at all, the store keeps
  the last good snapshot.
- **A sync that cannot complete fails the step.** Durability is part of
  the step's contract: work that could not be stored did not succeed.
  The failure names `workspace sync-back failed`, and the retry starts
  from the last good snapshot. The same holds the mirror over: if the
  store cannot be read at all, the attempt fails before the step runs.

The store itself is one of two kinds:

- **`local`** (the default), a `workspace-store/` directory beside the
  scratch, on the factory host. The bare backend syncs it with host
  copies; the docker backend mounts the scratch into the container
  exactly as before and syncs from the host side, the container never
  sees the store.
- **`s3`**, for bare, Docker and Fargate, legacy fixed-key snapshots remain at
  `<prefix>/items/<item-id>.tar.gz`. For `agentcore`, durable item state carries
  the current snapshot pointer, and the runtime writes only the immutable
  `<prefix>/staging/<PathEscape(item)>/<PathEscape(attempt)>/<PathEscape(claim)>.tar.gz`
  object. `prefix` defaults to `workspaces` and is normalized once for metadata,
  object keys and IAM. The snapshot skips `node_modules` and `.venv` by default
  (overridable with `excludes`); `.git` rides along. The factory signs
  short-lived URLs where a backend uses them; they are masked out of every log
  and error. The custom AgentCore runtime uses its execution role's scoped S3
  access for workspace, transcript and result objects. The factory's conditional
  completion transaction promotes the pointer and attempt outcome together; a
  late staging object cannot replace newer work. The factory never creates the
  bucket and proves it can work the relevant normalized prefixes at startup: a
  missing bucket, or a missing `s3:GetObject` or `s3:PutObject`, refuses the run
  before an item is admitted, naming the grant and its resources. A
  `HeadBucket` 403 is not proof of absence and passes only when the object-level
  probe succeeds; runtime deployment instead treats 403 as unverifiable and
  requires object-level validation before runtime or secret resources. Standing a missing
  bucket up is [`spinloop factory deploy`](#hosted-factory-and-custom-runtime-lifecycle-on-aws), and it does so only where
  the file says `create-if-not-exists: true`, the default is false.

For `agentcore`, deployment metadata supplies omitted workspace and log
destinations before the stores open. Only explicitly authored destinations are
compared with that record: an omitted prefix inherits the recorded canonical
prefix, and a conflicting authored destination is refused before resource
access rather than silently overriding either side.

Under `--dispatch agentcore` the step runs in the custom Runtime V2
environment, and the only store it can reach is `s3`. Its execution role has
scoped access to the current snapshot pointer, attempt staging objects and log
objects; the custom runtime owns the workspace contract. The runtime uploads only
to the immutable staging key, and the factory validates the final transcript
before conditionally promoting the pointer and committing the outcome. Successful
completion requires the final transcript, exact log and staged workspace
locations and that durable pointer commit. A failed completion may have no
workspace or log object when the corresponding write failed, and is not
successful recovery evidence. A `local` store with that backend is refused at
startup, naming `workspace.store` and the fix. Mirror failure fails the attempt
before the step runs; sync-back failure fails the step. Failed, aborted or
replaced attempts do not change the last good pointer, although an unreachable
staging object may remain. Ambiguous staging or completion remains fenced for
recovery.

```yaml
# factory.yaml, durable state, logs and items' files for the custom runtime
dispatch: agentcore
dispatch-agentcore-project: ./agentcore
dispatch-agentcore-runtime: factory_agent
model: qwen3-27b
state:
  store: dynamodb
  table: spinloop-state
  namespace: nightly-sweep
  logs-bucket: my-factory-logs
workspace:
  store: s3
  bucket: my-fleet-workspaces
  create-if-not-exists: true  # optional, default false, only `factory deploy` creates, never the factory
  prefix: workspaces        # optional; legacy items use workspaces/items/<id>.tar.gz, agentcore uses workspaces/staging/...
  excludes:                 # optional; replaces the node_modules/.venv defaults
    - node_modules
    - target
```

## `factory.yaml`: environment and lifecycle scripts

Beyond the fleet file and the flags, an operator can shape the environment
an item's step runs in without building a new image: `factory.yaml`,
found beside the items file by default, or named with
`--factory-config <path>`. Where neither is present, nothing changes. The
[workflow](#workflows-an-items-steps-in-order) definitions are not in this
file: they stand beside it in `workflows.yaml`, and a factory.yaml that
still carries a plural `workflows` section is refused, naming that fix. The
singular `workflow` section is configuration for the run's `default` workflow,
as described below.

```yaml
dispatch: docker
harness: opencode
workflow:
  default: design-build
baseDir: ../work
concurrency:
  total: 2
  tags:
    kind=batch: 1
env:
  GH_TOKEN: ghp_...
  SOME_TOOL_FLAG: "1"
startup: |
  git config --global user.email "agent@example.com"
  git config --global user.name "Agent"
shutdown: |
  echo "item finished" >> /tmp/agent-activity.log
```

- **`dispatch`**, the backend the run uses, `bare`, `docker`, `fargate` or `agentcore`,
  the way `--dispatch` does. An explicit `--dispatch` wins over it; where
  the flag is not given, this is the run's choice.
- **`dispatch-agentcore-project`**, the AgentCore project the custom
  `agentcore` runtime backend uses, the way `--dispatch-agentcore-project`
  does. An explicit `--dispatch-agentcore-project` wins over it. The same field
  names the project [`spinloop factory`](#hosted-factory-and-custom-runtime-lifecycle-on-aws) deploys the custom runtime
  into, one file drives the deploy and the dispatch.
- **`dispatch-agentcore-runtime`**, the name of the custom AgentCore Runtime
  V2 agent the `agentcore` backend dispatches to, the way
  `--dispatch-agentcore-runtime` does. An explicit
  `--dispatch-agentcore-runtime` wins over it. The removed managed field
  `dispatch-agentcore-harness` is refused as unknown, not treated as an alias.
- **`model`**, the run's default model: items naming none run under it,
  and the file rewrites of an item authored model-less keep it silent, so
  a later run's default still takes it. Under `agentcore`, the custom runtime
  requires its model and gateway endpoint, resolved explicitly from the custom
  runtime configuration; missing required settings fail before deployment or
  admission. There is no managed harness whose deployed model silently
  overrides the item's configuration.
- **`workflow.default`**, the workflow an item inherits at dispatch when it
  does not name a `workflow` of its own. It is a local `workflows.yaml` name or a
  qualified repository/path ID, resolved through the same cache as an explicit
  reference. An item's own workflow always wins; no default means no assignment.
  The authored backlog and API views do not acquire the default. With a default
  configured, an item carrying neither a prompt nor a workflow may use it;
  without one, that item remains a fault. See the
  [workflows guide](../guides/workflows.md#a-default-workflow-at-dispatch).
- **`workspace`**, the durable [workspace store](#the-workspace-store)
  every attempt mirrors from and syncs back to, an axis chosen
  independently of the backend: `store` is `local` (the default) or
  `s3`; `s3` requires `bucket` and takes an optional `prefix`
  (default `workspaces`) and `excludes` (default `node_modules`,
  `.venv`); each refusal names the field that fixes it. The `agentcore` and
  `fargate` backends require `store: s3`, the combination is refused at
  startup, before any item is worked, naming the fix.
- **`state`**, where the run's backlog, records, abort asks, asynchronous
  attempt records, lease and logs stand, an axis independent of the backend:
  `store` is `file` (the default, the files beside the items file, unchanged)
  or `dynamodb`, with `table` and `namespace` both required; `logs-bucket` and
  `logs-prefix` mirror the logs to S3 (with `dynamodb` only); `scratch` is the
  local log directory launchers write. The `agentcore` backend uses the shared
  DynamoDB namespace for durable attempt and completion state and S3 for its
  transcript, result and any exact log location; the runtime has no direct table
  access.
  See [Where the work stands](#where-the-work-stands-the-state-section); every
  refusal names the field that fixes it.
- **`harness`**, the harness the bare, Docker and Fargate backends use, the
  way `--harness`/`-H` does. An explicit `--harness` wins over it; where the
  flag is not given, this is tried before the `HARNESS` environment variable
  and the stored preference (`spinloop harness use`). The custom `agentcore`
  runtime uses its own agent and tools instead.
- **`concurrency`**, the pace the run works its backlog at: `total`, the
  most items in flight at once, and `tags`, a per-tag limit counting the
  items whose `tags` carry the pair. `--concurrency` on the command line
  wins over the total, the per-tag limits, which a scalar flag cannot
  express, stand whatever the flag says. A total the run cannot honour is
  refused before an item is worked.
- **`gateway-patience`**, how long a degraded run waits for the gateway
  before ending, as a duration such as `10m`, at startup included. Empty
  waits indefinitely. `--gateway-patience` on the command line wins over
  it. An outage that outlasts it ends the run the clean way, naming the
  gateway and its silence; a value that does not parse, or is negative, is
  refused before an item is worked.
- **`baseDir`**, the directory an item's own relative `dir` (see [The
  items file](../reference/items-file.md)) resolves against, in place of the
  directory the factory command happens to be started from. An
  item's `dir` that is already absolute is unaffected. A relative
  `baseDir` resolves against `factory.yaml`'s own directory, so the file
  stays portable together with the items it describes.
- **`env`**, a map added to agent launches' environments under the bare,
  docker and fargate backends. An entry naming the same variable the gateway's
  token is presented under is refused, naming it, before the command works an
  item. It is not forwarded to a `run` shell step or to the agentcore backend.
- **`startup`**, a shell script run before the agent or shell command, in the
  item's workspace directory, where the selected backend's lifecycle wrapper
  applies it (bare, docker and fargate). Agent launches use the launch's full
  environment; shell steps use their metadata environment and the lifecycle
  wrapper's own values, not the factory environment. A startup script that
  exits non-zero fails
  the step, naming the script, before the command runs. Under the agentcore
  backend this local wrapper does not apply.
- **`shutdown`**, a shell script run once the agent or shell command has ended
cleanly, failed, or aborted alike, provided a startup script ran at all,
  where the selected backend's lifecycle wrapper applies it (bare, docker and
  fargate). An abort's own answer waits for it, bound by the same grace the
  command's own stop already has. Under the agentcore backend this local
  wrapper does not apply.

Both scripts' output joins the step's own output in the item's kept log, in
the order they ran: startup's, then the agent or shell command's, then
shutdown's, neither applies under the agentcore backend; Fargate uses the
same container lifecycle contract as Docker.

## What the factory does not do

- The factory does not start or stop anything on a node, and it does not read
  topology: the engine behind a model is started by the gateway's own
  machinery, the same as any other gateway request would.
- The run does not hold a fleet file or node credentials: the file, where read,
  gives the gateway's address and nothing else. A gateway that does not
  answer, at startup or mid-run, degrades the run with a warning rather
  than ending it: admission pauses, the steps already running are left
  alone, and admission resumes by itself when the gateway answers.
  `--gateway-patience` (or factory.yaml's `gateway-patience`) bounds that
  wait; by default the run waits indefinitely, and an outage that outlasts
  a declared patience ends the run the clean way, steps stopped, items
  back in the backlog, naming the gateway and its silence. An item whose
  agent dies while the gateway is down returns to the backlog rather than
  standing `failed`; a shell step's non-zero exit fails the item instead.
- The factory never re-runs an ended item. `done` stands, and a `failed` one,
  including the ones a crash left in flight, stands, except a workflow
  item a crash left `running`, which a restart resumes at its first step
  not done rather than recording failed. For `agentcore`, an interrupted
  attempt is recovered according to its durable record without starting a
  duplicate agent while its claim remains active.
- The factory is not the fleet's scheduler. The pace it works to is the run's
  own declared [concurrency](#factoryyaml-environment-and-lifecycle-scripts);
  it measures nothing and estimates no load.

## Flags

| Flag | Meaning |
| ---- | ------- |
| `--gateway <address>` | The fleet's gateway; where not given, the fleet file's gateway section supplies it. Agent inference goes through it, and it is the run's whole view of the fleet; shell steps make no inference request |
| `-f`, `--fleet <path>` | The fleet file to find the gateway in, where `--gateway` is not given (default `SPINLOOP_FLEET`, then `./fleet.yaml`) |
| `--items <path>` | The work items file (default `./work.yaml`) |
| `--create-item-dirs` | Create an item's working directory if it does not exist (default off) |
| `--concurrency <total>` | The most items in flight at once, winning over factory.yaml's `concurrency.total`; the section's per-tag limits stand whatever the flag says |
| `--gateway-patience <duration>` | How long a degraded run waits for the gateway before ending, at startup included (default: wait indefinitely); factory.yaml's `gateway-patience` under it |
| `--token-env <variable>` | The environment variable holding the gateway's bearer token (default `OPENAI_API_KEY`, or the fleet file's section where the gateway comes from it and no flag is given; the value, on that path, also from the `.env` beside the file) |
| `--listen <address>` | The address to serve the work list API on (default `:4010`) |
| `-l`, `--loopback` | Serve the work list API on loopback on the default port (`127.0.0.1:4010`); needs no token |
| `--api-token-file <path>` | Read the work list API's bearer token from this file |
| `--api-token <value>` | The work list API's bearer token |
| `-H`, `--harness <name>` | Which harness to run agent steps with for bare, Docker and Fargate (default the resolved one) |
| `--log-level` | `debug`, `info`, `warn`, or `error`, overrides `SPINLOOP_LOG_LEVEL` (default `info`) |
| `--dispatch <backend>` | How an admitted item's agent or shell step runs: `bare` (default), `docker`, `fargate` or `agentcore` |
| `--dispatch-image <ref>` | The agent image the docker backend runs (default `ghcr.io/spinloop-ai/agent:<spinloop's version>`); only meaningful with `--dispatch docker` |
| `--dispatch-agentcore-project <dir>` | The AgentCore project containing the custom runtime the `agentcore` backend dispatches to; only meaningful with `--dispatch agentcore` |
| `--dispatch-agentcore-runtime <name>` | The custom AgentCore Runtime V2 agent name; only meaningful with `--dispatch agentcore` |
| `--factory-config <path>` | The `factory.yaml` to read (default: one beside the items file, where it exists) |
| `--workflows <path>` | The `workflows.yaml` to read (default: one beside `factory.yaml`, where one exists) |
| `factory init <project-name> --overwrite` | Create the named AgentCore project and replace its local scaffold/configuration; without `--overwrite`, existing files are refused |
| `factory bootstrap --dry-run` / `--yes` | Review or confirm infrastructure provisioning; bootstrap prints the Function URL and needs no runtime metadata |
| `--project` / `--name` | AgentCore project and custom runtime name for `factory deploy` and `factory status`; the `dispatch-agentcore-*` spellings are equivalent |
| `--factory-api-url <url>` | Factory completion API override; AgentCore deploy requires it to match the bootstrapped Function URL |
| `--target`, `--model`, `--prompt`, `--max-iterations`, `--max-tokens`, `--timeout-seconds` | Custom Runtime V2 deployment settings for `factory deploy` |
| `--gateway-token-env <variable>` | Environment variable holding the gateway token for runtime deployment; never the token itself |
| `--supervisor-image <ref>` | Existing ECS supervisor image for Fargate `factory deploy` (default: stage one from this binary) |
| `--adopt-existing` | Explicitly adopt compatible pre-existing state resources on a fresh `factory deploy` |
| `--dry-run` / `--yes` | Print the bootstrap/deploy/destroy plan without changes / confirm non-interactively |
| `--region <name>` | AWS region for hosted status, deploy and destroy |
| `--package-manager <name>` | `pnpm` or `npm` for the version-matched CDK sources |

## See also

- [Run a software factory](../guides/software-factory.md), the feature this command drives, and how to work the items file
- [The factory files](../reference/factory-files.md), the reference for `work.yaml`, `factory.yaml`, `workflows.yaml` and `context.yaml`
- [`spinloop gateway`](gateway.md), the endpoint the factory works through, and the one its agents call
- [`spinloop fleet`](fleet.md), the file whose gateway section the run reads its address from
- [`spinloop harness`](harness.md), the single-task form used by the bare, Docker and Fargate backends
