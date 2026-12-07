# Design

## Context

See proposal.md — Why. The constraints that shape the approach:

- The gateway already routes every completion request by the `model` the
  request names (`internal/gateway`: `handleCompletion` → `cfg.Choose`),
  waking a node where the fleet allows. The orchestrator's node matching
  (`internal/orchestrator`: `Match`, `rankBy`, wake filtering) only ever
  decided which model name the agent asked for — the gateway re-decided the
  node per request.
- `/v1/fleet` has consumers besides the orchestrator — the fleet dashboard
  (`cmd/spinloop/dashboard_gateway.go`) and `gateway show`
  (`cmd/spinloop/gateway_hosting.go`) — so the endpoint and its node facts
  stay; only the orchestrator stops reading it.
- `harness.yaml` is already the orchestrator's own config
  (`internal/orchestrator/harnessconfig.go`: harness, dispatch, baseDir,
  env, startup/shutdown), and the command already reconciles flag-over-field
  for `--harness` and `--dispatch`. Concurrency joins that pattern.
- The fleet file's `concurrency` section (`internal/fleet/config.go`) has
  exactly one consumer today: the orchestrator, via the topology. The
  gateway never enforces it.
- Both example suites (`examples/fleet-docker`, `examples/gateway-docker`)
  run per PR in CI; `gateway-docker`'s `run-tests.sh` exercises the
  orchestrator end to end, including a `"node": "node-a"` state assertion
  and the fleet file's `concurrency.total`.

## Goals / Non-Goals

**Goals:**

- The run holds no fleet-topology code or data: no `Topology`/`Node` types,
  no matching, no ranking, no wake filtering, no `/v1/fleet` read.
- The run's only gateway contact is a health check (startup and per pass)
  plus the agents' own requests.
- Limits are the run's own config: harness.yaml's `concurrency` section,
  overridden by `--concurrency` for the total.
- Everything that showed a node shows the item's model instead: records,
  work list API, `work list`, the board, the run's log lines.
- The fleet file refusing a `concurrency` section it no longer reads, rather
  than silently ignoring one.

**Non-Goals:**

- Changing how the gateway routes, wakes, or reports topology (beyond
  dropping the concurrency field).
- Removing node tags from the fleet file — they stay as descriptions the
  topology reports.
- Per-model concurrency limits, or flags for per-tag limits (per-tag limits
  are harness.yaml-only).
- Validating an item's model against what the fleet serves — the gateway is
  the judge, at request time.

## Decisions

### 1. The item carries `model`; dispatch takes no node

`Item` gains a required `Model` (validated with the item's other required
fields, naming the item). `Launcher.Launch` loses its `Node` parameter —
`Launch(item Item, logPath string)` — and `resolvePlan` takes the model from
`item.Model` (an empty one is already refused by parse-time validation).
Both backends (bare, docker) change the same way; the provider block stays
keyed and named by the gateway, its model now the item's.

*Alternative considered*: a run-level default model (flag or harness.yaml)
with items overriding it. Rejected: a mixed backlog is the point, and a
required per-item model fails loudly at parse time instead of silently
running every item against one model.

### 2. A health checker replaces the topologist

