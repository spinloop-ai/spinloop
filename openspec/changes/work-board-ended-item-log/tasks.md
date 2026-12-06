# Tasks

## 1. The ended item's final fetch on the work board

- [x] 1.1 Carry the observation on the round: add a `final` field to
  `workBoardTailMsg` and a `tailDone` field to `workBoardModel` (reset in
  `openDetail`); in `startTailRound`, drop the state gate, capture whether
  the latest reading already shows the item ended or gone into the round's
  `final`, and answer nil only when the tail is over (`tailDone`), the detail
  is closed, an id is missing, or a round is in flight. Add a small
  `tailOver()` helper (the item is gone from the reading, or its state is
  neither backlog nor running). Verify: `go build ./cmd/spinloop` succeeds
  and `go test ./cmd/spinloop -run TestWorkBoard` compiles and passes with
  the existing tail tests untouched in meaning.
- [x] 1.2 Decide the stop from the landing: in `Update`'s `workBoardTailMsg`
  case, after `applyTail`, set `tailDone` when the answer is `gone`, or when
  `final` landed clean and the item still reads ended or gone; in
  `retainDetail`, clear `tailDone` when a reading shows the item back in a
  live state (a retry). Verify: the new behaviour is exercised by the tests
  in 1.3 and 1.4 under `go test ./cmd/spinloop -run TestWorkBoard`.
- [x] 1.3 Test the ended item's log: opening the detail of a failed item
  that has kept output shows that output in the pane (the round openDetail
  starts, landed), and a following round is nil — the tail stopped. Also
  cover a done item and an ended item with no output (empty pane, "no kept
  output yet", tail stopped). Verify: the new tests in
  `cmd/spinloop/work_board_test.go` pass under
  `go test ./cmd/spinloop -run TestWorkBoard`.
- [x] 1.4 Test the item that ends mid-view: a running item's detail, a poll
  that lands while it still reads running (tail continues), the reading sees
  it done, one final round fetches the output written up to its end and the
  tail then stops (a following round is nil); a round issued before the end
  never stops the tail on its own. Update
  `TestWorkBoard_DetailTailsAndStops` to the final-fetch-then-stop order and
  add the mid-view case. Verify: the updated and new tests pass under
  `go test ./cmd/spinloop -run TestWorkBoard`.
- [x] 1.5 Test the retry restart: an ended item whose detail stands, retried
  so a reading shows it back in the backlog, tails again (a round is owed,
  not nil). Verify: the new test passes under
  `go test ./cmd/spinloop -run TestWorkBoard`.

## 2. Integration and docs

- [x] 2.1 Full verification: `go test ./... -cover` passes with total
  coverage >= 80%, `go vet ./...` is clean, and `gofmt -l ./...` lists
  nothing.
- [x] 2.2 Docs pass: check `docs/commands/work.md` and
  `docs/guides/work-items.md` for what they say the board's detail shows for
  an ended item; correct any description that would now be incomplete.
  Verify: a read-through against the change leaves the docs matching the
  drawn behaviour (no edit expected — the pages describe the tail as
  following the item's output).