# Design

## Context

See proposal.md — Why. The tail lives in `cmd/spinloop/work_board_model.go`:
a tail tick asks `startTailRound` for one poll of the item's kept output
through the work list API; the answer lands as a `workBoardTailMsg` carrying
a `gen` that ties it to the detail that started it. Today `startTailRound`
consults the last reading's state *before* polling and returns no command for
an item the reading has ended — so an item ended before its detail opened
never polls at all, and an item that ends between polls never brings its
final bytes. The board's reading cadence (`workBoardReadMsg` →
`retainDetail`) and the tail cadence are independent ticks, so "the item has
ended" is an observation that can land at any point relative to an in-flight
poll.

`work logs -f` (`followWorkLogsLoop`) already orders this correctly: fetch
the log, *then* check the state, so the last fetch always follows the end —
the board's tail comment claims the same trick and the model's header says
the tail cadence matches `work logs -f`.

## Goals / Non-Goals

**Goals:**

- The detail of an ended item shows its kept output; an item that ends while
  its detail is open has its final output fetched; the tail then stops, as
  the "While the detail" requirement already says it must.
- The stop can never rest on a poll issued before the end was observed —
  the same race discipline the rest of the model keeps (`gen` on tail
  messages, read timestamps on list reads).

**Non-Goals:**

- Changing the tail cadence, the pane's trimming, or what the pane shows for
  an item with no output (empty, not a fault — unchanged).
- The board's other surfaces (`work list`, `work logs`): both already show
  ended items' logs.

## Decisions

- **The poll is no longer gated on the item's state at issue time; the stop
  is decided by the round that lands.** `startTailRound` issues a poll
  whenever the detail is open, a round is not in flight, and the tail is not
  over. When a round lands, the model checks the latest reading: if the item
  has ended or gone, the tail is over. This mirrors `work logs -f`'s
  fetch-then-check order. Alternative kept: gating the *next* poll on the
  state at issue time — but a poll issued while the item still reads running
  can fetch before the final writes land, and a stop decided at that round's
  landing would then freeze a pane missing its end.
- **The round carries whether it was issued after the end was observed** (a
  `final` flag on `workBoardTailMsg`, captured in `startTailRound` from the
  same observation the old state check made). The tail stops on a round that
  landed when the item reads ended or gone *and* was issued after that
  observation (`final`), or on a 404 (`gone` — the item is off the list; its
  log is gone with it, and the note the pane already carries is the end).
  A round issued before the observation never stops the tail on its own: one
  more poll follows — issued after the observation, so its fetch cannot miss
  the final writes — and that one stops it. Alternative rejected: deciding
  the stop from the landing-time observation alone, which carries the race
  above.
- **A failed final poll does not stop the tail.** An error on a `final`
  round leaves the tail owed; the next tick asks again, the pane carrying
  the error as its note while it is empty — the resilience the board shows
  everywhere else ("keep asking until the API answers again"). A `gone`
  answer stops regardless: it is not a fault to retry.
- **A retry restarts the tail.** `tailDone` (the model's "the tail is over"
  flag, reset when the detail opens) is cleared by `retainDetail` when a
  reading shows the item back in a live state — an item retried while its
  detail stands open (from another board, say) tails again instead of
  staying frozen on its ended spell's log.
- No change to the tick's rescheduling: the tail tick keeps rescheduling
  while the detail is open and `startTailRound` answers nil once the tail is
  over — the waste the old state check already had, kept rather than
  traded for a resume-the-tail path of its own.

## Risks / Trade-offs

- [A `final` round's fetch still races the very last writes in principle] →
  the same residual race `work logs -f` lives with: the end is recorded
  after the agent's output is written, and the final poll is issued after
  the reading sees the end, so its fetch follows every write; only a clock
  pathologies case separates them.
- [Tail ticks keep firing (and answering nil) while an ended item's detail
  stands] → pre-existing behaviour, one no-op per tail interval per open
  detail; the alternative (stopping the tick chain) needs its own resume
  path for the retry case, which is more machinery than the waste is worth.
- [The `final` flag adds a field to `workBoardTailMsg`] → the message is
  internal to the model; tests construct it directly and the zero value
  (not final) is the safe default.

## Migration Plan

None — a single-binary behaviour fix; rollback is the previous binary.

## Open Questions

(none)