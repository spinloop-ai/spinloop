# Workflows: an item's steps in order

Give a work item a named sequence of steps — design, then implementation,
then review — and [`spinloop factory`](../commands/factory.md) runs the
steps in order: each step its own agent invocation in the item's workspace,
the workspace's files the handoff between them.

Multi-phase work without a workflow means either one very long prompt
asking an agent to design, implement and review in one run, or several
items the operator sequences by hand. A workflow is the middle: one item,
one record, one outcome — the phases run as separate agents, in order,
each seeing what the ones before it left in the workspace.

## A workflow in workflows.yaml

The definitions file is a map of workflow name to an ordered list of
steps:

```yaml
design-build:
  - name: design
    instructions: >
      Design the thing; write the design to DESIGN.md.
  - name: implement
    instructions: Implement the design in DESIGN.md.
    tags: [gpu=a100]
  - name: review
    instructions: Review the implementation against the design.
```

- **`name`** — the step's name: unique within the workflow, and safe as a
  file name — the step's output is kept under it.
- **`instructions`** — the task that step's agent is given, whole.
- **`tags`** — optional `key=value` pairs, the way an item's are
  ([per-step tags](#per-step-tags)).

A fault in the definitions fails the command before it works an item,
naming the workflow and the fault: a step with no name or instructions, a
name named twice in one workflow, a name that is not safe as a file name,
a tag that is not a well-formed `key=value` pair or names a key twice, and
a workflow with no steps. The definitions are read once when the command
starts and held for the run.

## An item that runs one

An item references a workflow by name, in place of carrying its own
instructions:

```yaml
- id: add-retry
  workflow: design-build
  instructions: the parser drops unicode identifiers
  dir: ./parser
```

An item with neither `instructions` nor `workflow` is a fault naming the
item unless `factory.yaml` sets [`workflow.default`](#a-default-workflow-at-dispatch).
An item with both runs the workflow with its own instructions appended to
the first step — the item's brief setting the context the whole sequence
works in, while every step after the first carries its definition alone.
The workflow is defined in workflows.yaml — beside the run's factory.yaml
by default, or the one `--workflows` names — and an item naming a workflow
the definitions do not define fails the command at startup, naming the item
and the name. An item gained mid-run naming one fails alone when it is
admitted, the rest of the backlog going on; where the file changes an item's
workflow under a record that holds step progress, the item is failed on the
next admission, naming the change.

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

The factory fetches a missing workflow into spinloop's machine-local cache and
then runs its steps like any other workflow item. You can prefetch it with
[`spinloop workflow pull`](../commands/workflow.md). These qualified IDs are
item fields, not keys in `workflows.yaml`; the local `design-build` example
above continues to work unchanged. See the
[workflow command reference](../commands/workflow.md) for `--repo`, listing,
showing, and removing cached workflows.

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

An item with instructions but no `workflow` inherits the default at dispatch.
An item with neither instructions nor a workflow can use it too:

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

Each step is the same one-shot launch any item is — the active harness's
single-task form, through the [gateway](../commands/gateway.md), against the
model the item names — with the step's own instructions, at the
step's own log path:

- **its own invocation** — its own launch, its own session, its own kept
  log — in the item's own workspace, in the workflow's order.
- **the item's [workspace store](workspace-store.md)
  is the handoff, and it is contractual** — every step begins by mirroring
  in exactly the files the steps before it ended cleanly with, and works a
  scratch: a step's agent sees what the steps before it left, and nothing
  else of their conversation: no output is captured into the next step's
  prompt. A step that fails or is aborted stores nothing, so the retry —
  and everything that runs after it — sees the workspace as the last clean
  step left it, never the wreck. The mechanics follow the backend: a host
  copy under `bare`, a scratch mounted into the container and synced from
  the host under `docker`, a per-item snapshot in a bucket pulled and
  pushed by the session itself under `agentcore`.

The item counts against the run's [concurrency
limits](../commands/factory.md#factoryyaml-environment-and-lifecycle-scripts)
only while a step is in flight:
between steps the item holds no slot, and another item may be admitted in
the gap.

## Per-step tags

A step MAY declare `tags` — and the step is then paced, for its own run,
under the limits carrying them: the `implement` step above counts against
the `gpu=a100` limit while it runs, so two such workflows' heavy steps take
turns while everything else runs freely. A step that declares none is paced
on the item's own `tags`. A step's effective tags are its own where it
declares them, the item's otherwise; between steps the item is paced under
nothing at all.

Per-step model selection is not a thing yet: every step of an item runs
against the item's `model`, the gateway routing each step's requests the
way it routes any item's. A follow-up may let a step name its own.

## When a step fails

A step's agent that ends in error fails the item, naming the step and the
reason — `step "implement" failed: the agent ended in error`, in the
item's kept log — and the steps after it never run.

`spinloop work retry <id>` resumes at the failed step: the failed step is
pending again, the steps before it stand done, and the next admission runs
the failed step — the completed steps are not run twice. A retried step's
new output stands beside the attempt before it in the item's log, the
step's own file holding its latest attempt.

## Stopping and restarting

A clean interrupt — Ctrl-C, or [`spinloop work
abort`](../commands/work.md#aborting-an-item) — puts the item back in the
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
  logs`](../commands/work.md#reading-an-items-log) and the work list API
  answer — reads in step order: each step's output under the run's notes
  that marked its launch and its end.
- the record in `<file>.state.json` carries the item's step — the step in
  flight where one runs, the next pending step otherwise — and each
  step's state and times.

And the run's views show the step, not just the state: `spinloop work
list`'s STEP column, the [board](../commands/work.md#watching-the-board)'s
card — the step's name and its position among the item's steps, as
`implementation (2/3)` — and its detail, where the steps stand in the
workflow's order with each one's name, state and times, and the work
list API's view of the item, which carries `workflow`, `step` and `steps`.
The add path carries plain items only — an add naming a workflow is
refused, naming that workflow items enter through the items file. With
`workflow.default` configured, a plain add may carry neither instructions
nor a workflow and inherit the default at dispatch.

## A runnable example

[`examples/factory-workflows/`](../../examples/factory-workflows/) — a
three-step workflow against the [gateway-docker
stack](../../examples/gateway-docker/), with a plain item beside it for
contrast: watch the STEP column move through the steps, read the item's
log in step order, and interrupt mid-workflow to see the resume.

## Where next

- [Working a backlog against the fleet](work-items.md) — the items file,
  the record, and the `spinloop work` family
- [`spinloop factory`](../commands/factory.md) — where the
  `workflows.yaml` definitions are read from, and the
  [work list API](../commands/factory.md#the-work-list-api)
- [`spinloop work`](../commands/work.md) — the backlog driven from the
  shell, and the board the workflow's steps show on
- [The fleet file](../fleet-file.md) — the fleet the gateway routes through,
  and where the tags the steps pace under are named
