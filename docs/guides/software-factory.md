# Run a software factory

Give the factory direction — a file of items — and `spinloop factory` runs them
at the pace the run declares: each admitted item runs as a one-shot coding
agent or, for a workflow `run` step, a POSIX shell command. Agent inference
goes through the [fleet's gateway](../commands/gateway.md), which routes by
the model the item names; shell steps make no inference request. The outcome
is recorded beside the file. The factory knows nothing of the fleet's shape;
it reads the fleet file, where there is one, only to find that gateway, and
holds no node credentials of its own.

## What it takes

Three things, all described on their own pages:

- A [gateway](../commands/gateway.md) in front of the fleet, which is how
  each agent's requests reach it — named to the factory by `--gateway`,
  or by the fleet file's gateway section where no flag is given
- The gateway's token, in an environment variable — or the `.env` beside the
  fleet file, where the gateway comes from that file
- The run's own pace, where you want one bounded: `--concurrency`, or the
  `concurrency` section of [`factory.yaml`](../commands/factory.md#factoryyaml-environment-and-lifecycle-scripts)

## Starting the factory

```sh
export OPENAI_API_KEY=the-gateway-token
spinloop factory --gateway http://127.0.0.1:4100 --items ./work.yaml
```

Where the fleet file's [gateway section](../reference/fleet-file.md#gateway) names the gateway
— and you run from the directory the file lives in — the flag stands down:

```sh
spinloop factory --items ./work.yaml
```

It admits as many backlog items as its limits allow, and keeps running
through the queue until the file is empty of runnable work or you stop it. One
factory per items
file: a second one for the same file is refused while the first holds its lock.

## Workflows

Most items run a named sequence of steps rather than a single prompt.
Four workflows ship in the
[spinloop-workflows](https://github.com/spinloop-ai/spinloop-workflows)
repository, ready to reference by qualified ID:

| Workflow | Qualified ID | What it does |
| -------- | ------------ | ------------ |
| Bare | `spinloop-ai/spinloop-workflows/bare` | Focused task: inspect, change, test, report |
| Design-build-review | `spinloop-ai/spinloop-workflows/design-build-review` | Design (DESIGN.md), implement with tests, review (REVIEW.md) |
| BMAD | `spinloop-ai/spinloop-workflows/bmad` | Analyse, plan phases, implement with tests, review |
| OpenSpec | `spinloop-ai/spinloop-workflows/openspec` | Propose, apply approved tasks, archive with specs synced |

Reference one on an item with its `workflow` field:

```yaml
- id: fix-parser
  workflow: spinloop-ai/spinloop-workflows/design-build-review
  dir: ./parser
```

To give every item the same workflow unless it names its own, set the
default in `factory.yaml`:

```yaml
workflow:
  default: spinloop-ai/spinloop-workflows/bare
```

An item's own `workflow` always wins over the default. See
[the workflows guide](workflows.md) for the full format, per-step tags,
and failure and resume semantics.

## Managing the factory

Once the factory is running, you drive it from the shell, from your issue
tracker, or from a live board.

### From the shell

The [`spinloop work`](../commands/work.md) family drives the
factory through the run's [work list API](../commands/factory.md#the-work-list-api):
`work list` reports every item with its state — one plain line per item, the
step a workflow item is on beside them, a dash where a value is absent;
`work logs <id>` (`-f` to follow) prints an
item's kept output, the agent's own and the factory's notes; `work abort <id>` stops a running item and puts
it back in the backlog; `work retry <id>` does the same for a failed item; `work remove <id>` takes an item out of the file, its
state, and its log; `work priority <id> <n>` sets an item's priority.
The commands name the API's address
with `--url`, else the `SPINLOOP_WORK_API_URL` environment, and present its token, and a refusal reads
the way the API states it.

### From the board

`work board` draws the same list as a live kanban — a
column per state, with keys to add, abort, retry, remove, set a card's
priority, and tail an item's log without leaving the screen. This is the
richest way to watch a factory run: every state change visible as it
happens, every item's output one keystroke away.

### From your issue tracker

Operators can feed the factory straight from GitHub Issues with
[spinloop-ai/github-actions](https://github.com/spinloop-ai/github-actions):
issue events become items, so closing a ticket queues the fix and the
factory picks it up on its next pass.

### What the factory keeps

Beside the items file `spinloop` keeps:

- `<file>.state.json` — each item's state: `running` (with when it started),
  `done`, or `failed` (with the reason). An item with no entry is still
  in the backlog. A workflow item's record also carries its steps: the step
  it is on, and each step's state and times.
- `<file>.logs/<id>.log` — what the item's steps wrote, kept per item, plus
  the factory's own notes about the item: state changes appended as
  lines prefixed `spinloop: ` and stamped with a timestamp, so they read
  beside the agent's output. A clean interrupt and an abort's notes are
  there too — `interrupted, back in the backlog` — while a crash's recovery
  notes the item's fate there. A workflow item's log reads its steps in
  order, each step's output under the notes that marked its launch and its
  end.
- `<file>.logs/<id>/<step>.log` — a workflow step's own output, live while
  the step runs; the step's re-run stands beside the attempt before it in
  the item's log, its own file holding its latest attempt.
- `<file>.lock` — marks the factory working the file.

A failure is a record, not a retry: the item stays `failed` with its reason in
the state, and the factory moves on to the next. Read the state and the
item's log to see what went wrong; fix the item and give it a new `id` to run
it again — or, for a workflow item that failed a step, `work retry <id>`,
which resumes at the failed step.

## Feeding the factory

Append an item to the file, by hand: a running factory re-reads the file
when it changes, and the new item enters the backlog on the next pass, ranked
by its priority. Or, against a running factory, with
[`spinloop work add`](../commands/work.md) — the item's fields as flags, sent to
the [work list API](../commands/factory.md#the-work-list-api) the run
serves, which applies the file's validation on them:

```sh
spinloop work add --url http://127.0.0.1:4010 --id fix-parser \
  --prompt "fix the failing tests" --dir ./parser --model qwen3-27b
```

The equivalent API request uses the `prompt` JSON field:

```sh
curl -fsS -X POST -H 'Content-Type: application/json' \
  -d '{"id":"fix-parser","prompt":"fix the failing tests","dir":"./parser","model":"qwen3-27b"}' \
  http://127.0.0.1:4010/v1/items
```

The old `--instructions` flag and `instructions` JSON field are not aliases;
use `--prompt` and `prompt` instead.

An item's `id` is its identity for life: the state beside the file keeps one
record per `id`. To change what a finished item does, change its `prompt`
and `dir` — the record is kept, so the factory will not run it again.
To make it run once more, give it a new `id`. An item naming a
[workflow](workflows.md) enters through the items
file: the add path carries plain items.

While a run is working, the run's view of the items is the source of truth,
and `spinloop work add` is that addition over the API — an item the run adds
is run on its next pass, like any item the file carries. The API is also
how a client watches the backlog move and acts on it: the list with each
item's state, an item's kept output, a removal of an item the operator no
longer wants, and an abort of one that is running —
[`spinloop work`](../commands/work.md) being that client from the shell.

## The items file

A list of items, in the order they sit in the backlog:

```yaml
- id: fix-parser
  prompt: |
    The parser rejects a trailing newline in .spin files. Fix it and add a
    regression test.
  dir: ./parser
  model: qwen3-27b

- id: docs-refresh
  prompt: Refresh the README against the current flag set.
  dir: .
  model: qwen3-27b
  priority: 1

- id: nightly-bench
  prompt: Run the benchmark suite and record the figures.
  dir: ./bench
  model: qwen3-27b
  tags: [kind=batch]
```

| Field          | What it is                                                             |
| -------------- | ---------------------------------------------------------------------- |
| `id`           | The item's name: unique in the file, and the key of its record in the state beside it |
| `prompt` | What the item's agent is told to do. Beside a `workflow`, it is appended to the first subsequent agent step instead |
| `workflow`     | The [workflow](workflows.md) the item runs: a local name from workflows.yaml or a qualified repository/path ID. An item carries `prompt`, a `workflow`, or both; an item with neither is refused unless `factory.yaml` sets `workflow.default` |
| `dir`          | The item's directory — the step works in its `workspace/` scratch (see [Self-contained items](#self-contained-items)). Created where the factory runs with `--create-item-dirs` |
| `model`        | The model the item's agent steps run against, as the gateway serves it. The gateway routes by model; name none and the item runs the run's default — factory.yaml's `model:` — and an item neither source can name is refused, naming both. Shell steps make no model request |
| `tags`         | `key=value` pacing labels the run's concurrency limits count — nothing else reads them |
| `priority`     | Higher runs first. A file that states none runs in file order          |

A file the factory cannot parse stops it before it works an item, naming
the fault. An item itself carries `prompt` or `workflow`; `run` belongs
to a workflow step, not to an item or the add API. The old item-level
`instructions` field is refused rather than accepted as an alias for
`prompt`.

## Self-contained items

An item's workspace starts clean. Every attempt begins by mirroring into
the scratch exactly the files the item's last clean attempt ended with —
and an empty directory where there is none yet. The factory never seeds
a workspace: if `dir/workspace/` already holds files when an item is
admitted for the very first time (an old pre-seeded checkout, a manual
run's remains), they are moved whole to `dir/relocated-<stamp>/`, the
move noted in the item's log, and the attempt starts without them.

So an item brings what it works on in its prompt. A repository,
for instance:

```yaml
- id: fix-parser
  prompt: |
    Clone https://github.com/acme/parser into ./repo and work there.
    The parser rejects a trailing newline in .spin files. Fix it and add
    a regression test.
  dir: ./parser
  model: qwen3-27b
```

What a clean attempt ends with — the clone, the fix, the test — is the
item's durable state: a workflow's next step finds the repository already
mirrored in and must not clone it again; an item that fails or is stopped
stores nothing, and its retry starts clean, clone included. The store
itself is the run's choice — a directory beside the item on the factory
host, or a bucket the step reaches wherever it runs — and
[the workspace store guide](workspace-store.md)
says how each works.

## Stopping and restarting

Interrupt the factory (Ctrl-C) and it stops its running steps cleanly:
the items go back to the backlog, and the next run picks them up where the
file left off. A workflow item goes back at the step it was on, the steps
before it standing done — the next run runs the unfinished step, not the
workflow again. A factory that dies uncleanly leaves its items marked
`running`; the next run records plain items `failed` rather than work them
twice, and resumes a workflow item at its first step not done, noting the
resumption in the item's log.

## What it does not do

It never starts or stops a node, and it reads no topology: a stopped node
behind a model is started by the gateway's own
[wake policy](../reference/fleet-file.md#waking), the same as any other gateway request.
It does not re-run an item that has ended, finished or failed, and its run
holds no node credentials: the gateway is its only view of the fleet, the
fleet file giving only the gateway's address.

## Where next

- [`spinloop factory`](../commands/factory.md) — the full command reference, and
  the [work list API](../commands/factory.md#the-work-list-api) a client drives the factory through
- [The factory files](../reference/factory-files.md) — the reference for `work.yaml`, `factory.yaml`, `workflows.yaml` and `context.yaml`
- [`spinloop work`](../commands/work.md) — the factory driven from the shell,
  through the run's work list API: add, list, logs, abort, retry, remove,
  priority, and the live [`board`](../commands/work.md#watching-the-board)
- [The workspace store](workspace-store.md) — how an item's files survive
  between attempts and steps, on the host or in a bucket
- [The fleet file](../reference/fleet-file.md) — the gateway section, and waking
- [The gateway](../commands/gateway.md) — the front door the factory works through
