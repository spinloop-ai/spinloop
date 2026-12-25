# Proposal

## Why

Local CLI, fleet, and desktop clients need a way to drive a daemon without exposing its control API on a TCP port. HTTP over a Unix domain socket preserves the existing JSON API while providing a local transport whose access can be constrained by filesystem ownership and permissions.

## What Changes

- Add a daemon-only `--api-socket [<path>]` listener mode, mutually exclusive with `--api-addr` and `--loopback`; a bare flag uses `<resolved-config-dir>/daemon/spinloop.sock`, while an explicit path overrides it; existing TCP behaviour and defaults remain unchanged when the flag is absent.
- Serve the existing HTTP JSON control API over UDS. Bearer authentication remains available when configured; tokenless UDS is permitted only with an owner-only socket and parent directory, with unsafe configurations refused at startup.
- Make alias transport checks, request logging, listener cleanup, shutdown, and platform handling UDS-aware while preserving existing routes and resolved-alias metadata; alias-list entries additionally carry an explicit resolution status.
- Add explicit UDS client configuration for `spinloop model` (`--daemon` and `SPINLOOP_DAEMON_URL` accept `unix://` or `unix:` endpoints, with hidden legacy socket settings) and fleet daemon nodes, using HTTP clients with a Unix-socket dialer and no silent fallback to TCP. Inference engine endpoints remain host/port based.
- Update the OpenAPI transport documentation and user documentation so the desktop app can use the same contract; desktop-repository changes are outside this change.
- Include every alias in `GET /v1/aliases` with `status: "ok"` for resolved aliases or `status: "missing"` for failures, without exposing resolver details; single-alias reads and starts retain their existing error behaviour.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `daemon-api`: add UDS exposure, optional bearer authentication with a strict tokenless filesystem boundary, local UDS handling for alias security, and explicit alias-list resolution statuses.
- `daemon-alias-resolution`: define safe alias-list entries, including missing statuses without resolver details.
- `serve-daemon`: define the daemon socket mode, listener lifecycle, shutdown cleanup, and platform behaviour.
- `api-logging`: define safe request-caller identification for UDS requests.
- `model-cli`: define UDS URL endpoint selection, precedence, legacy compatibility, authentication, and bounded transport behaviour for model commands.
- `fleet-config`: define per-node control-socket configuration while keeping host/port semantics for inference routing.
- `fleet-client`: define UDS transport use for daemon nodes, including configuration errors and the prohibition on silent TCP fallback.

## Impact

Affects the Go daemon and CLI, `internal/modelclient`, fleet configuration and clients, OpenAPI documentation, and user-facing docs. Existing TCP clients, cloud/Lambda control-plane calls, gateways, harness launches, and inference engine endpoints remain supported. Alias-list responses add explicit status fields; single-alias responses remain unchanged. The desktop app can consume the existing HTTP/JSON contract over its own UDS transport; no desktop-repository implementation is included.
