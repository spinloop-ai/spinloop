# Spec Delta: work-board

## MODIFIED Requirements

### Requirement: The card tells the item's situation

Each card SHALL show its item's id and its instructions, clipped to the
card's width rather than wrapped, and its priority where the item has one.
A running card SHALL also show the model it runs against and the time since
it started, counted up as it is watched. A card's state SHALL be told by the
colour that reports it — the amber of running, the green of done, the red of
failed — as the work list colours the same state, and never by the brand
accent.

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

### Requirement: The board adds an item

The operator SHALL be able to add an item to the run's work list without
leaving the board: a key SHALL open a form over the board showing the item's
six fields — its id, instructions, working directory, model, tags, and
priority — marking the four the item cannot do without, and keeping the
field that takes keystrokes visibly the selected one. The form SHALL not
pause the board behind it: reads keep their cadence, and the selection keeps
its place until the form closes.

#### Scenario: An item is added end to end

- **WHEN** the operator opens the form, fills its fields, and sends what
  the API accepts
- **THEN** the form closes, the status line says the item is added, and
  once the board has read again the new card stands under Backlog

#### Scenario: A refusal is corrected in the form

- **WHEN** the operator sends an id the list already carries
- **THEN** the form stays open carrying the refusal as the API states it,
  and a second send after correcting the id closes it as added