# work-board Specification

## Purpose
Watches a running factory's work list as a full-screen kanban board —
one column per state, a card per item, kept current as the run works — and
lets the operator add, abort, remove and read items, all through the same
work list API the one-shot work commands use.

## Requirements

### Requirement: The board is a full-screen view of the run's work

`spinloop work board` SHALL open an interactive, full-screen view of the
work list the named API holds. Everything the board draws and does — every
column, card, action and refusal — SHALL come from the work list API: the
board SHALL NOT read or write the items file, the state, or the logs
directly, and SHALL NOT take any lock beside them. With no terminal to draw
on it SHALL refuse before drawing anything, naming `spinloop work list` as
the command that carries the same information into a pipe.

#### Scenario: The board opens on the run

- **WHEN** the operator opens the board naming a running factory's
  work list API
- **THEN** the screen shows the run's whole work: every item the list
  carries, as it stands at that moment

#### Scenario: A cold run is openable

- **WHEN** the operator opens the board against a run whose items file is
  empty
- **THEN** the board opens with its empty columns drawn and stays usable,
  rather than faulting

#### Scenario: A piped run is refused

- **WHEN** the operator runs `work board` with its output piped
- **THEN** it fails before drawing anything, naming `spinloop work list` as
  the pipe's command

### Requirement: Columns are states and cards are items

The board SHALL draw exactly four columns, standing in this order —
Backlog, Running, Done, Failed — and every item the list carries SHALL
appear as a card in exactly the one column its state names; an item the run
records not at all is backlog. Within a column the cards SHALL stand in the
order the API listed them, and each column heading SHALL name itself and
count its cards. A column fuller than the screen is tall SHALL show the
selected card's neighbourhood rather than drop cards silently.

#### Scenario: Every item stands in its state's column

- **WHEN** the run holds items recorded running, done and failed beside
  ones with no record
- **THEN** the first stands under Running, the rest under Done, Failed and
  Backlog, and each heading shows its count

#### Scenario: A card moves as the run works

- **WHEN** the board is open and a running item finishes between two
  refreshes
- **THEN** its card stands under Done, with no key pressed

#### Scenario: More cards than the screen is tall

- **WHEN** a column holds more items than fit the screen
- **THEN** the cards around the selected one are shown, and moving the
  selection brings the others into view

### Requirement: The card tells the item's situation

Each card SHALL show its item's id and its instructions, clipped to the
card's width rather than wrapped, and its priority where it has one. An item
naming a workflow SHALL show its current step in place of instructions: its
name and position among the steps. A running card SHALL also show the model
it runs against and the time since it started. A card's state SHALL be told
by the colour that reports it — amber for running, green for done, red for
failed — never the brand accent.

#### Scenario: Long instructions are clipped, not wrapped

- **WHEN** an item's instructions are longer than its card is wide
- **THEN** the card shows their beginning, clipped, and the card keeps its
  shape

#### Scenario: A running card counts up

- **WHEN** the operator watches a running card without pressing anything
- **THEN** the time since that item started grows, and the board keeps
  drawing

#### Scenario: States keep the tool's state colours

- **WHEN** the board draws running, done and failed cards on a terminal
  that takes colour
- **THEN** each carries the colour the work list gives that state, and no
  card is coloured with the accent for its state

#### Scenario: A workflow card shows its step

- **WHEN** the board draws a card for an item naming a workflow, running its
  second step of three
- **THEN** the card shows the second step's name and its position among the
  item's steps, in place of instructions

#### Scenario: A workflow card between steps shows the next step

- **WHEN** a workflow item's step has ended and its next step has not been
  admitted
- **THEN** the card shows the next pending step's name and position

### Requirement: The selection and the item's detail

The operator SHALL move the selection between cards with the arrow keys —
between columns sideways, within a column up and down — and the board SHALL
mark the selected card with the brand accent alone. Enter SHALL open that
item's detail: its instructions, directory, tags, every time its record
carries, and, where it failed, the reason — each wrapped to the frame's
width. Where the item names a workflow, the detail SHALL show its steps
instead: each step's name, state and times, in order.

#### Scenario: The detail shows the whole item

- **WHEN** the operator opens the detail of a failed item with long
  instructions
- **THEN** the full instructions, its directory, tags, timings and failure
  reason are all shown, each wrapped to the frame where it is wider than
  the frame is wide

#### Scenario: A record taller than the terminal is truncated honestly

- **WHEN** the operator opens the detail of an item whose instructions fill
  more rows than the terminal has
- **THEN** the frame closes inside the terminal with its keys on screen,
  what does not fit is replaced by a note counting its rows, and nothing
  falls past the bottom edge unseen

#### Scenario: The detail of a workflow item shows its steps

- **WHEN** the operator opens the detail of an item naming a workflow
- **THEN** the detail shows each step's name, state and timings, in
  the workflow's order, in place of a single set of instructions

### Requirement: The detail SHALL keep its frame inside

