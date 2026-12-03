# Spec Delta

## MODIFIED Requirements

### Requirement: The dashboard shows a card for the gateway


When the resolved target is a fleet file whose gateway section names a gateway,
the dashboard SHALL show a card for the gateway, drawn before the node panels,
refreshed on the same cadence as the control plane calls behind the node cards.
The card SHALL show the gateway's address, its reachability — polled from the
gateway's `/health` — and the node count, read from the gateway's `/v1/fleet`
topology. A failed poll — or a token reference that resolves to nothing —
SHALL be shown on the card as the reason, never as an error that closes the view.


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
- **THEN** the card shows the address and the reason, the polls never
  start, and the view keeps running

#### Scenario: The gateway card is not shown for a target that names none

- **WHEN** the operator opens the dashboard against a fleet file with no gateway
  section, or against a single named environment
- **THEN** the view shows only the node panels and no gateway card

#### Scenario: A fleet file naming a gateway shows its card

- **WHEN** the operator opens the dashboard against a fleet file that names a
  gateway
- **THEN** the view shows a card for the gateway first, then the node panels, and the card is selected and opened exactly like a node

#### Scenario: The card shows the node count

- **WHEN** the operator opens the dashboard against a fleet file naming a gateway
  that answers `/v1/fleet`
- **THEN** the gateway's card shows how many nodes the gateway fronts

### Requirement: The gateway card opens a details screen


Entering the gateway card SHALL open a full-screen details screen for the
gateway, the same way enter opens a node's detail view: replacing the grid,
closing with escape, and leaving the fleet's refresh and any in-flight action
on any node running behind it. The details screen SHALL show the gateway's
address, its reachability and the node count — the same facts its card shows.


#### Scenario: The details screen replaces the grid

- **WHEN** the operator enters the gateway card
- **THEN** the view replaces the grid with the details screen, and escape returns to the grid

#### Scenario: The details screen shows the node count

- **WHEN** the operator enters the gateway card
- **THEN** the screen shows the address, the reachability and the node count
