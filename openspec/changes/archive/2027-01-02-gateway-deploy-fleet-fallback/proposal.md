# Proposal

## Why

`spinloop gateway deploy` is the outlier in fleet-file discovery: unlike the foreground gateway, status and logs, it rejects an omitted `--fleet` instead of using the working directory's `fleet.yaml`. It also resolves its caller token without reading the working directory's `.env`, so a project that keeps the gateway token there cannot deploy without exporting it first.

## What Changes

- Make every gateway command that accepts `--fleet` use one resolution chain: an explicit `--fleet`/`-f`, then `SPINLOOP_FLEET`, then `./fleet.yaml` in the working directory. In particular, `gateway deploy` will use the discovered file and report its path when it is missing.
- Let `gateway deploy` resolve its caller token from `--api-token`, exported `SPINLOOP_GATEWAY_API_TOKEN`, exported `OPENAI_API_KEY`, and then the working directory's `.env` values for `SPINLOOP_GATEWAY_API_TOKEN` and `OPENAI_API_KEY`. Explicit flags and exported variables keep precedence; the token is still used only to configure the deployed function and is never written to the ZIP, plan, logs or stack outputs.
- Keep the Lambda-hosted gateway's separate `SPINLOOP_FLEET_PATH` and baked-file resolution unchanged.
- Update the gateway documentation and tests to describe and verify the shared behaviour.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `lambda-gateway-hosting`: deploy fleet-file discovery and deploy-time caller-token sources change; the existing requirement that deploy fail without either `--fleet` or `SPINLOOP_FLEET` is replaced by the shared working-directory fallback.

## Impact

Affected code is in `cmd/spinloop` (`gateway.go`, `gateway_hosting.go`, `gateway_logs.go`, and the shared fleet-file resolution in `fleet.go`), with tests in the corresponding command test files and documentation in `docs/commands/gateway.md` and `docs/env-vars.md`. No new dependencies or runtime APIs are introduced. The Lambda runtime's fleet-path chain remains isolated from the CLI's working-directory discovery.