`internal/orchestrator`'s `Topologist` interface and `GatewayTopologist`
(`gateway.go`, `topology.go`) are removed and replaced by a small health
reader — `GET /health` with the gateway's bearer token, on the run's
existing tick: once before the first pass (its failure ends the command,
naming the gateway, upholding "a gateway it cannot reach … SHALL stop the
command") and once per pass (its failure ends the run, naming the gateway).
The check is liveness of the endpoint the run dispatches to, not fleet
state: it contacts no node and reads nothing about the fleet.

On a mid-run health failure the run takes the **clean end** — stop the
agents, put their items back in the backlog, save — the same end a clean
interrupt gets. Today's topology-failure path saves and returns, orphaning
in-flight agents whose items then read as failed on the next start; the
agents are doomed anyway (their requests die with the gateway), and the
requeue loses no work.

*Alternative considered*: no health check at all — a dead gateway surfaces
only through failed agents. Rejected: it would drop the spec'd fail-fast
behaviour and keep launching agents into a dead gateway until the backlog
drained.

### 3. Limits: harness.yaml section, `--concurrency` flag over it

harness.yaml gains a `concurrency` section — `total` (positive int) and a
`tags` map from `key=value` tag to positive int limit — parsed and validated
beside harness.yaml's other fields (`harnessconfig.go`), refused before the
command works an item naming the entry. The command takes `--concurrency <n>`
(the total only — a scalar flag cannot express per-tag limits) and resolves
flag-over-section the way `--harness`/`--dispatch` already do. The resolved
value is passed to the run as a plain `Concurrency`-shaped value in
`orchestrator.Config`; the run holds no file. `Admits` keeps its shape,
reading the resolved limits instead of `topo.Concurrency`; `Match`,
`carriesAll` and `rankBy` are deleted.

The limits type lives in `internal/orchestrator` (it is the orchestrator's
now). `fleet.SplitTag` stays the shared tag-naming helper for item-tag
validation.

*Alternatives considered*: the gateway reporting the limits (rejected — the
user's direction is that the orchestrator reads no fleet state at all, and
the limits are the run's pace); the command reading them from the fleet file
(rejected — same reason, and it would keep a fleet-file fact reaching the
run); flags alone (rejected — two places to declare one thing; the fleet
file's section is removed instead).

### 4. The fleet file refuses `concurrency`, and loses it

`fleet.Config` loses its `Concurrency` field, its validation, its
`TagLimit`/total helpers, and the gateway's reporting of it (`internal/fleet`,
`internal/gateway`'s topology types and handler). A fleet file that still
declares a `concurrency` section SHALL fail to parse, naming the section and
the move to harness.yaml — a typed placeholder field detects the declaration
and errors; silently ignoring a declared limit would pace the run at nothing
while the operator believes it is paced.

### 5. Records and views: node out, model in

`ItemState` loses its `Node` field — the record holds state, times and the
failure's reason, as before. Old state files carrying a `node` key load
unchanged (the unknown key is ignored; a record left `running` still reads
as interrupted on the next start, as today), so no state migration is
needed. `ItemView` gains `Model` (joined from the item, like its other file
fields) and loses `Node`; the work list table, the startup table, the board
card and detail, and `work list`'s columns show the model. The run's log
lines lose the node: `item launched item=… model=…`, `item ended item=…
state=…`, `item aborted item=…`.

### 6. Work commands and board

`work add` gains `--model` (the API's validation requires it, so the command
requires it too) and keeps `--tags` as the pacing labels they now are. The
board's add form carries the model field — six fields, four marked required
— and a running card shows the model it runs against. The board's detail
view gains nothing: it shows the item's fields and record, and the model is
the item's own field, visible in the file.

### 7. The main spec's Purpose is edited directly

`fleet-orchestrator`'s Purpose still says the command "reads the fleet's
topology from the fleet's gateway". A delta cannot change a Purpose, so the
apply step edits `openspec/specs/fleet-orchestrator/spec.md`'s Purpose
paragraph directly — the sanctioned path — as one of its tasks.

## Risks / Trade-offs

- [An item naming a model nothing serves now fails at its agent's first
  request instead of waiting in the backlog] → the gateway's refusal is
  descriptive (it names the node that would serve the model and the command
  that would start it) and is kept in the item's output; failing on a typo
  beats waiting forever, and waking still covers the stopped-node case.
- [Existing `work.yaml` files stop parsing without a `model`] → the error
  names the item and the missing field; examples and docs are updated in the
  same change.
- [Existing fleet files with `concurrency` stop parsing] → deliberate: the
  error names the section and its new home in harness.yaml, so the operator
  moves it rather than losing the pace silently.
- [Per-tag limits lose their node meaning — a tag now groups items, not
  hardware] → accepted by direction: the tags are pacing labels, and the
  fleet file's node tags remain for the topology to report.
- [The board's add form grows a sixth field] → mechanical; the form already
  marks required fields and guards the optional ones.
- [A mid-run gateway failure now requeues in-flight items instead of
  orphaning them] → an improvement, but a behaviour change: items that were
  about to finish are re-run from the top. Same contract a clean interrupt
  already carries — no work lost, none run twice.

## Migration Plan

One change, one merge: code, specs, docs and examples move together.

1. Operator-facing migration, all named by errors: add `model:` to each
   work item; delete the fleet file's `concurrency` section (the parse
   error names harness.yaml as its home); declare the pace in harness.yaml
   or pass `--concurrency`.
2. State files need no migration (decision 5).
3. Rollback is a revert: the previous binary reads the old shapes, and a
   state file written by the new code loads under it (the record's fields
   are a subset).

## Open Questions

None that do not change the specs, the approach, or the tasks.