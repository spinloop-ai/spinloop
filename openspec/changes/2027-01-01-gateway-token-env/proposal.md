# Proposal

## Why

`SPINLOOP_API_TOKEN` currently names both the daemon control API token and the
fleet gateway's caller token. Those are different credentials, and the hosted
factory supervisor adds a third name, `SPINLOOP_FACTORY_GATEWAY_TOKEN`, for the
same gateway credential. A project therefore has to know which surface a
variable belongs to before it can set it correctly.

## What Changes

- Introduce `SPINLOOP_GATEWAY_API_TOKEN` as the gateway's own environment
  variable. `SPINLOOP_API_TOKEN` remains the daemon control API token and is
  not a gateway-token source.
- When `SPINLOOP_GATEWAY_API_TOKEN` is not set, the gateway falls back to
  `OPENAI_API_KEY`.
- Replace `SPINLOOP_FACTORY_GATEWAY_TOKEN` with `SPINLOOP_GATEWAY_API_TOKEN` in
  the hosted factory supervisor and in the runtime secret it stages.
- Keep the foreground gateway's `.env` support: explicit flags/files first,
  exported values next, then the `.env` beside the fleet file. On the deployed
  stack status path, the fleet gateway section's `tokenEnv` is also considered
  between the gateway-specific variable and the fallback.
- `gateway deploy` remains environment-only for its token source, but now uses
  `SPINLOOP_GATEWAY_API_TOKEN` with the `OPENAI_API_KEY` fallback and sets that
  new variable on the function.

## Capabilities

### New Capabilities

_None._

### Modified Capabilities

- `fleet-gateway`: caller authentication and token sources.
- `lambda-gateway-hosting`: deploy-time function environment and deployed-stack
  status token resolution.
- `factory-lambda-hosting`: the hosted supervisor's gateway credential name and
  fallback.

## Impact

- `internal/fleet/config.go` — shared gateway token variable names.
- `internal/gateway/gateway.go` and `cmd/spinloop/gateway.go` — foreground token
  resolution and refusal message.
- `cmd/spinloop/gateway_hosting.go` — deploy and status token resolution.
- `cmd/spinloop/factory_hosting.go` and `internal/factory/supervisor_fargate.go`
  — hosted supervisor secret key, lookup, fallback, and harness filtering.
- `remote/lib/config.ts`, `remote/lib/gateway-stack.ts`, and their tests/docs —
  the function environment and CDK fallback.
- Gateway, fleet-env, factory, example, and documentation tests and pages.
