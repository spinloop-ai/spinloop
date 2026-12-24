# Proposal

## Why

The CLI has foreground `serve` and fleet-aware `up`, but no detailed command family for explicit daemon model operations. The alpha `serve --api` mode also splits control-API ownership between foreground serve and daemon; users who want the API should run `spinloop daemon`.

## What Changes

- Add `spinloop model serve [--daemon URL] [deployment params]`. It is daemon-only, accepts an explicit deployment rather than a Spinloop or alias, and uses the existing explicit-start API.
- Add `spinloop model stop [--daemon URL] (--instance-id ID | --all) [--yes]`. It requires one explicit target and confirmation for destructive stops; it never defaults to stop-all.
- Add `spinloop model status [--daemon URL] [--instance-id ID]`. It is read-only and returns all daemon model instances, or one explicitly selected instance, as raw JSON.
- Add `spinloop model ls [--daemon URL]`. It is read-only and returns the daemon's registered aliases with safe deployment metadata through a new `GET /v1/aliases` route.
- For all model commands, `--daemon` overrides `SPINLOOP_DAEMON_URL`, which overrides the default `http://127.0.0.1:4242`.
- Reuse the existing `StartRequest`, `StopRequest`, instance manager, authentication, and transport behaviour. Do not add daemon routes or a stored-config/stored-key fallback.
- Remove the alpha `serve --api` mode and its foreground API instance. Top-level `spinloop serve` remains foreground-only, and `spinloop up` retains fleet-first dispatch with a `serve` fallback. The removed flags fail as unknown flags, with no compatibility alias or special migration hint.
- Existing daemon-local alias metadata/start routes remain unchanged.

## Capabilities

### New Capabilities

- `model-cli`: the detailed daemon-only `model serve`, `model stop`, `model status`, and `model ls` command family, including explicit parameter/target validation, daemon request/response handling, and CLI output and completion conventions.

### Modified Capabilities

- `daemon-api`: the control API is exposed by `spinloop daemon`; remove the alpha `serve --api` exposure and foreground opt-in behaviour, and add safe daemon alias listing.
- `daemon-alias-resolution`: add daemon-local alias listing with the same non-secret metadata and transport protections as single-alias reads.
- `daemon-api-contract`: add `GET /v1/aliases` to the published OpenAPI contract and its safe response schema.
- `serve-daemon`: remove the foreground serve API instance and its start/stop conflict behaviour, while retaining foreground serve and fleet-first `up` dispatch.
- `local-serving`: remove the `serve` API flag and API-specific log behaviour, while retaining the foreground view and stdio behaviour.
- `api-logging`: apply control-API request logging only where the daemon exposes the API; remove `serve --api` references.

## Impact

- `cmd/spinloop` gains the `model` command group and loses the alpha serve API flags and foreground API registration; its tests and documentation are updated with them.
- A small daemon client or transport seam is needed for explicit start, stop, status, and alias listing; it must not persist credentials or introduce another deployment grammar.
- `internal/daemon` and `docs/openapi.yaml` gain the safe `GET /v1/aliases` list route and its contract coverage.
- Existing resolver, daemon, fleet, and foreground behaviour remains in place. Alpha `serve --api` users run `spinloop daemon` instead.
