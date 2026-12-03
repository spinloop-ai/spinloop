# Proposal

## Why

The gateway is the fleet's front door — agents, the orchestrator and the
dashboard all reach the fleet through it — but the surfaces that check the
deploy report only the gateway itself, never what it fronts. `spinloop gateway
show` prints the Function URL, the stack state and the region (and, with
`--verbose`, the function diagnostics), and the dashboard's gateway card shows
the address and its reachability; neither names the fleet behind the gateway.
An operator checking a deploy has to open the fleet file separately to see
which nodes the gateway routes to.

## What Changes

- `spinloop gateway show` SHALL probe the deployed gateway's `/v1/fleet`
  endpoint and list the configured node names from the topology — in the
  topology's file order — alongside the URL, stack state and region. The probe
  presents the gateway's bearer token, resolved the same way the deploy
  resolves it (`--api-token`, else `SPINLOOP_API_TOKEN`). A gateway that
  answers nothing SHALL fail the command naming the gateway — the node list is
  a property of a reachable gateway, not of the deploy. When no caller token
  resolves, the deploy facts still print, the version and node list lines are
  omitted and the reason is noted to stderr. The fleet-file path — the
  undeployed-stack fallback — SHALL print the node names the gateway reports
  too, best-effort like the version line.
- The dashboard's gateway card SHALL report the node count — how many nodes
  the gateway fronts — drawn on the card tile and in the details screen's
  status section. The count is read from the gateway's `/v1/fleet` topology,
  not from the fleet file, so it names the fleet the gateway actually serves
  rather than the file this board was opened against.
- The gateway card's gateway API calls — the `/health` poll and the topology
  read — SHALL refresh on the same cadence as the control plane calls behind
  the node cards (the cloud-node interval, 60s), not the board's own tick.

## Capabilities

### New Capabilities

- None.

### Modified Capabilities

- `lambda-gateway-hosting`: the "Showing the deployed gateway" requirement —
  `gateway show` now lists the configured node names from the gateway's
  `/v1/fleet`.
- `fleet-client`: the "The dashboard shows a card for the gateway" requirement —
  the card reports the node count, read from the gateway's `/v1/fleet`, and the
  card's refresh cadence matches the cloud-node control plane cadence; and the
  "The gateway card opens a details screen" requirement — the details screen
  shows the node count.

## Impact

- `cmd/spinloop/gateway_hosting.go` — `runGatewayShow`: token resolution, the
  `/v1/fleet` probe and the node-list output.
- `cmd/spinloop/gateway_show_test.go` — the show tests gain the node-list and
  probe-failure cases.
- `cmd/spinloop/dashboard_gateway.go`, `dashboard_model.go`,
  `dashboard_render.go` — the card's topology probe, the node count line and
  the cloud-node cadence.
- `cmd/spinloop/dashboard_gateway_test.go`, `dashboard_model_test.go` — the
  card tests gain the node-count and cadence cases.
- No new dependency: `/v1/fleet` is the gateway's existing endpoint and the
  probe is a plain authenticated GET it already answers.
