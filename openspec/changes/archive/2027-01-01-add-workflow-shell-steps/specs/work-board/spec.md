# Spec Delta

## MODIFIED Requirements

### Requirement: The card tells the item's situation

Each card SHALL show its item's id and its `prompt`, clipped to the
card's width rather than wrapped, and its priority where it has one. An item
naming a workflow SHALL show its current step in place of the prompt: its
name and position among the steps. A running card SHALL also show the model
it runs against and the time since it started. A card's state SHALL be told
by the colour that reports it — amber for running, green for done, red for
failed — never the brand accent.

#### Scenario: Long instructions are clipped, not wrapped

- **WHEN** an item's prompt is longer than its card is wide
- **THEN** the card shows its beginning, clipped, and the card keeps its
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
  item's steps, in place of the prompt

#### Scenario: A workflow card between steps shows the next step

- **WHEN** a workflow item's step has ended and its next step has not been
  admitted
- **THEN** the card shows the next pending step's name and position

### Requirement: The selection and the item's detail

The operator SHALL move the selection between cards with the arrow keys —
between columns sideways, within a column up and down — and the board SHALL
mark the selected card with the brand accent alone. Enter SHALL open that
item's detail: its `prompt`, directory, tags, every time its record
carries, and, where it failed, the reason — each wrapped to the frame's
width. Where the item names a workflow, the detail SHALL show its steps
instead: each step's name, state and times, in order.

#### Scenario: The detail shows the whole item

- **WHEN** the operator opens the detail of a failed item with a long
  prompt
- **THEN** the full prompt, its directory, tags, timings and failure
  reason are all shown, each wrapped to the frame where it is wider than
  the frame is wide

#### Scenario: A record taller than the terminal is truncated honestly

- **WHEN** the operator opens the detail of an item whose prompt fills
  more rows than the terminal has
- **THEN** the frame closes inside the terminal with its keys on screen,
  what does not fit is replaced by a note counting its rows, and nothing
  falls past the bottom edge unseen

#### Scenario: The detail of a workflow item shows its steps

- **WHEN** the operator opens the detail of an item naming a workflow
- **THEN** the detail shows each step's name, state and timings, in
  the workflow's order, in place of a single prompt

### Requirement: The board adds an item

The operator SHALL be able to add an item without leaving the board: a key
opens a form over the board showing the item's six fields — id,
`prompt`, working directory, model, tags, priority — marking the three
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
