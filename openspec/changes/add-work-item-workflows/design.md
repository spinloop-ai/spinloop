# Design

## Context

See proposal.md — Why. The current shape that shapes this design:

- `internal/factory` works the backlog: `WorkList` (worklist.go) holds the
  items, the records (`state.go`, beside the items file), the in-flight
  children and one mutex; `pass()` admits, `finish()` records ends, the
  loop reaps → re-reads → passes → saves on a tick.
- A launch is `Launcher.Launch(item Item, logPath string)` — the
  bare and docker backends exec with the item's `Instructions` as the prompt
  and stream the child's output to `logPath`; the agentcore backend invokes
  the deployed harness and writes the invocation's JSON to `logPath`.
  `resolvePlan` (dispatch.go) is shared by the bare and docker backends.
  The gateway routes by the model the item names — the run knows no nodes.
- The item's log is one file, `<items>.logs/<id>.log`, opened append-only so
  the run's `spinloop: ` notes interleave with the agent's output (#346);
  the item's own directory keeps a copy, `<dir>/log`, written once the agent
  ends (`logCopyChild`).
- State recovery (OpenStore) records a left-running item failed; a clean
  interrupt removes running items' records; abort and retry remove the whole
  record.
- `factory.yaml` (factoryconfig.go) is read at startup and held: env,
  dispatch, harness, baseDir, scripts, agentcore fields.
- The work list API (api.go) answers `ItemView`s from the run's view;
  `spinloop work list`/`work board`/`work logs` are clients of it.

## Goals / Non-Goals

**Goals:**

- Run a named workflow's steps in order, each as its own one-shot agent
  launch, in the item's workspace, under every dispatch backend unchanged.
- Keep the existing surfaces — the work list API, `work list`/`logs`/`board`,
  the startup table — truthful for workflow items without new endpoints.
- Keep plain items byte-for-byte behaviour-identical: same files, same logs,
  same recovery, same admission.
- Resume, not fail: interrupt, crash and retry all continue a workflow item
  at its first step not done.

**Non-goals:**

- Per-step model choice (the issue's follow-up, with the decision model).
- Adding workflow items through `work add` / the API add path.
- Named workflows shared across items outside factory.yaml, inline `steps:`
  on items, loops and branches, per-step log addressing from the CLI
  (`work logs --step`).
- `spinloop runtime deploy` learning anything about workflows (the `workflows`
  section is inert to it, the way `env` is to `runtime init`).

## Decisions

### 1. Definitions live in factory.yaml's `workflows` section, held for the run

`FactoryConfig` gains `Workflows map[string][]WorkflowStep`
(`yaml:"workflows"`), validated when the command starts: step name required,
unique per workflow and safe as a file name (no path separator, not `.`/`..`
— step names become log file names), instructions required, tags well-formed
the way item tags are. Every item's `workflow` name is checked against the
definitions before the run works an item. The definitions are read once and
held, the way the rest of factory.yaml is — an edit takes effect on a
restart.

*Alternative considered:* a separate workflows file (one more file to find
and name), inline `steps:` on items (the user chose named workflows; a
reusable definition is the point), definitions in the items file (the file is
a YAML list — turning it into a map is breaking for every existing file).

### 2. The item carries the workflow's name; the record carries its steps

`Item`/`fileItem` gain `workflow`; validation is exactly one of
`instructions`/`workflow`. At each admission the run resolves the item's
current `workflow` name against the held definitions and compares the
resolved step names with the record's: no record → initialise the steps
from the definition; a record whose step names no longer match (the item's
field changed, or definitions changed across a restart) → fail the item,
naming the change. A step's instructions and tags are read from the
definition by name at the step's admission, so an edit to factory.yaml
takes effect on the next step after a restart, and an edit's absence can
never silently strand a record.

### 3. Admission is per step; the flight carries the step

`flight` gains the step it is running. `pass()` admits a workflow item when
its next step's **effective tags** — the step's own where it declares them,
the item's otherwise — leave the limits room, through the
existing `Admits` machinery; an item recorded running whose next
step is pending and that is not in flight is admissible exactly like that.
`Admits` counts an in-flight workflow item against the total and the
effective tags of its in-flight step. The loop's order (reap before pass)
lets a step's end chain into the next step's admission on the same pass
where the limits allow.

*Alternative considered:* holding the slot between steps (a step waiting on
a full tag limit would park a slot the rest of the backlog could use; the
user chose step-in-flight-only accounting).

### 4. `finish()` advances the record; the launch carries the step's instructions

On a step's success: the step is recorded done; where steps remain, the
record stays `running` with the next step pending and the item is no longer
in flight; the last step ends the item `done`. On a step's error: the item
is `failed`, naming the step and the reason. The dispatcher needs no step
awareness: the run hands `Launch` an `Item` value whose `Instructions` is
the step's, and the step's log path — the existing seam carries everything.

*Alternative considered:* a step-aware `Launcher` contract — rejected: the
backends gain nothing from knowing about steps, and the item-copy keeps all
three backends (and their test seams) untouched.

### 5. Logs: the canonical log accumulates, step files hold the live attempt

- Plain items: unchanged — `<items>.logs/<id>.log`, streamed live by the
  backend, truncated per launch.
- Workflow items: each step's launch gets `<items>.logs/<id>/<step>.log` —
  the step's latest attempt's output, live while the step runs (the backend
  streams there, truncated per launch, unchanged). The canonical
  `<items>.logs/<id>.log` becomes the run's own: the run appends every note
  to it — item-level and step-level, timestamped, `spinloop: `-prefixed —
  and appends a step's output to it when the step ends, under the notes that
  marked it. The agent never writes the canonical file for a workflow item,
  so there is no concurrent writer and no append-only juggling.
- The item's kept log — what `WorkList.Log`, the API, `work logs`, follow and
  the board's detail read — is the assembly: the canonical file's contents,
  plus the in-flight step's file appended while a step runs. The assembly
  only grows (a step's output moves from the live file into the canonical at
  its end, in the same order), so follow's prefix-suffix logic
  (work_logs.go) holds unchanged, retries included.
- The item's own directory copy (`<dir>/log`) for a workflow item is the
  assembly, rewritten by the run after each step ends — the backend's
  `logCopyChild` copy still runs for step children and is superseded by the
  rewrite; for plain items the copy is untouched.
- `Remove` deletes the item's log directory tree (`<id>/` under the logs
  dir) as it removes the log today.

*Alternative considered:* per-step files as the whole story with the API
assembling them (item-level notes would have no stable home — a step's
re-run truncates its file); one cumulative file the backends append to (the
backends open truncate-mode, and agentcore overwrites the whole file — a
contract change across three backends for no gain).

### 6. State: the record gains its steps; recovery resumes a workflow record

`ItemState` gains `step` (the step the item is on — the one in flight, else
the next pending) and `steps` (each step's name, state — pending/running/
done/failed — times, why). Old state files load unchanged: empty
`steps` means a plain record. `OpenStore`'s recovery branches on it: a
record with steps left running resumes — the running step goes back to
pending, the record stands, the recovery note lands in the canonical log
naming the step; a record without steps is failed today. A clean interrupt
and an abort preserve a workflow item's progress the same way (the in-flight
step back to pending, completed steps done); a plain item's record is
removed as today. `Retry` puts the failed step back to pending for a
workflow item and removes the record for a plain one.

