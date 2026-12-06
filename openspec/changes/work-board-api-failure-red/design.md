# Design

## Context

See proposal.md — Why. The board's model already records the last failed
round in `workBoardModel.readErr` (`work_board_model.go`) and clears it on
the next good read; the field is simply never drawn. The board's chrome is
three fixed rows — title bar, column header row, footer — counted by
`workBoardFixedH` and spent by `visibleCards()`; everything between belongs
to the columns. The board draws from `palette.go`'s two colour groups, and
red (`ansiRed`) is already the tool's colour for failure: the failed state
word, a detail's `why`, and a form's refusal all wear it.

## Goals / Non-Goals

**Goals:**

- A failed read is visible on the board the moment it fails, in red, in
  the failure's own words — no waiting for the reading to go stale.
- The frame stays rectangular at any terminal size: the failure line is one
  clipped row, and the columns' geometry accounts for it honestly.
- Recovery is automatic: the first good read clears the line, as the model
  already clears `readErr`.

**Non-Goals:**

- Changing what happens to a failed round (the board still does not exit,
  still keeps drawing its last reading marked with its age, still keeps
  re-reading) — that behaviour is unchanged and stays as the spec has it.
- The detail view: it is a per-item screen with its own chrome and its own
  tail errors; the failure line belongs to the board that reads the list.
- The fleet dashboard's own read failures — a different surface, a different
  fan-out, out of this change's scope.

## Decisions

### The failure gets its own line under the title bar, not the title bar or the footer

The three candidate homes, and why the line wins:

- **Title bar's right half** — where the age mark lives — drops the whole
  right half on a terminal too narrow for both halves, and a long failure
  ("the work list API at http://… answered 401") would push even a
  medium-width terminal into that drop, taking the base URL and item count
  with it. A persistent failure must not disappear exactly when the window
  is small.
- **The footer** rotates through action progress, the confirm question and
  the status line, and is clipped from the right — a long failure appended
  at the end is the first thing clipped away. It is also the home of what
  the API said about an *action*; a read failure is a fact about the board's
  own connection, and mixing the two would have them clobber each other.
- **A dedicated line** under the title bar, drawn only while `readErr` is
  set: always full-width, never clipped away (a long failure clips inside
  its own row), never colliding with action text, and visible at every
  terminal width. It reads as the board speaking about its own reading,
  which is what it is.

### Red is `ansiRed` from `palette.go`, with the failure's own words

The failure is a state the board reports — "this is not working" — and the
cli-ux rule is that a state wears the terminal's own state colour, never the
accent. `ansiRed` is already the board's red for failed things. The wording
is the error's own text unchanged: `workRequest` already words an API
refusal the way the API states it (`workAPIError`), and a transport failure
words itself — the board adds no framing beyond a `✗` mark, the same mark
the fleet draws on a failed node.

### The line takes one row of the fixed chrome, counted where the frame counts

`workBoardFixedH` (3) becomes an arithmetic on the model: 4 while the
failure line stands, 3 otherwise, via a small `fixedHeight()` helper that
`visibleCards()` reads. `View()` inserts the line between the title bar and
the columns only when `readErr != ""`, so with reads succeeding the frame's
line count and card capacity are byte-identical to today, and while a
failure stands the columns lose exactly one card row — the honest
accounting, never a card pushed past the footer.

### No model change

`readErr` is already set on a failed round and cleared on a good one, and
the race guard (`msg.at.Before(m.readingAt)`) already discards stale
answers. The change is render-side only: the model keeps its shape, and the
render reads what the model already carries.

## Risks / Trade-offs

- [A very long failure message clips mid-word] → accepted: the line is one
  row by design, `dashClip` is ANSI-aware so the red survives the cut, and
  the message's beginning — which carries the API's own words — is what
  survives, the way a card's clipped instructions keep their beginning.
- [The line's row shifts the columns by one card row when it appears and
  disappears] → accepted: it is the honest accounting of a row the frame
  now carries; the selection and scroll windows re-clamp on every read
  anyway, so nothing is lost off screen silently.
- [The detail view does not show the failure line] → accepted and scoped
  out above: esc returns to the board, where the line stands; the detail
  keeps its own age mark and tail-error note.