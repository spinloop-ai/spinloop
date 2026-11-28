# Spec Delta

## ADDED Requirements

### Requirement: Setting an item's priority through the work list API

The work list API SHALL serve `POST /v1/items/{id}/priority`, which sets
the priority of the item named: the item's priority is the number the
request carries — a whole number, negative where the request says so —
and the items file is re-written with the new priority, carrying the
run's view of every other item unchanged, the way the add and remove
paths rewrite it. The run's view SHALL carry the new priority too, so the
loop's next admission pass reads the item at the rank the request set.
Only the priority SHALL change: the item's id, instructions, working
directory and tags SHALL NOT change, and the item's record, kept output
and position in the file SHALL NOT change. The pass that handles the
request SHALL NOT admit the item before the file and the view carry the
change. An id the items file does not carry SHALL be refused as not
found, naming the id; an id that is carried SHALL be answered where the
file carries the item regardless of its state — a backlog item, a running
one, a done or failed one — because the priority is the item's own field,
and the admission sort reads it wherever the item is backlog again.

#### Scenario: An item's priority is set

- **WHEN** a request sets the priority of an item the items file carries
- **THEN** the items file carries the new priority for that item, the
  run's view holds the new priority, and the API answers with the new
  priority

#### Scenario: The other fields are untouched

- **WHEN** a request sets an item's priority
- **THEN** the item's id, instructions, directory and tags are unchanged
  in the file, and the other items are unchanged

#### Scenario: A negative priority is set

- **WHEN** a request sets an item's priority to a negative number
- **THEN** the items file carries the negative priority and the run's view
  holds it

#### Scenario: An unknown id is refused

- **WHEN** a request sets the priority of an id the items file does not
  carry
- **THEN** the API answers not found, naming the id
