# Design

## Context

The work list API is a client-of-the-run surface in `internal/orchestrator`
(`api.go`), over the run's in-memory view of the items (`worklist.go`), with
the items file written atomically (tmp + rename) on every mutation. The
one-shot work commands in `cmd/spinloop/work.go` are thin clients of that
surface: they resolve the address and token, send the body, and report the
API's answer. The work board (`work_board_*.go`) is the same client drawn as
a full-screen surface, with one action slot (`workBoardAction`) for a call
in flight and a one-field-at-a-time form for the add. See proposal.md for
the motivation and the specs for the behavior contract.

## Goals / Non-Goals

**Goals:**
- The operator can set an item's priority from the CLI and from the board,
  at any time, through the same API path.
- The API is the only judge of the ask: a not-carried id is the only
  refusal, and the file, the view and the other fields stay untouched.

**Non-Goals:**
- No change to the add path's own `--priority` flag or the board add form.
- No priority-sort change: the admission order is the existing
  `sortedForAdmission` (priority, then file order).
- No confirmation ask on the board: a priority is reversible, unlike a
  removal.
- No bulk priority set, no priority-range selection.

## Decisions

**API path: `POST /v1/items/{id}/priority`, not `PATCH /v1/items/{id}`.**
The surface's own shape is action paths (`abort`, `retry`, `log`) beside
`DELETE` for the removal; a set-priority action is the same kind of
request and parses through the existing `itemPath` without a new shape.
`PATCH` would be more REST-ish but would be a second shape on a surface
that has one, and the 404's own list of paths would grow a differently
shaped entry.

**The file write carries the run's view, the same way add and remove do.**
`SetPriority` updates the in-memory items, then rewrites the file from
the view (the same `fileItemFromItem` serializer and the same atomic
write). The run's next pass re-reads the file on its mtime change, exactly
as it does after an add or remove — a benign re-read of identical content.
A separate path for priority that wrote only one field would have to
merge, and the merge is the one place a file's other items could be
dropped; the view-rewrite is the established, tested shape.

**The CLI takes the number as a positional argument.** The chosen UX is
`work priority <id> <n>`. cobra/pflag parses a leading-dash number
(`-3`) as an unknown shorthand flag, so the command sets
`FParseErrWhitelist{UnknownFlagsHandling: PassUnknownFlagToArgs}`, which
lets the number through to the positional slot while keeping the known
flags (`--url`, `--api-token`, `--api-token-file`) parsed in any
position — verified against the parser. The number is parsed with
`strconv.Atoi` and a non-number is refused before the API is called,
naming the argument.

**The board opens a one-field form over the board, pre-filled with the
current priority.** The add form's shape — a modal over the board that
does not pause it, a field guarded to digits and a leading minus, a
refusal kept visible for a corrected send — is the established pattern,
reused with one field instead of five. The field is pre-filled with the
item's current priority so the operator edits the one number, not the id,
instructions or dir. The form's send rides the same one-action slot as
every other board action, so a second key during the send is answered
with the status line rather than a second call.

**No state restriction on which cards can be prioritized.** The item's
priority is its own field; a done or failed item's priority is inert until
it is retried, and a running item's is inert until it leaves flight, but
both are the item's field and the API holds no opinion on the state.
Refusing non-backlog cards would add a check the API does not otherwise
make and a refusal that says nothing about what the operator can do.

## Risks / Trade-offs

- [The file rewrite re-triggers the run's re-read on the next pass] →
  Benign: the rewrite is byte-identical in content to what the view
  already carries; the re-read is the same one add and remove cause.
- [A negative number as a positional argument fails flag parsing] →
  Solved by the whitelist; verified by test cases including a negative
  number in either argument position.
- [The board form's pre-fill can be stale if another client edits the
  item between the read and the send] → The status line and the next read
  carry the API's own answer; the form keeps its refusal visible either
  way.
- [The 404 surface list must not drift] → `pathsServed` gains the new
  path; the 404 names it, and the suite checks the list against the routes.

## Migration Plan

None — a new path, command and key, additive to an existing surface.

## Open Questions

None that would change the specs or the task breakdown.