### 7. Visibility rides the existing surfaces

`ItemView` gains `step` and `steps`; `Join` fills them from the record. The
API's list carries them; the table (`work list`, the factory's startup
table) gains a STEP column, a dash where an item names no
workflow, in the table and the tab-separated line alike. The board's card
shows the step and its position in place of instructions for a workflow
item; the detail shows each step's name, state and times. The API's
add path refuses a body naming a workflow (bad request, naming the items
file); `work add` grows no workflow flag.

### 8. Plumbing

`factory.Config` and `NewWorkList` take the validated definitions;
`runFactoryCommand` does the startup checks (definitions valid; every item's
workflow defined) before the API listens, failing the command the way it
fails on an unparseable items file. The gateway topology, matching, wake and
limits code are untouched — a step is an item's admission wearing different
tags.

## Risks / Trade-offs

- [The STEP column changes the piped output's shape] → the spec pins the new
  shape (work-commands delta); the proposal flags it; column order keeps
  STATE and NODE where they were, STEP inserted between.
- [A workflow item between steps shows `running` while holding no slot] →
  the board's Running column can hold an item that is not executing; the
  card shows the next step, and the record's step state is the truth. The
  alternative — a fifth state — ripples through every state-coloured surface
  for no behavioural gain.
- [Upgrading mid-workflow: a record written without steps meets a new
  binary] → treated as a plain record (recovery fails it, done stands); the
  item's files are untouched and the operator can remove and re-add. Rare
  and recoverable.
- [Definition edits under a record fail the item loudly] → the failure names
  the item and the change; the operator removes and re-adds to start the new
  workflow fresh. Silent reinterpretation of a record's steps would be worse.
- [The canonical log accumulates every attempt's output] → bounded by the
  item's life and removed with it; retries of a step are operator-driven and
  few.
- [Same-pass chaining lets a workflow item take several steps back to
  back] → each step still passes the limits and matching; a full fleet
  gates the next step like any item's.

## Migration Plan

Additive: no existing file, flag or output changes for an item that names no
workflow and a factory.yaml with no `workflows` section. Rollback is the
previous binary: it reads a state file with the new `step`/`steps` fields by
ignoring them (JSON), treating a workflow record as plain — the work on disk
in the item's directory stands, and the item can be removed and re-added.

## Open Questions

None that change the specs or the tasks. Per-step model choice is the
issue's own follow-up (with the decision model), deliberately out of scope.
