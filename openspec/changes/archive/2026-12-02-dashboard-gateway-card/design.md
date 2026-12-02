# Design

## Context

The dashboard (`cmd/spinloop/dashboard_model.go` + `dashboard_render.go` +
`dashboard_detail.go`) is a Bubble Tea program over a fleet target. It holds a
`[]dashEntry` (one per fleet-file node), each carrying the node's resolved
`fleet.Node` and its last reading. The detail view is a full-screen mode that
polls one entry's log through the same `fleet.LogsCall`/`FanOutNodes` seam as
the metrics rounds, following new output on a tick. The fleet file's gateway
section (`fleet.GatewayConfig`) names the gateway's URL and its token variable
— a section, not a node: it has no control API, no start/stop, no engine.

The gateway (`internal/gateway`) serves `GET /health` — an unauthenticated-
reachable readiness answer (behind the caller token) — and the fleet's whole
surface. A cloud-deployed gateway (`spinloop gateway deploy`) writes its logs
to a CloudWatch log group named `/cloud-vm-llm/lambda/gateway`, created by the
gateway stack; the live function config names the group via `GetGatewayFunctionInfo`.

## Goals / Non-Goals

**Goals:**
- A gateway card on the dashboard whenever the fleet file names a gateway, drawn before the node panels.
- The card shows the gateway's address and reachability, polled via `/health`.
- The card's details screen shows the same status, and streams the gateway's logs for cloud-deployed gateways, following new output with pause/resume — the same shape as the node detail view.

**Non-Goals:**
- Log streaming for foreground (self-hosted) gateways — the details screen says it is only available for cloud-deployed gateways.
- Any new gateway endpoint: the card is read-only and uses `/health` as it exists.
- Any new action on the gateway: it is not startable, stoppable or keepable.
- The gateway's own deploy/destroy/show commands: unchanged.

## Decisions

- **The gateway is a new entry kind in the board, not a node.** A `dashGateway`
  is carried alongside the entries (a parallel slice, like `results`/`actions`),
  and the grid draws it as a card before the nodes. Reusing `dashEntry` for it
  would force a node-shaped result into a surface that has no engine; a
  dedicated shape keeps the card honest. The gateway is read-only, so it never
  enters the start/stop/keep machinery.

- **Detection: probe the gateway stack, not the URL.** A URL pattern sniffing
  is fragile (custom domains, reverse proxies). The dashboard asks the control
  plane whether the gateway stack is deployed — the same read `gateway show`
  performs (`cloud.ReadStackInfo` + `cloud.GetGatewayFunctionInfo`) — and uses
  the function's log group for the stream. No AWS call is made unless the
  operator opens the gateway's details screen, so a board with a foreground
  gateway never touches AWS.

- **Card health via `/health`, with the fleet file's token.** The gateway's
  `/health` is the readiness the gateway exposes for exactly this purpose. The
  card polls `GET <url>/health` with `Authorization: Bearer <token>` resolved
  from the gateway section's `tokenEnv` (default `OPENAI_API_KEY`), the same
  resolution the gateway itself uses. A poll failure is shown on the card as
  the reason — never an error that closes the view. A token reference that
  resolves to nothing is the same: the card carries the reason and the poll
  never starts, the way a broken node is drawn — the board always opens.

- **Log streaming reads the gateway's own log group.** A new
  `internal/cloud` reader (sibling to `FetchLogs`) queries one group — the
  group the function config names — with the same overlap-cursor follow
  discipline `FollowCursor` gives the engine/boot logs, so a follow never
  prints an event twice and never pages an unbounded window. The reader is
  bounded by a tail (the same 1000-event cap the cloud node uses), and the
  detail screen polls on the same cadence the node detail view uses.

- **The details screen is a second layout, not a reuse of the node's.** The
  node detail view has a metrics section (same lines the tile draws); the
  gateway card has no metrics section. Its details screen is the address and
  reachability plus the log pane, in the same three-section visual idiom
  (header / content / footer). The pause/resume key (`f`) and wrap key (`w`)
  are shared with the node detail view.

- **The card is read-only.** Keys that would drive a node (`s`, `x`, `k`,
  `a`) drive nothing for the gateway and the key help does not name them — the
  same offer-gating the footer already uses for nodes.

## Risks / Trade-offs

- [A gateway whose stack is deployed but whose logs the dashboard cannot read] →
  the details screen reports the failure with the reason, and the card keeps
  showing the `/health` result; the view never closes.
- [AWS credentials absent or expired] → the probe fails and the details screen
  states the limit, exactly as the node detail view shows a node's outcome;
  the card is unaffected (it only needs the gateway's `/health`).
- [The health poll races a slow gateway] → the poll carries a short timeout and
  the card shows the failure as the reason, never a hang.
- [Log group name drift] → the dashboard reads the group from the function's
  live config, not from the stack's naming convention, so a renamed or
  CDK-managed group is still found.
- [A fleet file with a gateway section and no reachable gateway] → the card
  shows the failure reason; the view stays open, like a failing node panel.
