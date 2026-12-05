# Proposal

## Why

The fleet's gateway is not a node — it has no engine, no control API — yet
`gateway` is the first name an operator reaches for when looking for the
gateway's logs, and today a node wearing that name would shadow the fleet's
gateway section. `spinloop logs` can already read every node's engine output,
but there is no way to read the gateway's own output from the CLI: the only
place it streams is the dashboard's gateway card.

## What Changes

- **BREAKING** A fleet file that lists a node named `gateway` is rejected:
  the name is reserved for the fleet's gateway, so `--node gateway` can never
  mean two things. The failure names the reservation and the fix.
- `spinloop logs --node gateway` reads the fleet's gateway logs — the same
  source the dashboard's gateway card streams: the deployed gateway function's
  own CloudWatch log group, read with the caller's credentials. One-shot tail,
  `--follow`, `--limit`, `--since` and `--format json` all work as they do for
  nodes; a gateway that is not cloud-deployed is reported as such.
- `spinloop gateway logs` is a signpost: it fails naming
  `spinloop logs --node gateway` (with the fleet file in play) as the command
  that reads the gateway's logs, the way the moved `fleet logs`/`cloud logs`
  spellings name their replacements.

## Capabilities

### New Capabilities

(none)

### Modified Capabilities

- `fleet-config`: a node named `gateway` is a reserved name — parsing a file
  that lists one fails naming the reservation.
- `fleet-client`: `spinloop logs --node gateway` reads the fleet's gateway
  logs (the deployed function's log group), distinct from every node's engine
  output, with the same follow/limit/since/format behaviour.
- `fleet-gateway`: `spinloop gateway logs` signposts to
  `spinloop logs --node gateway`.

## Impact

- `internal/fleet/config.go` — reserved-name check in `validate()`, exported
  name constant.
- `cmd/spinloop/fleet_logs.go` / new `cmd/spinloop/gateway_logs.go` — the
  `--node gateway` intercept and the gateway log tail (reusing the dashboard's
  stack probe and the cloud log reader it already uses).
- `cmd/spinloop/gateway.go` — the `logs` signpost subcommand.
- Docs: the `logs` and `gateway` pages under `docs/`.
- No new dependencies; the gateway log read uses `internal/cloud`'s existing
  `FetchGatewayLogs` and `FollowCursor`.
