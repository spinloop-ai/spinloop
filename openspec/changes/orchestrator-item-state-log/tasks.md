# Tasks

## 1. The note itself

- [ ] 1.1 Add the append helper in `internal/orchestrator/state.go` beside
  the log paths: format `spinloop: <RFC 3339 UTC> <message>` and append the
  line — `O_APPEND|O_CREATE`, `0600` — to each path given, a failed append
  returned to the caller for its own log line. Add a small formatting seam
  (the timestamp injectable for tests, the way `stopGrace` is a var).
  Verify: a unit test in `state_test.go` (or the existing test file beside
  the helper) shows the line's shape, the append to an existing file, and
  the file created where none stands; `go test ./internal/orchestrator`
  passes.

## 2. The run's state-change paths

- [ ] 2.1 Note the launch and the failed launch in `WorkList.pass`
  (`worklist.go`): after a successful `Launch`, append `running on <node>`
  to the canonical log and — where the item's copy exists — to it; where the
  launch errored, append `failed to launch: <cause>`. A note's failure is
  logged via the run's own logger and changes nothing else. Verify: the
  existing launch/launch-failure tests in `orchestrator_test.go` still pass,
  and new tests assert the note lands in the log the fake store names (and
  in the item's copy where the test creates one).
- [ ] 2.2 Note the end in `WorkList.finish`: `done`, or `failed: <why>`,
  canonical and the item's copy where it exists. Verify: a test drives an
  item to each end and asserts the line after the agent's own output in the
  log.
- [ ] 2.3 Note the way back to the backlog: `aborted, back in the backlog`
  in both `WorkList.Abort` and `consumeAborts` (after the child's wait
  resolves, so the line follows the agent's final output), `retried, back in
  the backlog` in `Retry` (looking the item up for its directory), and
  `interrupted, back in the backlog` as each flight resolves during
  `shutdown`. Verify: tests for each path assert the note and its position
  after the agent's output; the abort tests in `api_test.go`
  (`TestAPI_AnAbortReturnsTheItemToTheBacklog`) still pass.
- [ ] 2.4 Note the restart recovery in `OpenStore` (`state.go`): a
  left-running item's log gains `failed: the orchestrator stopped while it
  was running` — the record's own why — canonical-only. Verify: a test
  recovers a left-running item against a file store and asserts the line.

## 3. Verification and docs

- [ ] 3.1 Full verification: `go test ./... -cover` passes with total
  coverage >= 80%, `go vet ./...` is clean, `gofmt -l ./...` lists nothing,
  and `go build -o spinloop ./cmd/spinloop` succeeds.
- [ ] 3.2 Docs pass: `docs/commands/orchestrator.md` (the kept-output
  section, the item directory's tree, and the API's log answer) and
  `docs/guides/work-items.md` (the `<file>.logs/<id>.log` bullet) gain what
  the notes are and the `spinloop: ` prefix that tells them from the agent's
  output. Verify: a read-through against the change leaves the docs matching
  the written behaviour.