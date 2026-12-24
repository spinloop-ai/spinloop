# Design

## Context

The repository has a foreground `serve` path, fleet-first `up`, and an instance-scoped daemon API with explicit start and stop contracts. The alpha `serve --api` mode is being removed rather than preserved: control-API ownership belongs to `spinloop daemon`. The existing `daemon.StartRequest` and `daemon.StopRequest` types remain the wire contract.

## Goals / Non-Goals

**Goals:**

- Give operators a detailed `spinloop model` command group for explicit daemon start and stop.
- Keep top-level `serve` and `up` as the simpler Spinloop-aware convenience commands.
- Reuse the existing runner dialect and deployment derivation without reading a Spinloop or introducing a second file grammar.
- Preserve explicit instance targeting, credential safety, and bounded daemon transport behaviour.

**Non-Goals:**

- Foreground execution through `model serve` or direct foreground stopping through `model stop`.
- Any compatibility alias, fallback, or special error for the removed `serve --api` flags.
- Changes to the existing daemon alias routes or a second broad `daemon-client` architecture.

## Decisions

### Separate executors and alpha API removal

`model serve` is a daemon client operation: it translates explicit deployment flags into the existing `StartRequest` and calls `POST /v1/start`. Top-level `serve` remains a foreground-only engine launcher; `up` retains fleet-first dispatch and falls back to that same foreground path. The alpha `-a`/`--api` and API-only `--api-addr` flags are removed from `serve`, along with foreground API instance registration and serving. They are simply unknown flags when used; there is no compatibility path or special error.

### Explicit deployment adapter

`model serve` accepts these explicit inputs:

- `--runner`: the local runner name; required.
- `--model`: the model reference; required where the selected runner needs one, following the existing runner rules.
- `--context`: an optional human-friendly context size.
- `--parallel`: an optional positive request-slot count.
- `--served-name`: an optional served-model name.
- `--base-url`: an optional engine bind URL, translated into the selected runner's existing host/port arguments.
- `--param`: a repeatable `key=value` or bare `key` runner parameter, rendered with the selected runner's existing dialect. Typed options take precedence over parameters.
- `--engine-key-env`: an optional environment-variable name supplying the per-start engine key. The key is read only into memory and sent in `StartRequest.EngineAPIKey`; no literal key flag or stored-key fallback exists.

The adapter reuses the existing runner metadata, dialect, context/parallel parsing, and bind-argument derivation with an in-memory input. It does not read a Spinloop, alias registry, Spinloop environment file, preset, fleet file, or stored deployment. Parameter values are not environment-expanded. Every context value accepted by this command is explicit wire input; the adapter does not rely on preset-origin `ContextFromPreset` metadata, which is not part of the HTTP request. Missing or invalid required values fail before any request or instance allocation.

### Daemon URL, authentication, and transport

Both model commands resolve the daemon URL from `--daemon`, then `SPINLOOP_DAEMON_URL`, then `http://127.0.0.1:4242`, derived from the daemon's loopback address and default port. The resolved URL must be an absolute HTTP(S) URL without userinfo, query, fragment, or credential references. Non-loopback model calls require HTTPS and an explicitly selected bearer token; loopback HTTP may be tokenless.

Daemon authentication is selected explicitly with mutually exclusive `--api-token-file` or `--token-env` flags. Ambient `SPINLOOP_API_TOKEN` is not an implicit client fallback. The token is used only in the Authorization header and is never written to disk, URLs, logs, output, or error messages.

Use a narrow model client or raw request methods rather than `fleet.daemonNode.StartWith`, which adds discovery and no-displacement policy that direct explicit starts do not have. Reuse fleet client code only where its behaviour matches: validate and join the base URL safely, disable redirects, allow enough time for the daemon's stop grace period, detect oversized responses, and preserve the raw daemon JSON for stdout. Do not revive the broader paused `daemon-client` design. The CLI persists no resolved environment, deployment snapshot, token, or engine key; existing daemon-side per-instance key handling is unchanged.

### Status and alias listing

`model status` is read-only. Without `--instance-id` it calls `GET /v1/engines`; with an explicit ID it calls `GET /v1/engines/{instanceId}` and requires the response to identify that instance. `model ls` is also read-only and calls the new daemon `GET /v1/aliases` route rather than reading the client's registry.

The alias-list route returns `{"aliases":[...]}` in deterministic alias-name order. Each entry uses the existing allow-listed metadata: `alias`, `sourceKind`, `provider`, `model`, and optional `servedName` and `contextSize`. It contains no credentials, source contents, serve arguments, or credential-bearing URLs. If any registered alias cannot be resolved, the route returns a sanitised error and no partial list. The route uses the same loopback/remote transport and bearer-authentication rules as the other alias routes.

### Explicit stop and confirmation

`model stop` requires exactly one of `--instance-id` or `--all` before any request and maps the choice to `daemon.StopRequest`. It never defaults to stop-all and never directly stops a foreground process. Stopping is a destructive action: the command asks for confirmation on stderr and defaults to declining. `--yes` skips the prompt for unattended use; a declined or abandoned prompt sends no request.

### Output and lifecycle

Successful model commands write only the raw daemon JSON result to stdout; progress, prompts, and diagnostics go to stderr. Long operations report their current situation on stderr, and redirected output remains plain. If a request times out or is cancelled after it may have reached the daemon, the error says the outcome is uncertain. Errors are lowercase, actionable, and sanitised. Top-level `serve` and `up` otherwise retain their existing foreground and fleet behaviour, with regression tests covering that boundary.

## Risks / Trade-offs

- **Flag mapping drift** → Keep the explicit option-to-`StartRequest` mapping in one adapter and cover required, invalid, passthrough, and runner-dialect cases with request-shape tests.
- **Credential disclosure** → Use explicit process or file credentials only, reject credential-bearing URLs, refuse redirects, and test that tokens and engine keys never appear in output, URLs, logs, or persisted state.
- **A second client implementation** → Reuse existing daemon/fleet transport code where possible and keep any new handling narrowly scoped to explicit start and stop.
- **Wrapper drift** → Keep the existing foreground and fleet dispatch tests and add regression coverage for the alpha API removal.

## Migration Plan

This is an additive model CLI and daemon alias-list change plus removal of the alpha `serve --api` mode. There is no compatibility path for the removed flags and no stored configuration or credential migration. Users who need the control API run `spinloop daemon`. Rollback removes the model command group and alias-list route; no stored configuration or credential migration is needed.
