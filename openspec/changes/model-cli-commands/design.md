# Design

## Context

The repository already has a foreground `serve` path, fleet-first `up`, an instance-scoped daemon API, and daemon-local alias resolution. The new command family is a CLI UX layer, not a new daemon API. The existing `daemon.StartRequest` and `daemon.StopRequest` types are the contract to reuse.

## Goals / Non-Goals

**Goals:**

- Give operators a detailed `spinloop model` command group for explicit daemon start and stop.
- Keep top-level `serve` and `up` as the simpler Spinloop-aware convenience commands.
- Reuse the existing resolver and deployment derivation without duplicating the Spinloop grammar.
- Preserve explicit instance targeting, credential safety, and existing daemon transport behaviour.

**Non-Goals:**

- Foreground execution through `model serve` or foreground stopping through `model stop`.
- Changes to the existing daemon alias routes.
- A second daemon client architecture or changes to the paused PR #365 implementation.

## Decisions

### Separate executors, shared derivation

`model serve` is a daemon client operation: it translates Spinloop-style deployment options into the existing explicit `StartRequest` and calls `POST /v1/start`. It does not read a Spinloop, registry alias, Spinloop environment file, preset, or fleet file; only the daemon URL environment variable is consulted for endpoint selection. Top-level `serve` remains the foreground executor and uses the existing resolution and deployment-derivation path; `up` retains fleet-first dispatch and falls back to that same foreground path. A dual-mode `model serve` was considered and rejected because it would blur process ownership and make stop semantics ambiguous.

The detailed option mapping is kept in one CLI adapter and tested against the daemon request types. Spinloop-style values such as provider, model, context, and passthrough parameters are translated into the existing deployment fields; no registry lookup is performed. The served name is an explicit deployment value.

### Daemon URL resolution

Both model commands resolve `--daemon` first, then `SPINLOOP_DAEMON_URL`, then `http://127.0.0.1:4242`, derived from `daemon.LoopbackAPIAddr` and `daemon.DefaultAPIPort`. An explicit flag wins over the environment variable, and the environment variable wins over the default. Invalid resolved URLs fail before transport. This keeps local use convenient without hiding a remote endpoint.

### Reuse the daemon contract and a narrow client seam

Use the existing `daemon.StartRequest` and `daemon.StopRequest` JSON contracts and instance routes. Reuse an existing daemon/fleet client where it fits; otherwise add a small internal client for these two operations rather than reviving the broader paused `daemon-client` design. The client must refuse redirects, bound response handling, and use the existing explicit process-environment or file-based authentication mechanisms. It must not persist tokens, engine keys, resolved environment values, or deployment snapshots.

`model stop` validates exactly one of `--instance-id` or `--all` before any request. It maps those values to `daemon.StopRequest`; it never defaults to stop-all and never attempts to stop a foreground process.

### Preserve existing command behaviour and output conventions

Top-level `serve` and `up` keep their current lifecycle and dispatch requirements. The new commands emit daemon results as machine-readable stdout and diagnostics on stderr, with help and completion following `cli-ux` and `shell-completion`. Existing daemon alias metadata/start routes remain available independently.

## Risks / Trade-offs

- **Flag mapping drift** → Keep the Spinloop-style option-to-`StartRequest` mapping in one adapter and cover required, invalid, and passthrough values with request-shape tests.
- **Credential disclosure** → Use explicit process or file credentials only, refuse redirects, and test that tokens and engine keys never appear in output, URLs, logs, or persisted state.
- **A second client implementation** → Reuse existing daemon/fleet transport code where possible and keep any new client narrowly scoped to explicit start and stop.
- **Wrapper drift** → Keep the existing `serve` and `up` specs unchanged and add regression tests showing foreground ownership and fleet-first dispatch remain intact.

## Migration Plan

This is an additive CLI change with no daemon API migration. Existing `serve`, `up`, explicit start/stop, and daemon-local alias routes continue to work unchanged. Rollback is to remove the `model` command group; no stored configuration or credential migration is needed.
