# Design

## Context

See proposal.md — Why. An item's kept log — `<file>.logs/<id>.log`, the
canonical copy `work logs` and the work list API read — is written by the
agent alone: both launchers hand the child the log file as its stdout and
stderr (`startChild`, `runDockerContainer`), and nothing else writes to it.
A second copy, `<dir>/log` in the item's own directory, is written by
`logCopyChild` once the agent's `Wait` returns.

The run's own story of an item lives elsewhere: the state file beside the
items file (`ItemState` — running on which node, failed why, when it started
and ended) and the run's slog lines. The state change points are:

- `WorkList.pass` — the record set to running after a successful
  `Launcher.Launch`, or failed where the launch errored;
- `WorkList.finish` — done or failed once the agent's wait reports;
- `WorkList.detachLocked` — an aborted item's record removed, from both the
  API's `Abort` and the abort marker's `consumeAborts`;
- `WorkList.Retry` — a failed item's record removed;
- `WorkList.shutdown` — a clean interrupt removing in-flight records;
- `OpenStore` — a restart recording a left-running item failed.

## Goals / Non-Goals

**Goals:**

- Every state change above is appended to the item's kept log as one
  prefixed, timestamped line, interleaved with the agent's own output.
- A dispatch under a session — opencode and strands — always carries the
  orchestrator-minted session ID, and the launch's note names it; the
  agentcore backend's own per-invocation session rides the same seam.
- The item's own directory copy stays in step for the notes made while the
  run works the item.
- Notes are strictly best-effort: no note's failure changes an item's
  outcome, a pass, or the run.

**Non-Goals:**

- No change to what the readers show: `work logs` (and `-f`'s follow, which
  diffs file size), the work board's tail, and `GET /v1/items/{id}/log` all
  read the same bytes and simply carry the new lines.
- No parsing or special rendering of the notes anywhere — they are for a
  human reading the log after the fact.
- No change to the state file, the run's own log, or either launcher.

## Decisions

