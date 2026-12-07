# Tasks

## 1. The note itself

- [x] 1.1 Add the append helper in `internal/orchestrator/state.go` beside
  the log paths: format `spinloop: <RFC 3339 UTC> <message>` and append the
  line — `O_APPEND|O_CREATE`, `0600` — to each path given, a failed append
  returned to the caller for its own log line. Add a small formatting seam
  (the timestamp injectable for tests, the way `stopGrace` is a var).
  Verify: a unit test beside the helper shows the line's shape, the append
  to an existing file, and the file created where none stands;
  `go test ./internal/orchestrator` passes.

## 2. The dispatch's session ID

- [x] 2.1 Give the one-shot table the session seam in `dispatch.go`: an
  entry takes the session ID and says whether its form runs under one;
  opencode's form gains `--session <id>` (which creates the session if it
  does not exist), Pi's takes none. Mint the ID in `resolvePlan` — `ses_`
  plus random hex, matching opencode's session schema's prefix and character
  set — failing the launch, naming the item and the cause, where minting
  fails; carry it on the `launchPlan`. Verify: dispatch tests show an
  opencode launch's args carrying `--session` with a `ses_`-prefixed ID and a
  Pi launch carrying none, under `go test ./internal/orchestrator`.
- [x] 2.2 Return the session ID from the launch: `Launcher.Launch` becomes
  `(Child, string, error)`, the bare and docker launchers answering with the
  plan's ID, and `WorkList.pass` taking it from the launch. Verify: the
  existing dispatch and loop tests pass against the new signature, with the
  Docker backend's tests covering the session ID riding the same plan.

## 3. The run's state-change paths

- [x] 3.1 Note the launch and the failed launch in `WorkList.pass`
  (`worklist.go`): after a successful `Launch`, append `running on <node>` —
  carrying `, session <id>` where the launch named one — to the canonical
  log and, where the item's copy exists, to it; where the launch errored,
  append `failed to launch: <cause>`. A note's failure is logged via the
  run's own logger and changes nothing else. Verify: the existing
  launch/launch-failure tests in `orchestrator_test.go` still pass, and new
  tests assert the note lands in the log the store names (and in the item's
  copy where the test creates one), with the session ID on an opencode
  launch's note.
- [x] 3.2 Note the end in `WorkList.finish`: `done`, or `failed: <why>`,
  canonical and the item's copy where it exists. Verify: a test drives an
  item to each end and asserts the line after the agent's own output in the
  log.
- [x] 3.3 Note the way back to the backlog: `aborted, back in the backlog`
  in both `WorkList.Abort` and `consumeAborts` (after the child's wait
  resolves, so the line follows the agent's final output), `retried, back in
  the backlog` in `Retry` (looking the item up for its directory), and
  `interrupted, back in the backlog` as each flight resolves during
  `shutdown`. Verify: tests for each path assert the note and its position
  after the agent's output; the abort tests in `api_test.go`
  (`TestAPI_AnAbortReturnsTheItemToTheBacklog`) still pass.
- [x] 3.4 Note the restart recovery in `OpenStore` (`state.go`): a
  left-running item's log gains `failed: the orchestrator stopped while it
  was running` — the record's own why — canonical-only, best-effort: a
  failure changes nothing and the recovery stands. Verify: a test recovers a
  left-running item against a file store and asserts the line.

## 4. Verification and docs

- [x] 4.1 Full verification: `go test ./... -cover` passes with total
  coverage >= 80%, `go vet ./...` is clean, `gofmt -l ./...` lists nothing,
  and `go build -o spinloop ./cmd/spinloop` succeeds.
- [x] 4.2 Docs pass: `docs/commands/orchestrator.md` (the kept-output
  section, the item directory's tree, and the API's log answer) and
  `docs/guides/work-items.md` (the `<file>.logs/<id>.log` bullet) gain what
  the notes are, the `spinloop: ` prefix that tells them from the agent's
  output, and the session ID an opencode dispatch runs under. Verify: a
  read-through against the change leaves the docs matching the written
  behaviour.
## 5. Reconciliation with the strands harness and the agentcore backend (PR #300)

- [x] 5.1 Rebase onto the landed strands/agentcore work: the one-shot
  table's form builders take the session ID and return an error, and
  strands' entry opts into the session seam — its args carry
  `--session-id <id>`, a fresh ID starting a fresh session the harness
  persists under. Verify: `TestOneShot_Strands` and the strands dispatch
  test pin the flag and the ID; `go test ./internal/orchestrator`
  passes.
- [x] 5.2 The agentcore backend's own session rides the same seam: its
  mint is named for the backend (`newAgentcoreSessionID`, the v4-UUID
  shape the service gives), and its `Launch` returns the session it
  mints, so the launch's note carries it. Verify: the agentcore launch
  test pins the returned session against the invoked one.
- [x] 5.3 Docs and change artifacts say so: the kept-log section and
  the session paragraph in `docs/commands/orchestrator.md` cover strands
  and agentcore beside opencode, and the change's proposal, design and
  spec delta carry the reconciled shape. Verify: `openspec validate`
  passes and a read-through matches the written behaviour.
