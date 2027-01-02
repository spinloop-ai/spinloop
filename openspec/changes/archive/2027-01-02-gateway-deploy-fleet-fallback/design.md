# Design

## Context

The CLI's `resolvedFleetFile` returns the explicit flag/environment value or an empty string. Several non-gateway callers use that empty value to distinguish a stated fleet from a discovered working-directory fleet, and the Lambda entrypoint deliberately uses the raw flag instead of the CLI environment. The gateway deploy currently rejects the empty value before calling the fleet loader, while its token resolver calls the gateway token helper with no `.env` directory.

## Goals / Non-Goals

**Goals:**
- Give gateway commands one working-directory fallback without changing fleet-target or launch routing semantics.
- Reuse the existing token parser and precedence for deploy, adding only the working directory as the `.env` location.
- Preserve the Lambda runtime's separate fleet-path chain and the existing secret-handling guarantees.

**Non-Goals:**
- Do not change `--node` targeting, launch routing, or the Lambda runtime's `SPINLOOP_FLEET_PATH` behaviour.
- Do not read node or engine credentials from the deploy's working-directory `.env`, and do not stage `.env` files in the function ZIP.
- Do not change the fleet file format or cloud deployment APIs.

## Decisions

### Gateway fleet-file resolution

Add a gateway-specific helper that applies `fleet.DefaultFile` when the existing explicit-or-empty `resolvedFleetFile` result is empty. Use it in the foreground gateway, `gateway deploy`, `gateway status`, and `gateway logs`. This keeps the existing helper's empty value available to `resolveFleetTarget` and launch code, which need to distinguish discovery from an explicit path.

Changing `resolvedFleetFile` itself to return `fleet.yaml` was considered and rejected: it would make a discovered file look explicitly stated to `--node` and launch routing. The Lambda branch will continue passing its raw flag to `runGatewayLambda`, so `SPINLOOP_FLEET_PATH` and `/var/task/config/fleet.yaml` remain unchanged.

### Deploy token resolution

Reuse `gatewayToken`/`apiTokenFrom` with the working directory (`.`) as the `.env` directory instead of adding another dotenv parser. The resulting order is explicit `--api-token`, exported `SPINLOOP_GATEWAY_API_TOKEN`, exported `OPENAI_API_KEY`, `.env` `SPINLOOP_GATEWAY_API_TOKEN`, then `.env` `OPENAI_API_KEY`. The resolved value continues through the existing deploy path to the function environment; the existing ZIP staging and output paths remain the only places the token is used or exposed.

The deploy will resolve the fleet path before loading it, so an omitted flag/environment uses the same `fleet.yaml` path as the other gateway commands and a missing file fails before the plan or build. No separate fleet-adjacent token lookup will be added.

### Verification

Add command-level tests with temporary working directories for the default fleet path, flag/environment precedence, missing-file errors, both `.env` token variables, exported-variable precedence, and the unchanged Lambda path. Run the Go suite and coverage checks after implementation.

## Risks / Trade-offs

- [A working-directory `.env` may be beside a differently named fleet file] → Document that deploy intentionally reads only the two caller-token variables from the current directory; keep node and engine credential lookup unchanged and test that `.env` is not staged.
- [A shared helper could accidentally change fleet-target or Lambda behaviour] → Keep the explicit-or-empty helper intact, use a gateway-specific wrapper, and retain regression tests for `--node`, launch routing and Lambda resolution.
- [Existing tests assert the old required-flag failure] → Update those tests to the new default-file contract and retain a missing-default-file failure case.

## Migration Plan

No data or configuration migration is needed. Explicit `--fleet` and `SPINLOOP_FLEET` invocations keep their existing precedence. Users who previously relied on deploy failing when neither was set will instead use `./fleet.yaml` or receive the missing-file error; rolling back the code and spec delta restores the previous behaviour.
