# The factory files

[`spinloop factory`](../commands/factory.md) works a backlog of items against a
[fleet](fleet-file.md), and four small declarative files shape how it does
so. Together they are meant to be committed: they name the work, the pace,
and the environment, and they hold **no secrets** — a token is named by the
environment variable that holds it, never written in a file.

| File | What it carries |
| ---- | --------------- |
| [`work.yaml`](#the-items-file-workyaml) | The backlog: the items to work, each with its prompt or workflow, directory and model |
| [`factory.yaml`](#factoryyaml) | The run's own configuration: dispatch backend, harness, concurrency limits, environment, lifecycle scripts, state and workspace stores |
| [`workflows.yaml`](#workflowsyaml) | Named sequences of steps an item can run instead of carrying its own prompt |
| [`context.yaml`](#contextyaml) | Reusable context — skills and repositories — that workflows can select by ID |

All four are optional. A factory run with none of them works the items file
it is given exactly as it always did; each file adds its own axis without
changing the others.

## The items file: `work.yaml`

The backlog itself — a list of items, each with an id, the prompt its agent
is given (or the workflow it runs), its own directory, and the model it runs
against:

```yaml
# work.yaml — the backlog
- id: fix-the-parser
  prompt: fix the failing tests
  dir: ./parser
  model: qwen3-27b

- id: add-release-notes
  workflow: design-build       # a workflow from workflows.yaml, instead of a prompt
  dir: ./release-notes

- id: bump-the-deps
  prompt: run the dependency upgrade and resolve the breakages
  dir: ./
  priority: 10                 # optional; higher first
  tags:                        # optional; pacing labels the concurrency limits count
    - kind=batch
```

The file is found at `./work.yaml` in the working directory, or named with
`--items <path>`. It is re-read while the factory runs: a new item enters
the backlog, and an item dropped from the file keeps its recorded end.

### Fields

| Field      | Required? | Meaning |
| ---------- | --------- | ------- |
| `id`       | yes       | Unique in the file; the state and the per-item log are keyed by it. No path separators or dot segments |
| `prompt`   | one of `prompt`/`workflow` | The task the agent is given, whole. Beside a `workflow`, the item's brief is appended to the first subsequent agent step |
| `workflow` | one of `prompt`/`workflow` | A [workflow name](#workflowsyaml) from `workflows.yaml`, or a qualified repository/path ID — a named sequence of steps in the item's workspace |
| `dir`      | yes       | The item's own directory: everything the factory keeps about that item's launch lives under it |
| `model`    | no        | The model the item's agent runs against, as the gateway serves it; the run's default (`factory.yaml`'s `model:`) when absent |
| `priority` | no        | An integer, higher first; items of one rank go in file order |
| `tags`     | no        | `key=value` pairs, pure pacing labels: the run's [concurrency limits](#concurrency) count the items carrying a tag against that tag's limit |

An item carries `prompt`, a `workflow`, or both — with both, the item's
prompt is appended to the first subsequent agent step's own prompt; later
agent steps carry their definitions alone, and shell steps run unchanged.
An item with neither is a fault naming the item unless `factory.yaml` sets
[`workflow.default`](#the-workflow-section). The old item-level
`instructions` field is refused rather than accepted as an alias for
`prompt`.

See [Run a software factory](../guides/software-factory.md) for the full walkthrough, and
[`spinloop factory`](../commands/factory.md#the-items-file) for what the run
keeps beside the file.

## `factory.yaml`

The run's own configuration — the environment and lifecycle an item's step
runs in, the pace the backlog is worked at, and where the work and its files
live. Found beside the items file by default, or named with
`--factory-config <path>`. Where neither is present, nothing changes.

```yaml
# factory.yaml — the run's own configuration
dispatch: bare              # optional; bare (default), docker, fargate or agentcore
harness: opencode           # optional; the way --harness/-H names one
model: qwen3-27b            # optional; the run's default model for items naming none
baseDir: .                  # optional; where relative item dirs resolve against

# How many items may be in flight at once, fleet-wide and per tag.
# --concurrency on the command line wins over the total; the per-tag
# limits stand whatever the flag says.
concurrency:
  total: 2
  tags:
    kind=batch: 1

# The workflow an item inherits at dispatch when it names no workflow of
# its own. A local workflows.yaml name or a qualified repository/path ID.
workflow:
  default: design-build

# Environment variables added to every agent launch under bare, docker
# and fargate. Values are literal — there is no ${VAR} expansion. An entry
# naming the same variable the gateway's token is presented under is
# refused, naming it, before the command works an item.
env:
  GH_TOKEN: ghp_your_token_here
  GIT_AUTHOR_NAME: spinloop-agent

# Runs before the harness, in the item's workspace directory. A non-zero
# exit fails the item, naming the script, before the harness ever runs.
startup: |
  git config --global user.name "$GIT_AUTHOR_NAME"
  git config --global --add safe.directory "$PWD"

# Runs once the harness has ended — done, failed, or aborted alike —
# provided startup ran at all.
shutdown: |
  echo "item finished at $(date -u +%FT%TZ)"

# Where the work lives: the items, records, abort asks and lease.
# Absent, every part stands beside the items file (the file state).
state:
  store: dynamodb           # file (default) | dynamodb
  table: spinloop-state     # required with dynamodb
  namespace: nightly-sweep  # required with dynamodb: the work's name across machines
  logs-bucket: my-factory-logs   # optional; mirrors kept logs to S3
  logs-prefix: logs              # optional; default "logs"

# Where items' files live between attempts — the durable workspace store.
# Absent, the local store: workspace-store/ beside each item's scratch.
workspace:
  store: s3                 # local (default) | s3
  bucket: my-workspaces     # required with s3
  prefix: workspaces        # optional; default "workspaces"
  create-if-not-exists: true  # optional; only `factory deploy` creates, never the factory
```

### Fields

| Field | Required? | Meaning |
| ----- | --------- | ------- |
| `dispatch` | no | The backend the run uses: `bare` (default), `docker`, `fargate` or `agentcore`. An explicit `--dispatch` wins over it |
| `harness` | no | The harness the bare, Docker and Fargate backends use, the way `--harness`/`-H` does. An explicit flag wins over it |
| `model` | no | The run's default model: items naming none run under it |
| `baseDir` | no | The directory an item's own relative `dir` resolves against, in place of the factory's working directory. A relative `baseDir` resolves against `factory.yaml`'s own directory |
| `concurrency` | no | The pace the run works its backlog at — see [Concurrency](#concurrency) |
| `workflow` | no | The run's default workflow — see [The `workflow` section](#the-workflow-section) |
| `env` | no | A map added to agent launches' environments under bare, docker and fargate. Not forwarded to `run` shell steps or the agentcore backend |
| `startup` | no | A shell script run before the agent or shell command, in the item's workspace directory (bare, docker, fargate) |
| `shutdown` | no | A shell script run once the agent or shell command has ended, provided `startup` ran at all (bare, docker, fargate) |
| `state` | no | Where the work lives — see [The `state` section](#the-state-section) |
| `workspace` | no | The durable workspace store — see [The `workspace` section](#the-workspace-section) |
| `dispatch-agentcore-project` | no | The AgentCore project the `agentcore` backend dispatches to, the way `--dispatch-agentcore-project` does |
| `dispatch-agentcore-runtime` | no | The custom AgentCore Runtime V2 name the `agentcore` backend invokes, the way `--dispatch-agentcore-runtime` does |
| `dispatch-agentcore-factory-api-url` | no | Overrides the per-attempt factory completion API address for `agentcore` |
| `gateway-patience` | no | How long a degraded run waits for the gateway before ending, as a duration such as `10m`. Empty waits indefinitely. `--gateway-patience` wins over it |
| `max-iterations`, `max-tokens`, `timeout-seconds`, `prompt` | no | Custom Runtime V2 deployment settings for `factory deploy`; the factory never reads these |

An explicit flag of the same name wins over each field, field by field.

### Concurrency

`concurrency` is the pace the run works its backlog at: the most items it
may have in flight at once, fleet-wide and per tag.

```yaml
concurrency:
  total: 2           # the most items in flight at once; absent bounds nothing
  tags:
    kind=batch: 1    # a per-tag limit, keyed the way tags are named (key=value)
    gpu=a100: 1
```

- **`total`** — the most items the run may have in flight at once. `--concurrency`
  on the command line wins over it.
- **`tags`** — bounds the items carrying each tag, keyed the way tags are
  named — a key and a value joined by `=`. A bound on a tag no item carries
  is accepted: it simply bounds nothing. The per-tag limits stand whatever
  `--concurrency` says; a scalar flag cannot express them.

The limits bound work items, not nodes — which is why they live in the run's
own config rather than in the fleet file — and the gateway's routing is no
concern of theirs. A workflow item counts only while a step is in flight,
and is paced on the step's effective tags — its own where it declares them,
the item's otherwise.

A total or per-tag limit that is not a positive whole number is refused
before an item is worked, naming the entry.

### The `workflow` section

```yaml
workflow:
  default: design-build
```

`default` is the workflow an item inherits at dispatch when it names no
`workflow` of its own. It is a local [`workflows.yaml`](#workflowsyaml) name
or a qualified repository/path ID, resolved through the same cache as an
explicit reference. An item's own workflow always wins; no default means no
assignment. The default is applied only to the dispatch copy: it is not
written into the authored items file, durable item row, or work-list API
view.

### The `state` section

By default a factory's durable state is the files beside the items file, and
the run is tied to the machine that holds them. The `state:` section puts
that state somewhere the process does not own, so a factory can die — be
killed, restarted, moved to another machine — and the next run picks the work
up with the same eyes.

```yaml
state:
  store: dynamodb           # file (default) | dynamodb
  table: spinloop-state     # required with dynamodb
  namespace: nightly-sweep  # required with dynamodb: the work's name across machines
  logs-bucket: my-factory-logs   # optional; mirrors kept logs to S3 (dynamodb only)
  logs-prefix: logs              # optional; default "logs"
  scratch: /var/tmp/factory      # optional; default: a namespace-named temp directory
```

| Field | Required? | Meaning |
| ----- | --------- | ------- |
| `store` | no | `file` (default) — the files beside the items file — or `dynamodb` — one namespace of one table |
| `table` | with `dynamodb` | The DynamoDB table holding the items, records, abort asks and lease |
| `namespace` | with `dynamodb` | The partition every row of this state stands under; names the work across machines |
| `logs-bucket` | no | Mirrors the kept logs to this S3 bucket; with `dynamodb` only |
| `logs-prefix` | no | Where in the logs bucket the mirrors stand; default `logs` |
| `scratch` | no | Where the host keeps the log files the launchers open while they run |

With `store: dynamodb` the backlog, the per-item records, the abort asks and
the single-writer lease all stand in one namespace of one table. The
`namespace` names the work, not the machine: the same namespace opened from
any machine that can reach the table is the same backlog. The foreground
factory creates nothing — the table and bucket, with read-write grants for
the run's identity, are the operator's to stand up; `spinloop factory
bootstrap` and `factory deploy` are the exceptions.

See [Where the work stands](../commands/factory.md#where-the-work-stands-the-state-section)
for the full contract.

### The `workspace` section

Every attempt works a **scratch** mirrored from the item's durable
**workspace store**, and the store is written back only when an attempt ends
cleanly. The `workspace:` section names that store — an axis chosen
independently of the dispatch backend.

```yaml
workspace:
  store: s3                 # local (default) | s3
  bucket: my-workspaces     # required with s3
  prefix: workspaces        # optional; default "workspaces"
  excludes:                 # optional; replaces the node_modules/.venv defaults
    - node_modules
    - target
  create-if-not-exists: true  # optional; only `factory deploy` creates, never the factory
```

| Field | Required? | Meaning |
| ----- | --------- | ------- |
| `store` | no | `local` (default) — a `workspace-store/` directory beside the scratch, on the factory host — or `s3` — one snapshot per item in a bucket |
| `bucket` | with `s3` | The S3 bucket holding one snapshot per item |
| `prefix` | no | Where in the bucket the snapshots stand; default `workspaces` |
| `excludes` | no | Name patterns the snapshot omits; the S3 store's defaults (`node_modules`, `.venv`) stand where the file names none |
| `create-if-not-exists` | no | The deploy's permission to stand the bucket up: `spinloop factory deploy` creates a missing bucket where the file says `true`. The default is `false` — the factory never creates a bucket |

The `agentcore` and `fargate` backends require `store: s3` — the local store
lives on the factory host, where a remote task cannot see it — and the
combination is refused at startup, naming the fix.

See [The workspace store](../guides/workspace-store.md) for the full lifecycle.

### Environment and lifecycle scripts

`env`, `startup` and `shutdown` shape the environment an item's step runs in
without building a new image. They apply under the bare, docker and fargate
backends; under `agentcore` there is no local process to wrap, and they do
not apply.

- **`env`** — a map added to agent launches' environments. Values are
  literal — there is no `${VAR}` expansion — so a real secret here is a real
  secret on disk; write the value your shell would otherwise export. An
  entry naming the same variable the gateway's token is presented under is
  refused, naming it, before the command works an item. It is not forwarded
  to a `run` shell step.
- **`startup`** — a shell script run before the agent or shell command, in
  the item's workspace directory, under the launch's full environment. A
  non-zero exit fails the item, naming the script, before the harness ever
  runs.
- **`shutdown`** — a shell script run once the harness has ended — done,
  failed, or aborted alike — provided `startup` ran at all. Both scripts'
  output joins the harness's own in the item's kept log, in the order they
  ran.

Shell steps (`run` in a workflow) receive only their fixed, non-secret
metadata variables — `SPINLOOP_WORKFLOW`, `SPINLOOP_STEP`,
`SPINLOOP_ITEM_ID`, `SPINLOOP_WORKSPACE`, `SPINLOOP_STEP_INDEX`,
`SPINLOOP_STEP_COUNT` and `SPINLOOP_DISPATCH` — and not the factory
environment, credentials, or `env` map.

### What the file refuses

A `factory.yaml` is checked when it is read, and a file that fails is
refused with the reason named:

- the old `instructions` field — rename it to `prompt`;
- a `workflows` section — the definitions moved to
  [`workflows.yaml`](#workflowsyaml), beside this file or named by
  `--workflows`;
- the removed managed AgentCore fields `dispatch-agentcore-harness`,
  `memory` and `skills` — use `dispatch-agentcore-runtime` and the custom
  runtime settings;
- a `concurrency` total or per-tag limit that is not a positive whole
  number, or a per-tag key that is not a `key=value` pair;
- a `workspace.store` other than `local` or `s3`, and an `s3` store with no
  `bucket`;
- a `state.store` other than `file` or `dynamodb`, a `dynamodb` store with
  no `table` or `namespace`, and a `logs-bucket` named without a shared
  state to carry the logs it mirrors;
- a `gateway-patience` that does not parse as a duration, or is negative.

## `workflows.yaml`

The named sequences of steps a work item can run instead of carrying its own
prompt — design, then implementation, then review. The file is a map of
workflow name to an ordered list of steps. Found beside the `factory.yaml`
the run read (or the items file, where there is no factory.yaml), or named
with `--workflows <path>`.

```yaml
# workflows.yaml — named sequences of steps
design-build:
  - name: prepare
    run: |
      set -eu
      printf 'workflow=%s step=%s item=%s\n' \
        "$SPINLOOP_WORKFLOW" "$SPINLOOP_STEP" "$SPINLOOP_ITEM_ID"
      printf 'ready\n' > SETUP.txt
  - name: design
    prompt: >
      Use SETUP.txt and design the release notes for the last release.
      Write the outline to DESIGN.md in this directory.
  - name: implement
    prompt: >
      Write the release notes from the outline in DESIGN.md, in this
      directory, to RELEASE_NOTES.md.
    tags: [gpu=a100]        # optional; paces this step under the matching limit
  - name: review
    prompt: >
      Review RELEASE_NOTES.md against DESIGN.md, in this directory. Fix
      anything in the notes that disagrees with the design.
```

An item references a workflow by name, in place of its own prompt:

```yaml
# work.yaml
- id: add-release-notes
  workflow: design-build
  dir: ./release-notes
```

A `workflow` value can instead be a qualified repository/path ID such as
`spinloop-ai/spinloop-workflows/design-build-review` or
`git@github.com:another-org/some-workflows/some-workflow`. The factory
resolves it through the same cache as [`spinloop
workflow`](../commands/workflow.md), fetching a missing workflow when needed.

### The object form: workflow-level context

A workflow can also be written in object form, carrying a `context` list
alongside its `steps` — the [context item](#contextyaml) IDs every step in
the workflow receives:

```yaml
# workflows.yaml — object form with context
design-build:
  steps:
    - name: design
      prompt: Design the thing; write the design to DESIGN.md.
    - name: implement
      prompt: Implement the design in DESIGN.md.
  context:
    - documentation
    - shared-library
```

The list form (a bare sequence of steps) and the object form are both
valid; the object form is needed only when the workflow selects context
items. Context is declared on the workflow, not on an individual step;
per-step `context` fields are rejected.

### A step

| Field    | Required? | Meaning |
| -------- | --------- | ------- |
| `name`   | yes       | Unique within the workflow, and safe as a file name — the step's output is kept under it |
| `prompt` | exactly one of `prompt`/`run` | The task that step's agent is given, whole — a one-shot agent invocation |
| `run`    | exactly one of `prompt`/`run` | A multiline POSIX `/bin/sh -c` command executed in the step's workspace instead of an agent prompt; no harness, no inference request |
| `tags`   | no        | `key=value` pairs, the way an item's are: a step that declares them is paced, for its own run, under the limits carrying them; a step that declares none is paced on the item's own `tags` |

Each agent step runs as its own one-shot invocation — its own launch, its
own session, its own kept log — in the item's own workspace, in the
workflow's order. A `run` step executes its commands in that same workspace
and keeps its own log without a harness or inference. The item's
[workspace store](#the-workspace-section) is the handoff between steps: each
step begins from exactly the files the steps before it ended cleanly with.

A `run` step receives these fixed, non-secret metadata variables:

| Variable | Value |
| -------- | ----- |
| `SPINLOOP_WORKFLOW` | The workflow's name |
| `SPINLOOP_STEP` | The current step's name |
| `SPINLOOP_ITEM_ID` | The work item's id |
| `SPINLOOP_WORKSPACE` | The workspace directory visible to the command |
| `SPINLOOP_STEP_INDEX` | The current step's 1-based position |
| `SPINLOOP_STEP_COUNT` | The workflow's total number of steps |
| `SPINLOOP_DISPATCH` | The selected backend: `bare`, `docker`, `fargate` or `agentcore` |

Credentials, tokens, the factory environment and `factory.yaml`'s `env` map
are not forwarded to shell commands.

### What the file refuses

A fault in the definitions fails the command before it works an item, naming
the workflow and the fault:

- a workflow with no steps;
- a step with no `name`, or a name that is not safe as a file name (no path
  separators, not `.` or `..`);
- a step name named twice in one workflow;
- a step with neither `prompt` nor `run`, both, or an empty one;
- the old `instructions` field — rename it to `prompt`, or use `run` for a
  shell step;
- a per-step `context` field — context is declared on the workflow;
- a tag that is not a well-formed `key=value` pair or names a key twice.

The definitions are read once when the command starts and held for the run:
an item naming a workflow `workflows.yaml` does not define fails the command
before it works an item, naming the item and the name.

See [Workflows: an item's steps in order](../guides/workflows.md) for the full
guide — failure and resume semantics, per-step tags, and what a workflow
item keeps and shows.

## `context.yaml`

Reusable context — skills and repositories — that workflows can select by
ID. Each entry has a required `id` and `source`; IDs must be unique across
both the `skills` and `repos` lists. Found beside `factory.yaml` (or beside
the items file when no factory configuration is loaded). An absent file is
an empty registry, not an error.

```yaml
# context.yaml — reusable skills and repositories
skills:
  - id: documentation
    source: git@github.com:example/agent-skills
  - id: review-checklist
    source: example/review-skills/checklists/review

repos:
  - id: shared-library
    source: git@github.com:example/shared-library
  - id: api-spec
    source: example/api-spec/openapi
```

### Fields

| Field | Required? | Meaning |
| ----- | --------- | ------- |
| `skills` | no | A list of skill entries, each with `id` and `source` |
| `repos` | no | A list of repository entries, each with `id` and `source` |

Each entry:

| Field | Required? | Meaning |
| ----- | --------- | ------- |
| `id` | yes | Unique across both lists; safe as a single path component — no `/`, `\`, `:`, whitespace, or `.git` |
| `source` | yes | A remote Git coordinate with an optional clean relative path — see [Source grammar](#source-grammar) |

### Source grammar

Sources accept the standard GitHub `owner/repo`, host-qualified,
SSH (`git@host:owner/repo`) and HTTPS forms, with an optional repository
path:

| Form | Example | Selects |
| ---- | ------- | ------- |
| `owner/repo` | `example/agent-skills` | GitHub repository root |
| `owner/repo/path` | `example/agent-skills/skills/review` | A subdirectory of the repository |
| `host/owner/repo` | `gitlab.com/example/agent-skills` | A non-GitHub host |
| `git@host:owner/repo` | `git@github.com:example/agent-skills` | SSH form |
| `https://host/owner/repo` | `https://github.com/example/agent-skills` | HTTPS form |

For a **skill** source, an omitted path selects the repository's `skills/`
directory and discovers its immediate child skills; an explicit path selects
one agentskills.io skill directory. For a **repository** source, an omitted
path selects the repository root; a path selects that subdirectory.

Credentials, URL query or fragment components, local or absolute paths, and
unsafe path components (`.` , `..`, `.git`, encoded escapes) are refused.

Selected repositories are cloned beneath `.spinloop/context/<id>/` in the
item workspace, and selected skills are exposed beneath `.agents/skills/`.
These factory-owned files are not synced back as user work.

A workflow selects context items by ID using the
[object form](#the-object-form-workflow-level-context) of a workflow
definition. Unknown or duplicate IDs fail before the workflow's first
launch; changing the selection under recorded step progress fails the item
rather than mixing context versions.

### What the file refuses

- an entry with no `id` or no `source`;
- an `id` that is not safe as a single path component;
- an `id` declared more than once across both lists;
- a `source` that is not a clean remote Git coordinate — credentials,
  queries, fragments, local paths, unsafe components;
- any entry field other than `id` and `source`;
- multiple YAML documents in one file.

## How the files find each other

The four files resolve beside one another, so a directory holding them all
needs no flags at all:

```
my-factory/
├── work.yaml         the backlog           (--items names one elsewhere)
├── factory.yaml      the run's config      (--factory-config names one elsewhere)
├── workflows.yaml    the workflow definitions (--workflows names one elsewhere)
└── context.yaml      the context registry  (found beside factory.yaml)
```

- `factory.yaml` is found beside the items file, or in the working directory
  where no items file is named.
- `workflows.yaml` is found beside the `factory.yaml` the run read (or the
  items file, where there is no factory.yaml).
- `context.yaml` is found beside `factory.yaml` when one was loaded, or
  beside the items file when it was not.

An explicit flag always wins over the co-located file.

## Examples

Runnable examples, each with a walkthrough:

- [`examples/factory/`](https://github.com/spinloop-ai/spinloop/tree/main/examples/factory) — a minimal backlog with `factory.yaml` shaping the environment
- [`examples/factory-workflows/`](https://github.com/spinloop-ai/spinloop/tree/main/examples/factory-workflows) — a four-step workflow with a shell `prepare` step and three agent steps
- [`examples/factory-state/`](https://github.com/spinloop-ai/spinloop/tree/main/examples/factory-state) — shared DynamoDB state and S3 log mirroring

## See also

- [`spinloop factory`](../commands/factory.md) — the command that reads these files
- [Run a software factory](../guides/software-factory.md) — the items file, the record, and the `spinloop work` family
- [Workflows: an item's steps in order](../guides/workflows.md) — the full workflows guide
- [The workspace store](../guides/workspace-store.md) — the durable store every attempt mirrors from
- [The `fleet.yaml` file](fleet-file.md) — the fleet the gateway routes through
