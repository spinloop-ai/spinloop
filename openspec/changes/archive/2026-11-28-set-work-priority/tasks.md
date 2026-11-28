# Tasks

## 1. Work list API — set an item's priority

- [x] 1.1 Add `WorkList.SetPriority(id, priority)` to `internal/orchestrator/worklist.go`:
  the file write carrying the run's view with the new priority — the same
  `fileItemFromItem` serializer and atomic write the add and remove paths
  use — the in-memory view updated, every other item unchanged, and a
  not-carried id refused as not found. Verify: `go test ./internal/orchestrator/ -run TestWorkListSetPriority`
- [x] 1.2 Serve `POST /v1/items/{id}/priority` in `internal/orchestrator/api.go`: the
  handler parses the request body (`{"priority": n}`), calls
  `SetPriority`, answers `{"ok": true, "id": id, "priority": n}`, and
  refuses a not-carried id naming it. Add the path to `pathsServed`.
  Verify: `go test ./internal/orchestrator/ -run TestWorkListAPI`

## 2. `work priority` command

- [x] 2.1 Add `work priority <id> <n>` to `cmd/spinloop/work.go`: the
  number parsed with `strconv.Atoi`, a non-number refused before the API
  is called naming the argument, a not-carried id reported from the API's
  refusal, the `FParseErrWhitelist{UnknownFlagsHandling: PassUnknownFlagToArgs}`
  so a negative number stands as a positional, and the command's `Long`
  and the group's subcommand list updated. Verify: `go test ./cmd/spinloop/ -run TestWorkPriority`

## 3. Work board — set an item's priority

- [x] 3.1 Add the priority form to `work_board_model.go`: a `p` key on a
  card opens a one-field form over the board, pre-filled with the item's
  current priority, guarded to digits and a leading minus, sent through
  the same one-action slot as every other board action via
  `POST /v1/items/{id}/priority`, keeping the refusal visible for a
  corrected send and closing on acceptance with the status line saying
  the priority is the new number; escape sends nothing. Verify: `go test ./cmd/spinloop/ -run TestWorkBoardPriority`
- [x] 3.2 Draw the form: a centred modal like the add form's, the footer
  key hint naming `p set priority` on any card, and the form's keys in
  the footer while it stands. Verify: `go test ./cmd/spinloop/ -run TestWorkBoardPriorityForm`

## 4. Docs

- [x] 4.1 Update `docs/commands/work.md` (the `priority` section, the
  flags table, the board keys list), `docs/guides/work-items.md` (the
  priority a run works, set from the CLI or the board), and the `work`
  group's `Long` text. Verify: `grep -n "priority" docs/commands/work.md docs/guides/work-items.md`

## 5. Integration

- [x] 5.1 `gofmt -w ./...`, `go vet ./...`, `go test ./... -cover` green,
  `openspec validate set-work-priority --strict` clean. Verify: the command's exit code
