# Spec Delta

## MODIFIED Requirements

### Requirement: The board acts through the work list API

The board SHALL offer the work list API's actions on the selected
item: a key that aborts a running item, a key that retries a failed one, a
key that removes one that is not running, and a key that sets a card's
priority. A removal and a retry SHALL each ask on screen for confirmation before
they are sent, defaulting to not proceeding, a declined or abandoned question
sending nothing and saying so. An accepted action SHALL be shown underway
on the status line until the API answers, and the answered action's effect
— the card moving, the card leaving, the card's priority changing — SHALL
follow on the next read that
sees it. Where the API refuses — aborting what is not running, retrying what has not failed, removing a
running item, an id the list no longer carries — the board SHALL show the
refusal on its status line, worded the way the API states it, and keep
drawing. While an action is underway the board SHALL keep a spinner moving,
and the keys it names on screen SHALL be only those that would do
something to what is selected: abort on a running card, retry on a failed
one, remove on any card that is not running, and set the priority of any
card.

#### Scenario: A running card is aborted

- **WHEN** the operator aborts a running item's card and the API stops it
- **THEN** the status line says it is stopped and the card stands under
  Backlog once the next read sees it

#### Scenario: A failed card is retried

- **WHEN** the operator retries a failed item's card, confirms, and the API
  accepts
- **THEN** the status line says it is back in the backlog and the card
  stands under Backlog once the next read sees it

#### Scenario: A retry asks first

- **WHEN** the operator asks to retry a failed card
- **THEN** the board asks, and nothing is sent until yes is given

#### Scenario: A declined retry sends nothing

- **WHEN** the operator declines or abandons the retry question
- **THEN** nothing is sent, the board says so, and the card remains under
  Failed

#### Scenario: A removal asks first

- **WHEN** the operator asks to remove a backlog card
- **THEN** the board asks, and nothing is sent until yes is given

#### Scenario: A declined removal sends nothing

- **WHEN** the operator declines or abandons the removal question
- **THEN** nothing is sent, the board says so, and the card remains

#### Scenario: A refusal keeps the board

- **WHEN** an action the API refuses is attempted — a running item
  removed, a backlog item aborted, a done item retried — or the API cannot be reached for it
- **THEN** the status line carries the refusal worded as the API states it,
  or the fault, and the board keeps drawing

## ADDED Requirements

### Requirement: The board sets an item's priority

The board SHALL offer a key on the selected card that opens a one-field
form over the board — the item's new priority — the way the add form
stands over the board, and nothing more. The field SHALL stand only as a
whole number or as nothing: keystrokes that are not digits or a leading
minus SHALL not enter the field, and the form SHALL NOT ask the API
about anything that is not a number. The form SHALL be pre-filled with
the item's current priority, so the operator edits the one number rather
than re-type it. Sending belongs to the work list API — the same path the
one-shot `work priority` command sends — and the API SHALL be the only
judge of the ask: a refusal SHALL keep the form open, carry the refusal
into it worded the way the API states it, and leave the operator to
correct the field and send again. Where the API accepts, the form SHALL
close, the status line SHALL say the item's priority is the new number,
and the board SHALL ask the list again at once so the card's new priority
stands in the next read. Escape SHALL send nothing: the form closes and
says nothing was sent. The board SHALL NOT pause behind the form: reads
keep their cadence, and the selection keeps its place until the form
closes.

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

#### Scenario: A non-numeric priority does not stand

- **WHEN** the operator types text that is not a number into the priority
  field
- **THEN** the keystroke does not enter the field, and no API call is
  made about it

#### Scenario: Escape sends nothing

- **WHEN** the operator presses escape in the priority form
- **THEN** the form closes, nothing is sent, and the board says nothing
  was sent