The detail SHALL keep its frame inside the terminal: where a record is
taller than the room the frame has, the fields show what fits and a note
counts the rows left behind, and the keys offered there stay reachable on
screen.

#### Scenario: The open detail tails the kept output

- **WHEN** the detail of a running item stands open and its agent writes
  more output
- **THEN** the detail shows the new output as the polls see it

#### Scenario: An item with no kept output is empty, not a fault

- **WHEN** the operator opens the detail of an item the run has kept no
  output for
- **THEN** its log pane shows empty and the board goes on drawing

### Requirement: While the detail

While the detail stands open the command SHALL keep asking the API for the
item's kept output and show whatever arrives, an item with no output yet
shown as empty rather than as a fault. Once the item has ended or dropped
out of the list, the tailing SHALL stop once one final ask lands; an ended
item's detail shows its kept output. Escape SHALL return to the board;
while a detail stands open the board SHALL not be quit from, and the keys
offered there are only those that do something there.

#### Scenario: The way back is Escape

- **WHEN** a detail stands open and the operator presses escape
- **THEN** the board returns, the selection on the card it was on, and
  pressing quit there quits the board

#### Scenario: An ended item's detail shows its kept output

- **WHEN** the operator opens the detail of a done or failed item that has
  kept output
- **THEN** its log pane shows that output, rather than waiting on a log
  that never comes

#### Scenario: An item that ends while its detail is open has its final output fetched

- **WHEN** the detail of a running item stands open and the item ends
- **THEN** the detail shows the output written up to its end, and the tail
  stops once that final fetch has landed

### Requirement: The board acts through the work list API

The board SHALL offer the work list API's actions on the selected item: a
key that aborts a running item, a key that retries a failed one, a key that
removes one that is not running, and a key that sets a card's priority. A
removal and a retry SHALL each ask on screen for confirmation before they
are sent, defaulting to not proceeding, a declined or abandoned question
sending nothing and saying so.

#### Scenario: A running card is aborted

- **WHEN** the operator aborts a running item's card and the API stops it
- **THEN** the status line says it is stopped and the card stands under
  Backlog once the next read sees it

#### Scenario: A failed card is retried

- **WHEN** the operator retries a failed item's card, confirms, and the API
  accepts
- **THEN** the status line says it is back in the backlog and the card
  stands under Backlog once the next read sees it

### Requirement: An accepted action SHALL be shown underway

An accepted action SHALL be shown underway on the status line until the API
answers, and the answered action's effect — the card moving, the card
leaving, the card's priority changing — SHALL follow on the next read that
sees it.

#### Scenario: A retry asks first

- **WHEN** the operator asks to retry a failed card
- **THEN** the board asks, and nothing is sent until yes is given

#### Scenario: A declined retry sends nothing

- **WHEN** the operator declines or abandons the retry question
- **THEN** nothing is sent, the board says so, and the card remains under
  Failed

### Requirement: Where the API refuses — aborting what

Where the API refuses — aborting what is not running, retrying what has not
failed, removing a running item, an id the list no longer carries — the
board SHALL show the refusal on its status line, worded the way the API
states it, and keep drawing.

#### Scenario: A removal asks first

- **WHEN** the operator asks to remove a backlog card
- **THEN** the board asks, and nothing is sent until yes is given

#### Scenario: A declined removal sends nothing

- **WHEN** the operator declines or abandons the removal question
- **THEN** nothing is sent, the board says so, and the card remains

### Requirement: While an action is underway the board

While an action is underway the board SHALL keep a spinner moving, and the
keys it names on screen SHALL be only those that would do something to what
is selected: abort on a running card, retry on a failed one, remove on any
card that is not running, and set the priority of any card.

#### Scenario: A refusal keeps the board

- **WHEN** an action the API refuses is attempted — a running item
  removed, a backlog item aborted, a done item retried — or the API cannot be reached for it
- **THEN** the status line carries the refusal worded as the API states it,
  or the fault, and the board keeps drawing

### Requirement: The board adds an item

The operator SHALL be able to add an item without leaving the board: a key
opens a form over the board showing the item's six fields — id,
instructions, working directory, model, tags, priority — marking the three
it cannot do without, the model the run's to default, and keeping the
field that takes keystrokes visibly the selected one. The form SHALL not
pause the board behind it: reads keep their cadence, and the selection
keeps its place until the form closes.

#### Scenario: An item is added end to end

- **WHEN** the operator opens the form, fills its fields, and sends what
  the API accepts
- **THEN** the form closes, the status line says the item is added, and
  once the board has read again the new card stands under Backlog

#### Scenario: A refusal is corrected in the form

- **WHEN** the operator sends an id the list already carries
- **THEN** the form stays open carrying the refusal as the API states it,
  and a second send after correcting the id closes it as added

### Requirement: Sending belongs to the work list

