# Spec Delta

## MODIFIED Requirements

### Requirement: While the detail

While the detail stands open the command SHALL keep asking the API for the
item's kept output and show whatever arrives, an item with no output yet
shown as empty rather than as a fault. Once the item has ended the tail SHALL
make one final ask, so the output written up to its end is not missed, and
the tailing SHALL stop once that final ask has landed; once the item has
dropped out of the list the tailing SHALL stop the same way. The detail of
an item that has already ended SHALL show its kept output. Escape SHALL
return to the board; while a detail stands open the board SHALL not be quit
from, and the keys offered there are only those that do something there.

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