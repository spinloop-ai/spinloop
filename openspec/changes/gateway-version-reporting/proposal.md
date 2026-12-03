# Proposal

## Why

The gateway is the fleet's front door — agents, the orchestrator and the dashboard all reach the fleet through it — but it reports no version of its own. The CLI's version-reporting surface stops at the daemon: `/v1/status` carries the build-time version, `spinloop status` / `metrics` / `fleet status` show it, and the control plane carries it in a response header — yet an operator cannot answer "is this gateway on the release I expect?" without SSH access. `spinloop gateway show` prints the Function URL, the stack's state and the region (and, with `--verbose`, the function's diagnostics) — no version anywhere. The non-cloud-hosted scenario is worse: the command is cloud-only, and the foreground gateway itself never prints its version.

## What Changes

- The gateway's `/health` response gains a `version` field — the gateway's own build-time version string — so the gateway reports itself the way the daemon reports itself through `/v1/status`. Additive and backward compatible.
- `spinloop gateway show` prints the gateway's version, probed from the gateway's own `/health`, in both scenarios:
  - **Cloud-hosted** (stack deployed): reads the gateway stack's outputs and status as today, then probes the Function URL's `/health` with the caller token (`--api-token` or `SPINLOOP_API_TOKEN`) and prints `version:`.
  - **Non-cloud-hosted** (stack not deployed): reads the fleet file's gateway section (`--fleet`, default `./fleet.yaml`) and probes the gateway's `/health` with the token the section names (resolved the way the dashboard resolves it), printing the address and `version:`.
- The version line is printed in both verbose and non-verbose output. When the probe cannot answer (gateway down, or the token is missing), the version line is omitted and the reason is noted to stderr — the rest of the output still prints and the command still succeeds, the way a node that does not answer its status is reported in `fleet status`.
- AWS credentials are required only on the cloud path. The non-cloud path works with no AWS at all.

## Capabilities

### New Capabilities

- (none)

### Modified Capabilities

- `fleet-gateway`: the health path's response carries the gateway's build-time version string; and `spinloop gateway show` gains the non-cloud-hosted path — reading the fleet file's gateway section and probing it, with no AWS at all.
- `lambda-gateway-hosting`: `spinloop gateway show` prints the version the gateway reported, probed from the gateway's own `/health`.

## Impact

- `internal/gateway/gateway.go` — the handler threads the build-time version in through `Options`, and the `/health` response gains the `version` field.
- `cmd/spinloop/gateway.go` / `gateway_hosting.go` — the show command probes `/health` in both scenarios; it gains a `--fleet` flag for the non-cloud path.
- `docs/commands/gateway.md` and the specs — the show output shape and the `/health` response shape change.
- `internal/cloud/gateway.go` — unchanged; the version comes from the gateway's own response, not from the stack.
