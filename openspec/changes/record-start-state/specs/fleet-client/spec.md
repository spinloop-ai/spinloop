# Spec Delta

## MODIFIED Requirements

### Requirement: Dashboard panels show a health indicator

Each panel SHALL show a coloured status glyph alongside its node's name,
distinct from the border colour that marks the selected panel, so a node's
health reads at a glance across a grid of many panels without reading each
panel's text. The glyph SHALL be shown in every panel shape: a settled
answer, an action in flight, a panel awaiting its first refresh, and a panel
showing a failed outcome.

A tile SHALL draw its first line — the glyph, the node's name, and what the
node is doing — as a header bar: light text on one background colour running
the tile's full width, so the name reads as the panel's title rather than as
another line of the panel's body. That background SHALL be a single neutral
colour, the same on every tile, so it never competes with the glyph's own
colour for what a node's health is read from.

A node's health SHALL fall into exactly one of five tiers: healthy,
attention, unhealthy, not serving, and unknown. Healthy is coloured green,
attention yellow, and unhealthy red. Not serving and unknown are both
coloured grey and read as "nothing to watch" rather than "something is
wrong"; the two stay apart by their marks — not serving is the same filled
dot as the other tiers in a faded shade, and unknown keeps its `?` — so a
node known to be undeployed never reads as a node the dashboard has not
heard from yet.

- **Healthy**: the node answered its last refresh, that answer is current, its
  engine is not crashed, not `idle`, not `stopped`, not `undeployed`, not
  `starting`, and — when the daemon reports readiness for it — the engine is
  ready. A `running` node whose daemon reports no readiness (an older daemon,
  or a runner with no known health check) counts as healthy too, rather than
  reporting a health tier the daemon cannot actually back.
- **Attention**: the node has a start or stop action in flight for it, is
  `running` with its daemon explicitly reporting the engine not yet ready,
  or is `starting` — a start is in progress on it.
- **Unhealthy**: the node's engine has crashed, or its last refresh's
  outcome was a failure (`unreachable`, `unauthorized`, `config-error`,
  `failed`, or `unsupported`).
- **Not serving**: the node answered its last refresh, that answer is current,
  no action is in flight for it, and its engine is not serving — its state is
  `idle`, the daemon has started nothing, `stopped`, a daemon engine that was
  stopped, or `undeployed`, a cloud environment with no instance at all.
- **Unknown**: no current status can be determined for the node — it has not yet
  answered any refresh, its last refresh answered without reporting an engine
  state, or its newest answer has aged well past its cadence and no longer
  describes the node now.

#### Scenario: A running, ready node reads healthy

- **WHEN** a node's last completed refresh reports its engine `running` and
  its daemon reports the engine ready
- **THEN** its panel's status glyph is green

#### Scenario: A running node still loading reads attention

- **WHEN** a node's last completed refresh reports its engine `running` and
  its daemon reports the engine not yet ready
- **THEN** its panel's status glyph is yellow, even though its engine state
  reads `running`

#### Scenario: A running node with no readiness signal reads healthy

- **WHEN** a node's last completed refresh reports its engine `running` and
  its daemon reports no readiness for it
- **THEN** its panel's status glyph is green, the same as before this
  daemon-side signal existed

#### Scenario: A crashed node reads unhealthy

- **WHEN** a node's last completed refresh reports its engine `crashed`
- **THEN** its panel's status glyph is red

#### Scenario: An unreachable node reads unhealthy

- **WHEN** a node's last refresh could not reach its daemon
- **THEN** its panel's status glyph is red, alongside the outcome and reason
  already shown

#### Scenario: A node awaiting its first refresh reads unknown

- **WHEN** the dashboard opens and a node has not yet answered any refresh
- **THEN** its panel's status glyph is grey, until its first refresh lands

#### Scenario: An answer without a state reads unknown

- **WHEN** a node's last refresh answered but reported no engine state
- **THEN** its panel's status glyph is grey

#### Scenario: A node whose answer has gone stale reads unknown

- **WHEN** a node last answered `running` and has not answered since, long
  enough that the answer no longer describes the node now
