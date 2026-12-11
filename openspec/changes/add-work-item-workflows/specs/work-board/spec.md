# Spec Delta

## MODIFIED Requirements

### Requirement: The card tells the item's situation

Each card SHALL show its item's id and its instructions, clipped to the
card's width rather than wrapped, and its priority where it has one. An item
naming a workflow SHALL show the step it is on in place of instructions: its
name and position among the item's steps. A running card SHALL also show the
node it runs on and the time since it started. A card's state SHALL be told
by the colour that reports it — the amber of running, the green of done, the
red of failed — never by the brand accent.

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
instead: each step's name, state, node and times, in order.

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
- **THEN** the detail shows each step's name, state, node and timings, in
  the workflow's order, in place of a single set of instructions
