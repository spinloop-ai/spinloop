# Workflows: an item's steps in order

Give a work item a named sequence of steps — design, then implementation,
then review — and [`spinloop factory`](../reference/commands/factory.md) runs the
steps in order. An agent step uses its own `prompt`; a deterministic shell
step uses a multiline `run`. Both work in the item's workspace, and the
workspace's files are the handoff between them.

Multi-phase work without a workflow means either one very long prompt
asking an agent to design, implement and review in one run, or several
items the operator sequences by hand. A workflow is the middle: one item,
one record, one outcome — the phases run as separate agent or shell steps,
in order, each seeing what the ones before it left in the workspace.

## A workflow in workflows.yaml

The definitions file is a map of workflow name to an ordered list of
steps. Every step carries exactly one of `prompt` or `run`:

```yaml
design-build:
  - name: prepare
    run: |
      set -eu
      printf 'workflow=%s step=%s item=%s\n' \
        "$SPINLOOP_WORKFLOW" "$SPINLOOP_STEP" "$SPINLOOP_ITEM_ID"
      printf 'step=%s/%s dispatch=%s workspace=%s\n' \
        "$SPINLOOP_STEP_INDEX" "$SPINLOOP_STEP_COUNT" \
        "$SPINLOOP_DISPATCH" "$SPINLOOP_WORKSPACE"
      printf 'ready\n' > SETUP.txt
  - name: design
    prompt: >
      Use SETUP.txt and design the thing; write the design to DESIGN.md.
  - name: implement
    prompt: Implement the design in DESIGN.md.
    tags: [gpu=a100]
  - name: review
    prompt: Review the implementation against the design.
```

The `prepare` step is a POSIX `/bin/sh -c` command, not bash-specific
syntax. Its `set -eu` makes a failing command stop the step. The later
steps are agent prompts and receive the files left by earlier clean steps.

- **`name`** — the step's name: unique within the workflow, and safe as a
  file name — the step's output is kept under it.
- **`prompt`** — the task that step's agent is given, whole.
- **`run`** — the complete multiline shell command for a deterministic
  step, executed with `/bin/sh -c` instead of an agent prompt.
