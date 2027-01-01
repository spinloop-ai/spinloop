# A backlog that runs a workflow

[`spinloop factory`](../../docs/commands/factory.md) working a
[workflow](../../docs/guides/workflows.md) in miniature: one item that
runs a named, four-step workflow — a POSIX shell `prepare` step followed
by design, implement and review agent steps — and one plain item beside
it, for contrast. Every step works in the item's workspace, and the
workspace's files are the handoff between them.

This example holds no gateway of its own: it points at
[`examples/gateway-docker`](../gateway-docker/), which is real enough for
this — a real `spinloop gateway` in front of two real daemons, answering
OpenAI-shaped chat completions from a fake engine. An opencode launch
through it gets back a real (canned) reply, not a connection refused.
The agent steps use that launch; `prepare` runs its multiline `run` command
with POSIX `/bin/sh -c` and makes no inference request.

```sh
# once, in examples/gateway-docker/
cp .env.example .env
docker compose up -d --build
set -a && . ./.env && set +a

# from this directory — picks up ./work.yaml, ./factory.yaml and
# ./workflows.yaml, all by being the defaults beside the command
spinloop factory --fleet ../gateway-docker/fleet.yaml -l
```

In another terminal, watch the steps move:

```sh
spinloop work list --url http://127.0.0.1:4010
```

The workflow item's STEP column reads `prepare`, then `design`, then
`implement`, then `review` as the run works it — and between steps, where
no step is in flight, the item counts against none of the fleet's limits,
so the plain item beside it can be admitted in the gap. When the last step
ends, the item is done, and its kept log reads the four steps in order —
each step's output under the run's notes that marked its launch and its
end:

```sh
spinloop work logs --url http://127.0.0.1:4010 add-release-notes
```

Each step's own output stands beside the items file too, under the item's
name in the logs directory:

```sh
ls work.yaml.logs/add-release-notes/   # prepare.log  design.log  implement.log  review.log
```

The shell step prints the fixed non-secret metadata contract:
`SPINLOOP_WORKFLOW`, `SPINLOOP_STEP`, `SPINLOOP_ITEM_ID`,
`SPINLOOP_WORKSPACE`, `SPINLOOP_STEP_INDEX` (1-based),
`SPINLOOP_STEP_COUNT` and `SPINLOOP_DISPATCH`. It does not receive
credentials or the factory environment. See the
[workflow guide](../../docs/guides/workflows.md#shell-steps-and-their-environment)
for the variable meanings and the AgentCore redeploy requirement.

Interrupt the run mid-workflow (Ctrl-C in its terminal) and the item goes
back to the backlog at the step it was on — earlier steps standing done,
the interrupted step to run again — the next start resumes there rather
than re-running the workflow. A step that ends in error fails the item,
naming the step and the reason; `spinloop work retry --url
http://127.0.0.1:4010 add-release-notes` resumes at the failed step, the
completed steps not run twice.

The files the steps exchange travel by the item's [workspace
store](../../docs/guides/workspace-store.md): every step works a `workspace/`
scratch mirrored exactly from the store and syncs back only on a clean end,
so `design` finds `SETUP.txt` because `prepare` ended cleanly with it, and
`implement` finds `DESIGN.md` because `design` ended cleanly with it — and
an aborted or failed step stores nothing, leaving the retry the state the
last clean step left, never its wreck. This run uses the local store: a
`workspace-store/` beside each item's scratch.

The steps declare no tags: a step's tags pace it against the run's
[concurrency](../../docs/commands/factory.md#factoryyaml-environment-and-lifecycle-scripts)
limits, and this example is one workflow working alone with nothing to pace
against. Where a heavy step should not run beside its like, give it a tag —
`tags: [gpu=a100]` — and cap that tag in `factory.yaml`; see the [workflows
guide](../../docs/guides/workflows.md#per-step-tags) for the rule.

## A default workflow for default-only items

[`default-factory.yaml`](default-factory.yaml) sets `workflow.default` to the
local `design-build` workflow, and [`default-work.yaml`](default-work.yaml)
contains an item with neither a prompt nor a workflow. With the gateway
stack running, use that configuration and backlog explicitly:

```sh
spinloop factory --fleet ../gateway-docker/fleet.yaml \
  --factory-config default-factory.yaml --items default-work.yaml -l
```

At dispatch the item inherits `design-build`; its authored item and API view
remain without a `workflow` field. An item with its own workflow would use that
instead. The main [workflows guide](../../docs/guides/workflows.md#a-default-workflow-at-dispatch)
also shows a qualified repository/path default.

## Repository-backed workflow IDs

[`remote-work.yaml`](remote-work.yaml) is an optional backlog showing the same
workflow referenced in two forms: the short GitHub ID
`spinloop-ai/spinloop-workflows/design-build-review` and the SSH ID
`git@github.com:spinloop-ai/spinloop-workflows/design-build-review`. With the
gateway stack running and network access to GitHub, run:

```sh
spinloop factory --fleet ../gateway-docker/fleet.yaml --items remote-work.yaml -l
```

The factory fetches missing workflows into its local cache. The main
[workflows guide](../../docs/guides/workflows.md#repository-backed-workflow-ids)
also shows an SSH ID from another organisation, and the
[workflow command reference](../../docs/commands/workflow.md) explains
`spinloop workflow ls`, `pull`, `show`, and `rm`.

## The files

| File | What it is |
| --- | --- |
| [`work.yaml`](work.yaml) | The backlog: one item naming the `design-build` workflow — in place of carrying its own prompt — and one plain item beside it. |
| [`remote-work.yaml`](remote-work.yaml) | An optional backlog with the official workflow referenced by short GitHub and SSH IDs. |
| [`default-work.yaml`](default-work.yaml) | A default-only item with neither a prompt nor a workflow. |
| [`default-factory.yaml`](default-factory.yaml) | The optional `workflow.default: design-build` configuration used by that item. |
| [`workflows.yaml`](workflows.yaml) | The `design-build` workflow's four steps: a multiline POSIX `run` step and three `prompt` agent steps. Read automatically, beside factory.yaml; `--workflows` names one elsewhere. The steps' files are the handoff, carried by the items' [workspace store](../../docs/guides/workspace-store.md). |
| [`factory.yaml`](factory.yaml) | The dispatch backend, harness, default model and base directory the run reads. |

## See also

- [Workflows: an item's steps in order](../../docs/guides/workflows.md) —
  the format, shell metadata, per-step tags, and the failure and resume
  semantics in full
- [`examples/factory/`](../factory/) — the same gateway, a plain one-item
  backlog, and `factory.yaml`'s own environment and lifecycle fields
- [`examples/gateway-docker/`](../gateway-docker/) — the gateway this points
  at, and what is real and fake about it
- [`spinloop factory`](../../docs/commands/factory.md) — the command this
  example drives
- [`spinloop work`](../../docs/commands/work.md) — the backlog driven from
  the shell: list, logs, abort, retry — and the board, where the workflow
  item's card shows the step it is on
