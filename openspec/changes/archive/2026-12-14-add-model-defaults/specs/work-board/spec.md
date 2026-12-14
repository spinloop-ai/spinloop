# work-board delta

## MODIFIED Requirements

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
