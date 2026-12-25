# Proposal

## Why

`spinloop logs`, `status`, and `metrics` can read a daemon only through a fleet entry, while the explicit model commands already know how to address a daemon directly. Operators therefore need a fleet file or a second client path just to inspect one daemon, and the direct path must preserve multi-engine instance selection and each command's existing output and follow behaviour rather than inventing separate readers.

## What Changes

- Add `--daemon <endpoint>` to top-level `spinloop logs`, `spinloop status`, and `spinloop metrics`, accepting HTTP(S) URLs and the existing `unix:` socket forms, plus the legacy explicit `--daemon-socket` flag. An explicitly supplied endpoint selects that daemon control API directly instead of resolving a fleet file, node name, or cloud target; UDS requests never fall back to TCP.
- Reuse the existing daemon URL validation and explicit bearer-token handling, including `--api-token-file` and `--token-env`, for the direct target. Ambient `SPINLOOP_DAEMON_URL` alone does not change the existing fleet-target behaviour; the explicit flag is the direct-target selector.
- Route direct reads through the existing fleet node/client calls and renderers. `--instance-id` selects the instance-scoped status, metrics, or log endpoint; without it, the existing sole-instance discovery and ambiguity response apply. Log following retains its cursor behaviour, and `metrics --watch` retains its watch behaviour.
- Keep command-specific options consistent with daemon fleet nodes. Cloud-only `--source`, `--since`, `--instance`, and `metrics --cost` narrowing does not apply to a daemon target.
- Reject incompatible explicit node/fleet selectors rather than silently choosing between targets. Do not change the daemon HTTP API, cloud log-store behaviour, or gateway log behaviour.
- Preserve the existing output contracts: `model status` remains raw JSON, while top-level `status` remains its table. This change does not introduce exact output parity or a new status output format.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `fleet-client`: define direct daemon targeting for top-level `logs`, `status`, and `metrics`, including credential and target-selection rules and reuse of instance-aware reads, following, watching, and rendering.

## Impact

Affected code is the top-level logs, status, and metrics commands, the shared daemon client configuration, and the fleet daemon-node construction needed to feed a directly addressed URL into the existing observation pipelines. Tests will cover direct reads, explicit instance selection, authentication and endpoint validation, UDS transport without TCP fallback, follow cursors, metrics watching, incompatible targets, output-contract preservation, and existing fleet/cloud behaviour. No daemon API or cloud dependency changes are required.
