# Proposal

## Why

`spinloop work add` and the board's add form take an item's priority at add
time, but once an item is in the list there is no way to change it: the
backlog's admission order is frozen at whatever the operator typed when the
item was added, and a run that starts an item at the wrong rank can only
work around the mistake by removing it and re-adding it under a new id.
The operator should be able to set a work item's priority at any time —
from the shell and from the board — and have the run's own view of the file
carry the change.

## What Changes

- The work list API serves `POST /v1/items/{id}/priority`, setting the
  priority of the item named, through the same atomic file write the add
  and remove paths use.
- A new `spinloop work priority <id> <n>` command sends the priority to
  the API, as the other one-shot work commands do.
- The work board gains a key on a card that opens a one-field form — the
  new priority — and sends it through the same API path, keeping the
  refusal visible for a corrected send, the way the add form does.

No breaking changes: the add path's own `--priority` flag and the board
add form's priority field are unchanged.

## Capabilities

### Modified Capabilities

- `work-commands`: the work command group gains a `priority` subcommand;
  its subcommand list and the work-command requirement are updated.
- `work-board`: the board acts through the work list API — the new key
  sets a card's priority through the same path the CLI uses.
- `fleet-orchestrator`: the work list API gains the priority-set path.

## Impact

- `internal/orchestrator`: `api.go` (the path, its handler and the 404
  surface), `worklist.go` (a `SetPriority` operation), `items.go` (the
  file write carries the new priority).
- `cmd/spinloop`: `work.go` (the `priority` subcommand), `work_board_*.go`
  (the key, the one-field form, and its overlay), `commands.go`/`complete.go`
  where the group's surface is listed.
- `docs/commands/work.md`, `docs/guides/work-items.md` and the
  `spinloop work` group's help text.
- Tests: the CLI command, the board model/render, and the API's handler
  and work list operation.
