# Proposal

## Why

Each work item today carries one `instructions` string and runs as a single
one-shot agent. Multi-phase work — design, then implementation, then review —
means either one very long prompt or several items the operator sequences by
hand (issue #337). A workflow lets an item declare an ordered sequence of
steps that the factory runs in order, each as its own agent invocation in the
item's workspace, with per-step state so a restart resumes rather than fails.

## What Changes

- `factory.yaml` MAY carry a `workflows:` section — named, ordered step
  definitions. Each step has a `name`, its own `instructions`, and optional
  `tags` naming the nodes that step needs.
- A work item MAY name a workflow (`workflow: <name>`) instead of carrying
  `instructions`. An item carries exactly one of the two.
- An admitted workflow item runs its steps in order, one at a time, each step
  as its own one-shot agent in the item's `workspace` — so step N's files are
  visible to step N+1 with nothing extra wired up. No step's output is fed
  into another step's prompt; steps are linked by their files. The sequence
  is a straight line: no loops, no branches.
- Each step matches nodes on its effective tags — its own where it declares
  them, the item's otherwise — and is admitted through the same matching,
  limits and wake machinery as any item. An item counts against the fleet's
  limits only while a step is in flight; between steps it holds no slot.
- Step-level state lives beside the items file: which step the item is on and
  each step's outcome. A failed step fails the item, naming the step;
  `work retry` resumes at the failed step rather than restarting. A clean
  interrupt and a restart both resume a workflow item at its first step not
  done — completed steps are never run twice. Plain items behave exactly as
  today (a restart still records a left-running item failed).
- Each step's agent output is kept per step; the item's kept log — what
  `work logs`, the work list API, follow and the board's detail read — shows
  the workflow's output in step order, with the run's notes in the order they
  were made.
- Visibility: the run's view, the work list API's list, and the `spinloop
  work list` table (with a new STEP column) carry each workflow item's
  current step and the steps' progress; `spinloop work board` cards show the
  step a workflow item is on, and the detail shows each step's state and
  timings.
- Adding a workflow item through `work add` / the API's add path is out of
  scope: the add path carries plain items and refuses a request naming a
  workflow. Per-step model choice is deferred to its own follow-up issue.

## Capabilities

### New Capabilities

- `work-workflows`: named workflow definitions in factory.yaml; an item
  naming a workflow; per-step execution, matching, state, logs and resume;
  the current step in the run's view.

### Modified Capabilities

- `fleet-factory`: work items may name a workflow instead of instructions;
  matching, admission, running, lifecycle/recovery, interrupt, abort, retry
  and the state notes take steps into account; the add path refuses a
  workflow item.
- `work-commands`: `work list` shows each workflow item's current step (new
  STEP column in the table and the plain line).
- `work-board`: cards show the step a workflow item is on; the detail shows
  the steps' progress.
- `agent-dispatch`: an agentcore item runs one invocation per step; each
  step's kept output is that invocation's JSON; an item's own directory copy
  of its log carries the workflow's output in step order.

## Impact

- `internal/factory`: `items.go` (the `workflow` field and validation),
  `factoryconfig.go` (the `workflows` section), `state.go` (step progress in
  the record, per-step log paths, recovery), `worklist.go` (per-step
  admission, flight, finish/abort/retry/interrupt, the assembled item log),
  `dispatch.go` + the docker/agentcore backends (a step's instructions are
  the prompt; the step's log path), `api.go`/`ItemView` (the step and the
  steps' progress; the add refusal).
- `cmd/spinloop`: `work.go` (the STEP column), `work_board_model.go` /
  `work_board_render.go` (the step on the card and in the detail),
  `factory.go` (the startup checks and help text).
- Docs: `docs/guides/work-items.md`, `docs/commands/factory.md`,
  `docs/commands/work.md`, and the board's docs page.
- No breaking change: items without a `workflow` behave exactly as today, and
  a factory.yaml without a `workflows` section is unchanged.
