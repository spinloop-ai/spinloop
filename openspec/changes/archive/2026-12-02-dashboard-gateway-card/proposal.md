# Proposal

## Why

A fleet file that names a gateway is invisible to the dashboard: it shows one
tile per node and nothing for the gateway that serves the whole fleet. The
operator who wants to know whether the gateway is up, or to watch what it is
doing, has to leave the view and run the gateway's own commands. The gateway
is the fleet's front door, so it belongs on the board the same way a node does.

## What Changes

- The dashboard SHALL show a card for the gateway when the fleet file names one, in addition to the node tiles. The card shows the gateway's address and its reachability (a poll of the gateway's `/health` endpoint, behind the gateway's own bearer token — the same readiness the gateway exposes so an operator can tell the gateway down from the fleet down). It is not a node: it is not startable, stoppable or keepable, and it takes no actions.
- The gateway card's details screen (`enter` on the card) SHALL stream the gateway's logs — but only for a cloud-deployed gateway. Detection probes the gateway stack (the same read `gateway show` performs): when the stack is deployed, the dashboard streams the function's own CloudWatch log group, following new output the way the node detail view follows an engine log. For a gateway that is not cloud-deployed, the details screen shows the same status and states that log streaming is only available for cloud-deployed gateways.
- Log streaming is the one new capability; the card itself is read-only and needs no new surface on the gateway.

No existing requirement is removed or reworded beyond the additions this change introduces.

## Capabilities

### New Capabilities
- None — the gateway card is a dashboard concern, and the dashboard lives in `fleet-client`.

### Modified Capabilities
- `fleet-client`: the dashboard requirements gain the gateway card and the gateway details screen as part of the grid and detail view.

## Impact

- `cmd/spinloop/dashboard_model.go`, `dashboard_render.go`, `dashboard_detail.go`, `dashboard.go`, `fleet_dashboard.go`: a gateway entry in the model (parallel to the node entries), a card render, the gateway's own details screen, and the log-follow chain for the gateway's log group.
- `internal/cloud/logs.go` (or a sibling): a reader for the gateway's own log group — the group is discovered from the deployed function's config, not the engine/boot convention.
- New gateway client seam in `cmd/spinloop` or `internal/fleet`: poll `/health` with the fleet file's gateway token.
- `internal/cloud/gateway.go`: the stack probe the dashboard uses (already exists as `GetGatewayFunctionInfo` + `ReadStackInfo`).
- `openspec/specs/fleet-client/spec.md`: the dashboard requirements gain the gateway card and details screen.
- No API surface changes on the gateway itself; no new flags; no new config.
