# Spec Delta

## MODIFIED Requirements

### Requirement: Fleet dashboard

`spinloop dashboard` SHALL open an interactive, full-screen view of the resolved target:
one panel per node, arranged in a grid and refreshed
continuously without operator input. It is the one place where what the fleet is
doing and acting on it meet: unlike `fleet metrics --watch`, it takes keyboard
input and drives the node the operator has selected.

When the resolved target is a fleet file that names a gateway, the view SHALL
additionally show a card for that gateway, after the node panels, and the
gateway SHALL be part of the same selection, refresh and detail-view machinery
as the nodes — with the exceptions that the gateway takes no actions and has
no engine to start, stop or keep.

The target SHALL resolve as it does for every other command that acts on a
fleet, so a single named environment opens as a board of one panel. The
dashboard SHALL be openable and usable from cold — a fleet where nothing is up:
every panel SHALL show its node's outcome and reason rather than metrics, and a
node SHALL be startable from within the dashboard.

A problem with the target itself (a missing or unparseable fleet file, an
environment that is not registered) SHALL fail the command before the view
opens, as it does for the other commands that act on a fleet; a problem
with any node SHALL NOT.

#### Scenario: A mixed fleet renders every node

- **WHEN** the operator opens the dashboard against a fleet with some nodes
  answering and some not
- **THEN** every node has a panel: answering nodes show their metrics, the others
  show their outcome and reason, and the view keeps running

#### Scenario: A named environment opens as one panel

- **WHEN** the operator runs `spinloop dashboard --node prod` in a directory
  holding no fleet file
- **THEN** the view opens on that environment alone, and the absent file is not
  an error

#### Scenario: Opening on a fleet where nothing is up

- **WHEN** the operator opens the dashboard and no node is reachable
- **THEN** every panel shows its node's outcome and reason
- **AND** the dashboard does not exit, and starting a node from it works

#### Scenario: A fleet-file problem fails before the view

- **WHEN** the named fleet file is missing or unparseable
- **THEN** the command fails naming the problem, and no interactive view opens

#### Scenario: A non-interactive context is refused

- **WHEN** the dashboard is run with its input or output not on a terminal, such
  as through a pipe or in the background
- **THEN** it fails with a message pointing at `fleet metrics --watch`, and it
  does not enter raw terminal mode or emit screen escapes

#### Scenario: The fleet-scoped spelling names its replacement

- **WHEN** the operator runs `spinloop fleet dashboard`
- **THEN** it fails naming `spinloop dashboard` as the command that replaced it

#### Scenario: A fleet file naming a gateway shows its card

- **WHEN** the operator opens the dashboard against a fleet file that names a
  gateway
- **THEN** the view shows the node panels and a card for the gateway, after the
  nodes, and the card is selected and opened exactly like a node

## ADDED Requirements

### Requirement: The dashboard shows a card for the gateway

When the resolved target is a fleet file whose gateway section names a gateway,
the dashboard SHALL show a card for the gateway: one panel per gateway, after
the node panels, refreshed continuously on the dashboard's own cadence. The
card SHALL show the gateway's address and its reachability: the dashboard SHALL
poll the gateway's `/health` endpoint — the readiness the gateway exposes so an
operator can tell the gateway down from the fleet down — and show the result
for the gateway as it shows a node's outcome and reason. A poll that fails SHALL
be shown on the card as the reason it cannot be reached, not as an error that
closes the view.

The gateway card SHALL NOT offer any action: it has no engine to start, stop
or keep, and the start, stop, keep and abort keys SHALL drive nothing for it.
The format, refresh and quit keys are board-level and SHALL work for the card
as they do for the nodes. The card SHALL be selectable like any other entry
and SHALL open its own details screen with the same key the node panels open.

#### Scenario: The gateway's card shows its health

- **WHEN** the operator opens the dashboard against a fleet file naming a gateway
  that answers `/health`
- **THEN** the gateway's card shows its address and that the gateway is up

#### Scenario: An unreachable gateway shows why

- **WHEN** the operator opens the dashboard against a fleet file naming a gateway
  that does not answer `/health`
- **THEN** the gateway's card shows its address and the reason it cannot be
  reached, and the view keeps running

#### Scenario: The gateway card offers no actions

- **WHEN** the operator selects the gateway's card and presses the start, stop,
  keep or abort keys
- **THEN** the dashboard drives nothing and shows the gateway's card unchanged

#### Scenario: The gateway card is not shown for a target that names none

- **WHEN** the operator opens the dashboard against a fleet file with no gateway
  section, or against a single named environment
- **THEN** the view shows only the node panels and no gateway card

### Requirement: The gateway card's details screen streams the gateway's logs

Entering the gateway card SHALL open a full-screen details screen for the
gateway, the same way enter opens a node's detail view: replacing the grid,
closing with escape, and leaving the fleet's refresh and any in-flight action
on any node running behind it.

The details screen SHALL show the gateway's address and reachability — the same
facts its card shows — and SHALL state whether log streaming is available for
it. For a cloud-deployed gateway — one whose stack is deployed on the control
plane — the details screen SHALL stream the gateway's logs, following new output
while the screen is open: the logs the deployed function writes, read from the
function's own log group. Following new output SHALL stop when the operator
pauses it and resume when the operator resumes it, the same pause and resume
the node detail view offers, and the screen SHALL show whether the log is
following or paused. For any other gateway — a foreground gateway, or one whose
stack cannot be found — the details screen SHALL state that log streaming is
only available for cloud-deployed gateways, rather than an empty pane or a
failure.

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
