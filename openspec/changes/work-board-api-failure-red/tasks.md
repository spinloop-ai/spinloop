# Tasks

## 1. The failure line on the board

- [ ] 1.1 Draw the failure: add a `fixedHeight()` helper (3, or 4 while
  `readErr` stands) that `visibleCards()` reads, and a renderer for the
  red failure line — `✗` plus the failure's own words in `ansiRed`, one
  `dashClip`'d row — that `View()` inserts between the title bar and the
  columns only when `readErr != ""`. Verify: `go build ./cmd/spinloop`
  succeeds and `go test ./cmd/spinloop -run TestWorkBoard` passes with the
  existing tests untouched in meaning (a healthy board's frame arithmetic
  is unchanged).
- [ ] 1.2 Test the line: a failed round shows the failure in red, worded
  the way the API states it (the fake API's `failGET` refusal), while the
  last reading keeps drawing; the frame carries exactly one more row while
  the line stands; the first good read clears it and the frame returns to
  its usual rows. Verify: the new tests in
  `cmd/spinloop/work_board_test.go` pass under
  `go test ./cmd/spinloop -run TestWorkBoard`.

## 2. Integration and docs

- [ ] 2.1 Full verification: `go test ./... -cover` passes with total
  coverage >= 80%, `go vet ./...` is clean, and `gofmt -l ./...` lists
  nothing.
- [ ] 2.2 Docs pass: check `docs/commands/work.md` and
  `docs/guides/work-items.md` for what they say the board shows, and add
  the failure line to any description that would now be incomplete.
  Verify: the docs build (`scripts/docs-serve.sh` content or a read-through
  against the change) matches the drawn behaviour.