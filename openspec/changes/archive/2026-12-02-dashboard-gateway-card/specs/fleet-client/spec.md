# Spec Delta

## ADDED Requirements

### Requirement: The dashboard shows a card for the gateway

When the resolved target is a fleet file whose gateway section names a gateway,
the dashboard SHALL show a card for the gateway, drawn before the node panels,
refreshed on the dashboard's own cadence. The card SHALL show the gateway's
address and its reachability, polled from the gateway's `/health`; a failed
poll — or a token reference that resolves to nothing — SHALL be shown on the
card as the reason, never as an error that closes the view.

#### Scenario: The gateway's card shows its health

- **WHEN** the operator opens the dashboard against a fleet file naming a gateway
  that answers `/health`
- **THEN** the gateway's card shows its address and that the gateway is up

#### Scenario: An unreachable gateway shows why

- **WHEN** the operator opens the dashboard against a fleet file naming a gateway
  that does not answer `/health`
- **THEN** the gateway's card shows its address and the reason it cannot be
  reached, and the view keeps running

#### Scenario: A token reference that resolves to nothing

- **WHEN** the operator opens the dashboard against a fleet file whose gateway
  token reference resolves to nothing
- **THEN** the card shows the address and the reason, the health poll never
  starts, and the view keeps running

#### Scenario: The gateway card is not shown for a target that names none

- **WHEN** the operator opens the dashboard against a fleet file with no gateway
  section, or against a single named environment
- **THEN** the view shows only the node panels and no gateway card

#### Scenario: A fleet file naming a gateway shows its card

- **WHEN** the operator opens the dashboard against a fleet file that names a
  gateway
- **THEN** the view shows a card for the gateway first, then the node panels, and the card is selected and opened exactly like a node

### Requirement: The gateway card is read-only

The gateway card SHALL NOT offer any action: it has no engine to start, stop
or keep, and the start, stop, keep and abort keys SHALL drive nothing for it.
The format, refresh and quit keys are board-level and SHALL work for the card
as they do for the nodes. The card SHALL be selectable like any other entry
and SHALL open its own details screen with the same key the node panels open.

#### Scenario: The gateway card offers no actions

- **WHEN** the operator selects the gateway's card and presses the start, stop,
  keep or abort keys
- **THEN** the dashboard drives nothing and shows the gateway's card unchanged

### Requirement: The gateway card opens a details screen

Entering the gateway card SHALL open a full-screen details screen for the
gateway, the same way enter opens a node's detail view: replacing the grid,
closing with escape, and leaving the fleet's refresh and any in-flight action
on any node running behind it. The details screen SHALL show the gateway's
address and its reachability — the same facts its card shows.

#### Scenario: The details screen replaces the grid

- **WHEN** the operator enters the gateway card
- **THEN** the view replaces the grid with the details screen, and escape returns to the grid

### Requirement: The gateway card's details screen streams the gateway's logs

For a cloud-deployed gateway — one whose stack is deployed on the control
plane — the details screen SHALL stream the gateway's logs from the function's
own log group, following new output while the screen is open, stopping and
resuming with the node detail view's pause and resume, and showing whether the
log is following or paused. For any other gateway, the details screen SHALL
state that log streaming is only available for cloud-deployed gateways, rather
than an empty pane or a failure.

#### Scenario: A cloud-deployed gateway streams its logs

- **WHEN** the operator opens the details screen of a gateway whose stack is
  deployed and its function has written logs
- **THEN** the screen shows the function's log lines, following new output as
  it is written

#### Scenario: A foreground gateway shows status and the streaming limit

- **WHEN** the operator opens the details screen of a gateway whose stack is not
  deployed
- **THEN** the screen shows the gateway's address and reachability and states
  that log streaming is only available for cloud-deployed gateways

#### Scenario: Pausing and resuming the gateway's log

- **WHEN** the operator pauses the log in the gateway's details screen
- **THEN** the screen stops picking up new output and shows that the log is
  paused
- **AND** resuming fetches and shows whatever the function wrote while paused