- **Line format: `spinloop: <RFC 3339 UTC> <message>`, one line per note.**
  The `spinloop: ` prefix is what tells the run's lines from the agent's in
  the same file; the timestamp orders the interleave, since the agent's own
  output carries no timestamps of its own. Messages mirror the record's own
  fields, in the run log's lowercase voice: `running on <node>` — carrying
  `, session <id>` where the launch ran under one — `failed to launch:
  <cause>`, `done`, `failed: <why>`, `aborted, back in the backlog`,
  `retried, back in the backlog`, `interrupted, back in the backlog`, and for
  recovery the record's own why: `failed: the orchestrator stopped while it
  was running`. Alternative rejected: a bare `spinloop: ` line with no
  timestamp — an interleaved log without times leaves the reader guessing
  which lines surround an event.
- **The run mints the session ID; the dispatch table says which harnesses
  run under one.** opencode's `--session <id>` creates the session if it does
  not exist, and strands' `--session-id <id>` names the session the harness
  persists under, so the orchestrator mints the ID — `ses_` plus random hex,
  the prefix and character set opencode's own session schema validates —
  hands it to the one-shot form builder, and the launcher returns it so the
  run notes it on the launch line. One per launch: a retry runs as a new
  session, so the record of what ran when stays clean. The mechanism is
  harness-agnostic in the table — an entry takes the session ID and says
  whether it runs under one; opencode and strands both opt in, Pi takes none.
  The agentcore backend is a dispatch backend rather than a one-shot form: it
  mints its own session per invocation, in the v4-UUID shape the AgentCore
  service gives, and returns it from the same `Launch` seam so its launch
  line notes it too. Alternatives rejected: capturing a harness-generated ID
  from the agent's output (nothing prints one before the run, and the note
  needs it at launch); a stable ID per item (a retry would continue the prior
  session, and the log's sessions would no longer name the launches). A
  launch under a session whose ID cannot be minted fails the item, naming it
  — the dispatch never runs without its session.
- **`Launcher.Launch` returns the session ID** — `(Child, string, error)`,
  empty where the harness takes none: the run notes what the launch knows.
  Alternative rejected: an optional `SessionID()` interface on the `Child` —
  the log-copy and wrapper wrappers would each have to forward it, and the ID
  is a fact of the launch, not of the process.
- **One append helper, in `internal/orchestrator` beside the log paths
  (`state.go`).** It formats the line and appends it — `O_APPEND|O_CREATE`,
  `0600`, like every other file the state keeps — to each path it is given,
  creating neither a log where the agent never wrote one beyond the note
  itself. A failure at any path is returned to the caller for its own
  slog line, never surfaced as the item's outcome.
- **The canonical log always takes the note; the item's copy takes it where
  the run knows the item's directory** (`ResolveItemDir(w.baseDir, item.Dir)`
  → `ItemLogFile(dir)`), and only where the copy already exists — the copy
  is written when the agent ends, so a note made before the first end (the
  launch note) finds no copy to update, and a note after one keeps the two
  in step. `Retry` looks the item up in the run's view to resolve its
  directory. The restart recovery note is canonical-only: `OpenStore` runs
  before the work list holds the items or the baseDir, and reading the items
  file a second time there would couple the store to the file for a copy
  that the next end rewrites anyway.
- **Notes land after the fact they describe, never before.** The launch note
  is appended after `Launch` returns — a note appended before it would be
  erased by `startChild`/`runDockerContainer` opening the log with
  `O_TRUNC`. The end note lands inside `finish`, after the record is set.
  The abort note lands after the child has ended (both the API's `Abort` and
  `consumeAborts` wait on the child) so it follows the agent's final output
  rather than splitting it; `finish` skips an aborted item's result (the
  record is already gone), so the note belongs to the abort path itself. The
  interrupt note lands as each flight's wait resolves during `shutdown`.
- **Concurrency: the note is appended under the work list's own lock** where
  the state change is made under it (pass, finish, retry), and the abort and
  shutdown paths take the lock for the note after their waits resolve. One
  lock, one voice: two notes can never interleave with each other, however
  they interleave with the agent's own writes — which is expected and fine.
- **A failed-to-launch item's log is created by its note.** Where the launch
  failed before any exec (a missing directory, a harness without a
  single-task form), no log file exists; the note creates one carrying the
  failure. That is the point of the note: `work logs <id>` then answers the
  failure after the fact instead of "no kept output".

## Risks / Trade-offs

- [The agent's own output could begin with `spinloop: `] → nothing parses
  these lines; the prefix is a reading convention, not a contract, and a
  false positive costs at worst a moment of confusion.
- [The launch note can land after the agent's first output, not before it]
  → unavoidable: the launcher truncates the log as it opens it. The
  timestamp and the record's `startedAt` give the reader the order.
- [The item's copy misses the recovery note (and any note made before the
  first end)] → the canonical log is the one `work logs` and the API read,
  and the copy is rewritten whole at the next end; the spec scopes copy
  sync to the notes made while the run works the item.
- [A note append on a full or read-only disk fails] → best-effort by design:
  the failure is logged to the run's own log and the item's outcome stands,
  the way a failing shutdown script already does not change an item.
- [The one-shot table changed shape on both sides when the strands harness
  landed] → it did: the form builders took an error return, and the
  reconciliation carries both — the session ID rides the same seam, and
  strands' entry opts into it the way opencode's does, its `--session-id`
  naming the session the harness persists under.
- [opencode's session schema could tighten beyond the `ses_` prefix] → the
  mint follows its current shape (`ses_` plus random hex); a tightening would
  be met the same way any harness plumbing change is — in the table entry.

## Migration Plan

None — a single-binary behaviour change; rollback is the previous binary.
Logs written before the upgrade simply carry no notes.

## Open Questions

(none)