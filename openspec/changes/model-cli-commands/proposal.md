# Proposal

## Why

The CLI has foreground `serve` and fleet-aware `up`, but no detailed command family for explicit daemon model operations. A `model` family gives operators a consistent place for low-level daemon start and stop while preserving the simpler Spinloop-based UX of the existing commands.

## What Changes

- Add `spinloop model serve [--daemon URL] [deployment params]`. It is daemon-only, accepts an explicit deployment rather than a Spinloop or alias, and uses the existing explicit-start daemon API.
- Add `spinloop model stop [--daemon URL] (--instance-id ID | --all)`. It requires one explicit stop target and never invents a foreground stop mechanism or an implicit stop-all.
- For both model commands, `--daemon` overrides `SPINLOOP_DAEMON_URL`, which overrides the default `http://127.0.0.1:4242`.
- Reuse the existing `StartRequest`, `StopRequest`, instance manager, authentication, and transport behaviour. Do not add daemon routes or a stored-config/stored-key fallback.
- Keep top-level `spinloop serve` as the foreground executor and `spinloop up` as the fleet-first dispatcher with a `serve` fallback. Share alias/source/environment/preset resolution and deployment derivation where practical, but do not share process ownership or create a dual-mode `model serve` executor.
- Existing daemon-local alias metadata/start routes remain unchanged.

## Capabilities

### New Capabilities

- `model-cli`: the detailed daemon-only `model serve` and `model stop` command family, including explicit parameter/target validation, daemon request/response handling, and CLI output and completion conventions.

### Modified Capabilities

- None. The existing `daemon-api`, `daemon-alias-resolution`, `serve-daemon`, `up-command`, and `cli-ux` requirements remain authoritative and unchanged; this change reuses them rather than duplicating their behaviour.

## Impact

- `cmd/spinloop` gains the `model` command group, its tests, documentation, and completion coverage.
- A small daemon client or transport seam is needed for explicit start and stop; it must not persist credentials or introduce another deployment grammar.
- Existing resolver, daemon, fleet, and foreground behaviour remains in place.
