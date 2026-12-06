# Proposal

## Why

`spinloop work board` swallows API failures silently. The model records why
the last read round failed (`readErr`), but nothing on the screen carries it:
a board pointed at an API that refuses its token (401) or has stopped
answering keeps drawing its last reading — or empty columns — and the
operator is left guessing why the board never moves. The failure is only
ever hinted at, and only after the reading has aged past three cadences, by
the title bar's "reading Xm ago".

## What Changes

- While the last read of the work list API has failed, the board draws the
  failure itself in red — the state colour that reports failure — worded the
  way the API states it, on its own line under the title bar, from the
  failing read until the API answers again.
- While the failure line stands it takes one row of the frame's fixed
  chrome, so the columns show one card row fewer; with reads succeeding the
  frame's arithmetic is unchanged.
- Nothing else changes: the board still does not exit on failure, still
  keeps drawing its last reading marked with its age, and still keeps
  re-reading at its cadence.

## Capabilities

### New Capabilities

(none)

### Modified Capabilities

- `work-board`: gains a requirement — where the work list API answers a
  read with a failure, the board shows the failure in red, worded the way
  the API states it, from the failing read until the API answers again —
  with scenarios for a failing read being shown in red, the red standing
  from the first failing read, and the red going when the API answers
  again.

## Impact

- `cmd/spinloop/work_board_render.go` — the failure line's renderer and the
  frame's fixed-height arithmetic (`visibleCards`, `View`).
- `cmd/spinloop/work_board_model.go` — no behavioural change: `readErr` is
  already recorded on a failed round and cleared on a good one; the render
  reads it.
- `cmd/spinloop/work_board_test.go` — the red line's appearance, wording,
  row accounting, and disappearance on recovery.
- User-facing docs mention the board (`docs/commands/work.md`,
  `docs/guides/work-items.md`); checked during the docs pass — a one-line
  mention of the failure line if the page describes what the board shows.
- No CLI flag, API, or harness change; no new dependency.