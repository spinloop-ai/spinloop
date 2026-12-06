# Proposal

## Why

The work board's detail pane never shows the kept output of an item that has
ended. `startTailRound` checks the item's state *before* polling and skips the
poll entirely once the item is done or failed — "whatever the last round
brought is the whole log" only holds if a round actually brought something. So
a detail opened on a failed or done item never fetches its log at all, and the
pane stands on "waiting for the log…" forever while `cat` of the same log —
or `spinloop work logs <id>` — shows it fine. An item that ends *while* the
detail is open fares the same way for its final bytes: the poll that would
have fetched them is the one the state check skips. `work logs -f` already
gets this right — it fetches first and checks the state after, "so nothing
written right at the end is missed" — and the board's tail is specced to play
the same game.

## What Changes

- The detail of an ended item SHALL show its kept output: opening a detail on
  a done or failed item fetches its whole kept log, once, and the pane shows
  it.
- An item that ends while its detail stands open SHALL have its final output
  fetched: the tail makes one last fetch after the reading sees the item end,
  then stops.
- The tailing stop is refined, not removed: "once the item has ended … the
  tailing SHALL stop" now means stopping *after* that final fetch lands (and
  after the one fetch that finds the item gone from the list), not instead of
  it.
- Nothing else changes: a running item's detail still tails at the cadence,
  an item with no kept output still shows empty rather than a fault, and the
  board still acts through the work list API alone.

## Capabilities

### New Capabilities

(none)

### Modified Capabilities

- `work-board`: the "While the detail" requirement gains the ended item's
  final fetch — a detail opened on an ended item shows its kept output, an
  item that ends while its detail is open has its final output fetched, and
  the tailing stops once that final fetch has landed — with scenarios for
  the ended item's log being shown and the final output being fetched.

## Impact

- `cmd/spinloop/work_board_model.go` — `startTailRound` stops gating on the
  item's state; the tail learns it is over from the round that lands after
  the item has ended (or gone), carried on the tail message so the stop can
  never rest on a poll issued before the end.
- `cmd/spinloop/work_board_test.go` — the ended-item tail tests: a failed
  item's detail shows its kept log; an item that ends mid-view has its final
  output fetched once and the tail then stops; the gone-item note still ends
  the tail.
- No CLI flag, API, harness, or docs-site change: `docs/commands/work.md` and
  `docs/guides/work-items.md` describe the board's tail as following the
  item's output, which is what now happens for ended items too — checked
  during the docs pass, no edit expected.