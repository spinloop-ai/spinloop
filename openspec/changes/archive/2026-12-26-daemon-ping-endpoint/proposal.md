# Proposal

## Why

The desktop app needs a lightweight way to verify that a daemon is actually reachable before showing or enabling daemon-dependent controls. A configured address alone does not establish an active connection.

## What Changes

- Add `GET /v1/ping` to the daemon control API as a lightweight liveness response containing `status` and the daemon `version`, with no engine state changes or sensitive payload.
- Apply the daemon's existing authentication and transport policy to ping, including UDS operation, so a successful response represents an authorised active connection.
- Include the route and response schema in the published OpenAPI contract and route/contract tests.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `daemon-api`: adds the ping endpoint behaviour and its authentication, transport, and response requirements.

## Impact

Affects `internal/daemon` routing and handlers, daemon tests, `docs/openapi.yaml`, and OpenAPI drift checks. The desktop client will consume the endpoint in a separate change.