- **THEN** its panel's status glyph is grey rather than the green that answer
  earned when it was current

#### Scenario: An action in flight reads attention

- **WHEN** the operator starts or stops a node and that action has not yet
  finished
- **THEN** that node's panel's status glyph is yellow while the action is in
  flight, whatever the node's last completed refresh reported

#### Scenario: An undeployed node reads not serving

- **WHEN** a node's last completed refresh reports its engine `idle` and no
  start or stop is in flight for it
- **THEN** its panel's status glyph is the faded grey dot, not the green of
  a serving node

#### Scenario: A stopped node reads not serving

- **WHEN** a node's last completed refresh reports its engine `stopped` — a
  daemon engine that was stopped — and no start or stop is in flight for it
- **THEN** its panel's status glyph is the faded grey dot, not the green of
  a serving node

#### Scenario: An undeployed cloud environment reads not serving

- **WHEN** a cloud environment's last completed refresh reports it
  `undeployed` — it has no instance at all — and no start or stop is in
  flight for it
- **THEN** its panel's status glyph is the faded grey dot, not the green of
  a serving node

#### Scenario: An undeployed node with a start in flight reads attention

- **WHEN** a node's last completed refresh reports its engine `idle` or
  `stopped` and a start for it has not yet finished
- **THEN** its panel's status glyph is yellow while the start is in flight,
  never the grey of not serving

#### Scenario: Not serving and unknown keep different marks

- **WHEN** a grid holds both a node that has answered with `idle` and a node
  that has not yet answered any refresh
- **THEN** the first shows the faded grey filled dot and the second the grey
  `?`, so the two greys are told apart by their mark

#### Scenario: A starting node reads attention

- **WHEN** a node's last completed refresh reports its state `starting` and no
  start or stop is in flight for it
- **THEN** its panel's status glyph is yellow

The board SHALL carry a title bar of its own along the top of the frame, on
the same surface a tile's header bar uses: the product's name, the screen in
view, and — pushed to the right — the fleet file and what is on that screen. A
terminal too narrow for both halves SHALL keep the left one rather than wrap
the bar onto a second row. The grid and the detail view SHALL draw their title
bar from one place, so the two screens cannot title themselves differently.

The board SHALL use exactly one accent colour, the mint of the spinloop logo,
and SHALL use it only where nothing about a node is being reported: the title
bar's product name, and the border of the selected panel. A node's own state —
the health glyph, the resource bars — SHALL keep the terminal's green, amber
and red, which say what an engine is doing rather than whose product this is.

In the frame's key help, each entry SHALL be drawn as the key and what that
key does: the key in the terminal's own text colour, and what it does a step
back in the muted ink, so the keys are what a glance over the footer picks out.
The prose beside them — a confirmation's question, an action's outcome — SHALL
be left as it is.

#### Scenario: A key stands out from what it does

- **WHEN** the key help is drawn
- **THEN** each key keeps the terminal's own text colour and what it does is
  drawn in the muted ink beside it
- **AND** the status line and a confirmation's question are not drawn that way

#### Scenario: The selected panel is marked in the accent

- **WHEN** the operator moves the selection onto a panel
- **THEN** that panel's border is drawn in the brand accent, and no colour that
  reports a node's state is used for it

#### Scenario: The title bar names the product and the screen

- **WHEN** the dashboard is open on the grid or on a node's detail view
- **THEN** the top of the frame carries a title bar naming the product and that
  screen, with the fleet file and the screen's own details to the right

#### Scenario: A narrow terminal keeps the left half of the title bar

- **WHEN** the terminal is too narrow for both halves of the title bar
- **THEN** the product and the screen are kept and the right half is dropped,
  and the bar stays one row

#### Scenario: The header bar does not carry the health colour

- **WHEN** two nodes of different health are shown side by side
- **THEN** both tiles' header bars are the same colour, and the two nodes are
  told apart by their glyphs

#### Scenario: The glyph is distinct from the selection border

- **WHEN** the operator moves the selection onto a panel
- **THEN** the selected panel's border colour changes as it does today, and
  every panel's status glyph colour is unaffected by which panel is selected