- **`tags`** — optional `key=value` pairs, the way an item's are
  ([per-step tags](#per-step-tags)).

A fault in the definitions fails the command before it works an item,
naming the workflow and the fault: a step with no name or with neither
`prompt` nor `run`, a step with both, a name named twice in one workflow,
a name that is not safe as a file name, a tag that is not a well-formed
`key=value` pair or names a key twice, and a workflow with no steps. The
old `instructions` field is refused rather than treated as an alias; rename
it to `prompt`, or use `run` for a shell step. The definitions are read once
when the command starts and held for the run.

## An item that runs one

An item references a workflow by name, in place of carrying its own
prompt:

```yaml
- id: add-retry
  workflow: design-build
  prompt: the parser drops unicode identifiers
  dir: ./parser
```

An item with neither `prompt` nor `workflow` is a fault naming the item
unless `factory.yaml` sets [`workflow.default`](#a-default-workflow-at-dispatch).
An item with both runs the workflow with its own prompt appended to the first
subsequent agent step — the item's brief setting the context the whole sequence
works in, while every later agent step carries its definition alone. Shell
steps run unchanged and do not consume the item brief. A brief with no
subsequent agent step is refused. The old item-level `instructions` field is
not an alias for `prompt`.

The workflow is defined in workflows.yaml — beside the run's factory.yaml by
default, or the one `--workflows` names — and an item naming a workflow the
definitions do not define fails the command at startup, naming the item and
the name. An item gained mid-run naming one fails alone when it is admitted,
the rest of the backlog going on; where the file changes an item's workflow
under a record that holds step progress, the item is failed on the next
admission, naming the change.

## Repository-backed workflow IDs

A work item can name a workflow in a Git repository instead of a local
`workflows.yaml` entry. The ID carries both the repository and the workflow
path. For example, the short GitHub form:

```yaml
- id: shared-design
  workflow: spinloop-ai/spinloop-workflows/design-build-review
  dir: ./shared
```

And the full SSH form:

```yaml
- id: ssh-design
  workflow: git@github.com:another-org/some-workflows/some-workflow
  dir: ./ssh
```

Repository coordinates must not embed credentials or URL query and fragment
components. Incomplete host-qualified coordinates are rejected rather than treated
as local paths or GitHub shorthand. SCP coordinates use one `git` user and a valid
host; file URLs cannot carry credentials or remote authorities. Non-GitHub hosts retain their identity,
GitHub host aliases are matched case-insensitively, and explicit URL ports remain
part of repository identity. The factory fetches a missing workflow into spinloop's machine-local
cache and then runs its steps like any other workflow item. You can prefetch it with
[`spinloop workflow pull`](../reference/commands/workflow.md). These qualified IDs are
item fields, not keys in `workflows.yaml`; the local `design-build` example
above continues to work unchanged. See the
[workflow command reference](../reference/commands/workflow.md) for `--repo`, listing,
showing, and removing cached workflows.

When a hosted factory is deployed, qualified item and default workflows are
resolved during deployment and staged in a sanitized `workflows-resolved.json`
sidecar. Only workflows reachable from the authored items or default are
included, and the staged authored YAML retains only local names. The hosted API,
Fargate supervisors and AgentCore dispatcher consult that sidecar for every
qualified reference instead of fetching from the operator's machine-local Git
cache. Equivalent aliases must carry identical definitions, and resolving a
qualified default does not discard item workflow definitions. A missing sidecar
or qualified reference absent from the staged definitions fails closed and asks
for a factory redeploy.

## Context items for a workflow

An operator can declare reusable context in `context.yaml`, beside `factory.yaml`
(or beside the items file when no factory configuration is loaded). Each entry
has a required `id` and `source`; IDs must be unique across both the `skills`
and `repos` lists:

```yaml
# context.yaml
skills:
  - id: documentation
    source: git@github.com:example/agent-skills
repos:
  - id: shared-library
    source: git@github.com:example/shared-library
```

Sources accept the standard GitHub `owner/repo`, host-qualified, SSH and HTTPS
forms, with an optional repository path. A repository entry with a path selects
that subdirectory; an omitted path selects the repository root. A skill source
without a path uses the repository's `skills/` directory and discovers its
immediate child skills. An explicit path selects one agentskills.io skill
directory. Selected repositories are cloned beneath `.spinloop/context/<id>/`
in the item workspace, and selected skills are exposed beneath `.agents/skills/`.
These factory-owned files are not synced back as user work.

A workflow can select context items by ID using the object form of a local
workflow definition. The existing list form remains valid:

```yaml
# workflows.yaml
design-build:
  steps:
    - name: design
      instructions: Design the thing; write the design to DESIGN.md.
    - name: implement
      instructions: Implement the design in DESIGN.md.
  context:
    - documentation
    - shared-library
```

Repository-backed `workflow.yaml` files accept the same optional top-level
`context` list alongside `name` and `steps`. Every step in the workflow receives
the selected context. Context is declared on the workflow, not on an individual
step; per-step `context` fields are rejected. Unknown or duplicate IDs fail
before the workflow's first launch; changing the selection under recorded step
progress fails the item rather than mixing context versions.

## A default workflow at dispatch

`factory.yaml` can name a workflow for items that do not carry their own
`workflow` field:

```yaml
# factory.yaml
workflow:
  default: design-build
```

The value is a workflow name from `workflows.yaml`, not a path to that file.
It can also be a qualified repository/path ID, for example
`spinloop-ai/spinloop-workflows/design-build-review` or an SSH repository ID;
the factory resolves it through the same cache as an explicit item reference.

An item with a prompt but no `workflow` inherits the default at dispatch. An
item with neither a prompt nor a workflow can use it too:

```yaml
# work.yaml
- id: shared-default
  dir: ./shared
```

An item's own `workflow` always wins. With no default, the existing plain-item
behaviour and the fault for an item carrying neither field remain unchanged.
The default is applied only to the dispatch copy: it is not written into the
authored items file, durable item row, or work-list API view. See the
[runnable default example](../../examples/factory-workflows/).

## What each step does

An agent step is the same one-shot launch any item is — the active harness's
single-task form, through the [gateway](../reference/commands/gateway.md), against the
model the item names — with the step's own prompt, at the step's own log
path. A `run` step instead executes its commands with `/bin/sh -c` in the
same workspace and dispatch environment, without launching a harness or
making an inference request.

- **its own invocation** — an agent step has its own launch, its own session
  and its own kept log; a shell step has its own kept log. Steps run in the
  item's workspace, in the workflow's order.
- **the item's [workspace store](workspace-store.md)
  is the handoff, and it is contractual** — every step begins by mirroring
  in exactly the files the steps before it ended cleanly with, and works a
  scratch: a step sees what the steps before it left, and nothing else of
  their conversation or command output: no output is captured into the next
  step's prompt. A step that fails or is aborted stores nothing, so the retry
  — and everything that runs after it — sees the workspace as the last clean
  step left it, never the wreck. The mechanics follow the backend: a host
  copy under `bare`, a scratch mounted into the container and synced from
  the host under `docker`, a per-item snapshot in a bucket owned by the
  custom Runtime V2 under `agentcore`.

The item counts against the run's [concurrency
limits](../reference/commands/factory.md#factoryyaml-environment-and-lifecycle-scripts)
only while a step is in flight: between steps the item holds no slot, and
another item may be admitted in the gap.

## Shell steps and their environment

A `run` value is the complete command text, including newlines. It runs with
POSIX `/bin/sh -c`; use POSIX syntax and install any required tools in the
selected host, container or runtime image. The command does not inherit an
unfiltered factory or backend environment. Credentials, tokens, AWS or
factory secrets, provider and gateway configuration, and harness
configuration are not forwarded. In particular, `factory.yaml`'s `env` map
and the factory's credential environment are not shell-step environment.

The fixed, non-secret metadata variables are:

| Variable | Value |
| --- | --- |
| `SPINLOOP_WORKFLOW` | The workflow's name. |
| `SPINLOOP_STEP` | The current step's name. |
| `SPINLOOP_ITEM_ID` | The work item's id. |
| `SPINLOOP_WORKSPACE` | The workspace directory visible to the command. |
| `SPINLOOP_STEP_INDEX` | The current step's 1-based position. |
| `SPINLOOP_STEP_COUNT` | The workflow's total number of steps. |
| `SPINLOOP_DISPATCH` | The selected backend: `bare`, `docker`, `fargate` or `agentcore`. |

Shell-only workflows retain the existing item model and gateway
prerequisites, but make no inference request. A non-zero command exit fails
the step and prevents later steps from running. AgentCore shell steps require
redeploying the generated runtime with `spinloop factory deploy`; an older
runtime refuses `run` rather than passing it to an agent. The generated runtime
uses root UID isolation or Linux user namespaces with `unshare` and a verified
`setpriv` capability drop; a runtime without a working isolation probe refuses
the step instead of exposing same-UID supervisor credentials or allowing mount
protection to be reversed. Root execution keeps the staging parent root-owned
and traverse-only and the snapshot archive unwritable by the shell; a replaced
workspace root is refused.
See
[the custom runtime guide](../reference/commands/runtime.md#factory-invocation-contract).

## Per-step tags

A step MAY declare `tags` — and the step is then paced, for its own run,
under the limits carrying them: the `implement` step above counts against
the `gpu=a100` limit while it runs, so two such workflows' heavy steps take
turns while everything else runs freely. A step that declares none is paced
on the item's own `tags`. A step's effective tags are its own where it
declares them, the item's otherwise; between steps the item is paced under
nothing at all.

Per-step model selection is not a thing yet: every agent step of an item runs
against the item's `model`, the gateway routing each step's requests the way
it routes any item's. Shell steps make no model request. A follow-up may let
a step name its own.

## When a step fails

An agent error or a non-zero shell command fails the item, naming the step
and the reason — for example, `step "implement" failed: the agent ended in
error`, or the shell command's exit status — in the item's kept log — and
the steps after it never run.

`spinloop work retry <id>` resumes at the failed step: the failed step is
pending again, the steps before it stand done, and the next admission runs
the failed step — the completed steps are not run twice. A retried step's
new output stands beside the attempt before it in the item's log, the
step's own file holding its latest attempt.

## Stopping and restarting

A clean interrupt — Ctrl-C, or [`spinloop work
abort`](../reference/commands/work.md#aborting-an-item) — puts the item back in the
backlog at its in-flight step: the steps before it stand done, the
interrupted step pending to run again, and the next pass runs the
unfinished step, not the workflow again.

A restart finding a workflow item recorded `running` — the factory died
uncleanly mid-step — resumes it at its first step not done, the
interrupted step running again, rather than recording it failed: the
resumption is noted in the item's kept log, naming the step. A plain
item's recovery is unchanged: recorded failed, naming the interruption,
and not re-run.

## What it keeps and shows

Beside the items file, a workflow item's work stands the way a plain
item's does, one level deeper:

- `<file>.logs/<id>/<step>.log` — the step's own output, live while the
  step runs.
- the item's kept log — the one [`spinloop work
  logs`](../reference/commands/work.md#reading-an-items-log) and the work list API
  answer — reads in step order: each step's output under the run's notes
  that marked its launch and its end.
- the record in `<file>.state.json` carries the item's step — the step in
  flight where one runs, the next pending step otherwise — and each
  step's state and times.

And the run's views show the step, not just the state: `spinloop work
list`'s STEP column, the [board](../reference/commands/work.md#watching-the-board)'s
card — the step's name and its position among the item's steps, as
`implement (3/4)` — and its detail, where the steps stand in the
workflow's order with each one's name, state and times, and the work
list API's view of the item, which carries `workflow`, `step` and `steps`.
The add path carries plain items only — an add naming a workflow is
refused, naming that workflow items enter through the items file. The add
path's JSON field is `prompt`; the old `instructions` field is refused. With
`workflow.default` configured, a plain add may carry neither a prompt nor a
workflow and inherit the default at dispatch.

## A runnable example

[`examples/factory-workflows/`](../../examples/factory-workflows/) — a
four-step workflow with a POSIX shell `prepare` step followed by design,
implement and review agent steps, against the [gateway-docker
stack](../../examples/gateway-docker/), with a plain item beside it for
contrast: watch the STEP column move through the steps, read the item's
log in step order, and interrupt mid-workflow to see the resume.

## Where next

- [Working a backlog against the fleet](work-items.md) — the items file,
  the record, and the `spinloop work` family
- [The factory files](../reference/factory-files.md) — the reference for `workflows.yaml`, `factory.yaml`, `context.yaml` and `work.yaml`
- [`spinloop factory`](../reference/commands/factory.md) — where the
  `workflows.yaml` definitions are read from, and the
  [work list API](../reference/commands/factory.md#the-work-list-api)
- [`spinloop work`](../reference/commands/work.md) — the backlog driven from the
  shell, and the board the workflow's steps show on
- [The fleet file](../reference/fleet-file.md) — the fleet the gateway routes through,
  and where the tags the steps pace under are named