Sending belongs to the work list API — the same add path the one-shot `work
add` sends — and the API SHALL be the only judge of an item's shape: a
refusal SHALL keep the form open, carry the refusal into it worded the way
the API states it, and leave the operator to correct a field and send again.
The one field the form SHALL guard itself is the priority, which stands only
as a number or as nothing.

#### Scenario: The board lives behind the form

- **WHEN** the form stands open and a running item ends between two reads
- **THEN** the board behind keeps drawing, and the card stands under Done
  where the board was left when the form closes

#### Scenario: An empty form closes on escape

- **WHEN** the operator presses escape with nothing entered anywhere
- **THEN** the form closes, nothing is sent, and the board says nothing
  was added

### Requirement: Where the API accepts, the form SHALL

Where the API accepts, the form SHALL close, the status line shall say the
item is added, and the board SHALL ask the list again at once so the new
card stands under Backlog. Escape SHALL send nothing: an empty form closes
and says nothing was added, and a form holding anything SHALL ask once
before discarding it, defaulting to keep.

#### Scenario: Typed text is discarded deliberately

- **WHEN** the operator presses escape with text entered, and declines the
  question that follows
- **THEN** the form stands where it was with its text, and nothing has
  been sent

#### Scenario: A non-numeric priority does not stand

- **WHEN** the operator types text that is not a number into the priority
  field
- **THEN** the keystroke does not enter the field, and no API call is
  made about it

### Requirement: The board sets an item's priority

The board SHALL offer a key on the selected card that opens a one-field form
over the board — the item's new priority — the way the add form stands over
the board, and nothing more. The field SHALL stand only as a whole number or
as nothing: keystrokes that are not digits or a leading minus SHALL not
enter the field, and the form SHALL NOT ask the API about anything that is
not a number.

#### Scenario: An item's priority is set from the board

- **WHEN** the operator opens the form on a card, edits the field, and
  sends what the API accepts
- **THEN** the form closes, the status line says the item's priority is
  the new number, and once the board has read again the card carries the
  new priority

#### Scenario: A refusal is shown in the form

- **WHEN** the operator sends a priority the API refuses — an id the list
  no longer carries — the operator may correct the field and send again
- **THEN** the form stays open carrying the refusal as the API states it

### Requirement: The form SHALL be pre-filled with

The form SHALL be pre-filled with the item's current priority, so the
operator edits the one number rather than re-type it. Sending belongs to the
work list API — the same path the one-shot `work priority` command sends —
and the API SHALL be the only judge of the ask: a refusal SHALL keep the
form open, carry the refusal into it worded the way the API states it, and
leave the operator to correct the field and send again.

#### Scenario: A non-numeric priority does not stand

- **WHEN** the operator types text that is not a number into the priority
  field
- **THEN** the keystroke does not enter the field, and no API call is
  made about it

### Requirement: Where the API accepts, the form SHALL close

Where the API accepts, the form SHALL close, the status line SHALL say the
item's priority is the new number, and the board SHALL ask the list again at
once so the card's new priority stands in the next read. Escape SHALL send
nothing: the form closes and says nothing was sent. The board SHALL NOT
pause behind the form: reads keep their cadence, and the selection keeps its
place until the form closes.

#### Scenario: Escape sends nothing

- **WHEN** the operator presses escape in the priority form
- **THEN** the form closes, nothing is sent, and the board says nothing
  was sent

### Requirement: The board keeps the run's company

While the board stands open it SHALL re-read the work list at a fixed
cadence, and `r` SHALL ask for a read at once. Where an API call fails,
the board SHALL NOT exit: it shall keep drawing its last reading, marked
with its age and no longer presented as the present state of anything, and
keep asking until the API answers again. The operator's interrupt, or quit,
SHALL end the board cleanly, restoring the terminal.

#### Scenario: A dropped API does not drop the board

- **WHEN** the factory stops answering while the board stands open
- **THEN** the board keeps drawing its last reading, shown with its age,
  and recovers without a key press once the API answers again

#### Scenario: Refresh now

- **WHEN** the operator presses `r`
- **THEN** the board asks the API again at once, without waiting for the
  next tick

#### Scenario: Quit restores the terminal

- **WHEN** the operator quits the board
- **THEN** the command ends cleanly and the terminal is the terminal that
  was there before

### Requirement: The board shows a failing read in red

Where the work list API answers a read with a failure, the board SHALL
show the failure on screen in red — the colour that reports failure —
worded the way the API states it, from the failing read until the API
answers again, while it keeps drawing its last reading and keeps
re-reading.

#### Scenario: A failing read is shown in red

- **WHEN** the work list API answers a read with a failure — a refused
  token, a stopped factory
- **THEN** the board shows the failure in red, worded the way the API
  states it, while it keeps drawing, and the red goes once the API
  answers again

#### Scenario: The red stands from the first failing read

- **WHEN** the board is opened against an API that refuses it, before any
  read has succeeded
- **THEN** the failure stands on screen at once, without waiting for the
  reading to age, and the board keeps drawing
