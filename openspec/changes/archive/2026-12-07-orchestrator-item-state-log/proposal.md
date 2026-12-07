# Proposal

## Why

An item's kept log carries only what its agent wrote, so reading one after
the fact shows the work but not the run's own story around it — when the item
was launched, on which node, how it ended, or that it was aborted, retried,
or interrupted and is back in the backlog. That story lives only in the
state file and the run's own log, both of which are easy to lose sight of
next to the log the operator actually reads.

## What Changes

- Every state change the orchestrator makes while working an item is appended
  to that item's kept log, prefixed with `spinloop: ` and a timestamp, so the
  lines interleave readably with the agent's own output and are never mistaken
  for it:
  - the item launched, on the node it matched to — and, for a harness that
    runs under a session (today, opencode's `--session`), the session ID the
    run minted for the launch;
  - the item failed to launch, with the cause;
  - the item ended — done, or failed with its reason;
  - the item aborted, retried, or put back in the backlog by a clean
    interrupt;
  - the item recorded failed by a restart's recovery of a left-running item.
- A dispatch to a harness whose one-shot form runs under a session always
  carries the session ID the orchestrator mints for it: opencode's
  `opencode run --session <id>`, which creates the session if it does not
  exist, and strands' `--session-id <id>`, a fresh ID starting a fresh
  session the harness persists under. The ID follows opencode's own shape
  (`ses_` and the character set its schema validates), one per launch, so a
  retry runs as a new session. The mechanism sits in the dispatch table,
  harness-agnostic: a harness that cannot take a session — Pi — dispatches
  and notes as before. The agentcore backend mints its own session per
  invocation, in the v4-UUID shape the service gives, and returns it from the
  same `Launch` seam, so its launch line notes it too.
- The note goes to the canonical log beside the items file (`work logs` and
  the work list API read it), and — where the item's own directory copy
  `<dir>/log` exists — to that copy too, so the two stay in step.
- A failure to write a note is best-effort: it is logged to the run's own
  log and never fails the item.

## Capabilities

### New Capabilities

(none)

### Modified Capabilities

- `fleet-orchestrator`: the kept-output requirements gain the run's own
  state-change notes in the item's log — what they say, the prefix that
  tells them from the agent's output, and where they are written.

## Impact

- `internal/orchestrator` — `worklist.go` (the launch, finish, abort, retry
  and interrupt paths note the change), `state.go` (the restart recovery
  notes it; the append helper lives here beside the log paths),
  `dispatch.go` (the one-shot table carries the session seam; the launcher
  returns the session ID it dispatched under).
- No change to the docker backend beyond the shared table: the session ID
  rides the same plan, and the notes are appended by the work list around
  whichever launcher ran the item, so both backends carry them.
- Docs: `docs/commands/orchestrator.md` and `docs/guides/work-items.md`
  describe the kept log and the item's own copy; they gain the notes and the
  session ID an opencode dispatch runs under.