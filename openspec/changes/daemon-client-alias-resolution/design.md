# Design

## Context

`cmd/spinloop` already owns alias lookup, environment layering, Spinloop/preset parsing, and deploy-config derivation. `internal/fleet.Client` can call the singular daemon API, but its errors can include daemon response bodies and it has no instance-scoped operations. The separate daemon work defines `GET /v1/engines`, instance metrics, and explicit instance stop requests; this branch must not edit that work or the daemon itself.

## Goals / Non-Goals

**Goals:**
- Keep alias, environment, credential, and daemon-token resolution in the CLI.
- Make successful daemon-client output a strict, decodable daemon-response DTO rather than a raw proxy.
- Make every failure safe to print and every mutating target explicit.

**Non-Goals:**
- No daemon supervisor or multi-engine API implementation in this change.
- No token-export, deploy-config-export, secret snapshot, desktop adapter, or stop confirmation in the CLI.
- No legacy fallback that stops every engine or guesses an instance from status.

## Decisions

### 1. A separate internal transport, not the fleet client

Add `internal/daemonclient` with a small HTTP client and DTOs for status, engine-list, metrics, and stop responses. It sends `Authorization: Bearer <token>` only when a token was explicitly resolved, bounds response bodies, decodes into known fields (including the instance ID used by the instance API), and re-encodes those DTOs. Unknown response fields are discarded rather than forwarded, which prevents a daemon or intermediary from smuggling credentials into CLI stdout. Transport and daemon errors become operation/status-specific sanitised errors; response bodies are never included. Redirect following is disabled even for a caller-supplied HTTP client, and source/preset fetches used by the boundary also refuse redirects.

The command uses `POST /v1/start` with a `daemon.StartRequest`, `GET /v1/engines`, `GET /v1/engines/{id}/metrics`, and `POST /v1/stop` with `{"instanceId":"..."}`. It does not offer `all:true` or a legacy stop-all path. Stop first requires a valid instance envelope containing the requested target, then requires a non-empty single-instance response with that exact ID. A daemon that does not implement the instance contract receives a generic unsupported-operation error rather than a fallback that could stop the wrong engine. Request and response credential checks decode JSON and recursively compare keys and values, including escaped and URL-encoded forms.

### 2. Resolve and derive in one scoped snapshot

The Cobra layer resolves the source alias without calling the narration-producing general path. It validates caller-supplied daemon and source URLs before any source fetch, then reads the Spinloop once. A scoped environment helper applies the adjacent `.env` and `ENV` layers with the existing `ENV > process > .env` precedence, restores touched variables afterwards, and reasserts an explicitly supplied `SPINLOOP_CONFIG_DIR` after layering. The preset is fetched at most once and parsed from the bytes already held in the snapshot; no dry-run derivation is performed first. Remote PRESET URLs must be literal; an environment reference that expands to a remote URL is rejected before the preset fetch. Request-bound Spinloop PARAM and preset text may not contain environment references, preventing custom-named secrets from being expanded unchecked. Safe expansion remains possible only for a local preset path. URL-valued inline parameters and URL-capable `MODEL`/`BASEURL`/`PRESET` fields are validated before the preset fetch; parsed preset values and retained or derived `ServeArgs` use the same key-aware validator for absolute, scheme-relative, bare, and encoded forms, with a second retained-argument check at transport. Ordinary non-URL values are excluded from URL rejection.

The existing deploy derivation is refactored to return optional credential metadata alongside the deploy config. It uses the selected engine's dialect for context/model/parallel lookup and final model fallback and flag rendering. vLLM reads `max-model-len`/`hf-repo`, MTPLX reads `context-window`/`model`, and MTPLX's `m` is not treated as a model. Runner-owned context flags are removed from passthrough args before the daemon recomputes them. Every credential form, including `api-key-file` in any layer regardless of runner, is checked before transport. Literal `api-key` values are returned only as engine-credential metadata; unsupported file references are rejected rather than forwarded or guessed. The daemon token and engine key are recursively checked against the complete deploy config and derived argv, with only `EngineAPIKey` allowed to carry the engine key.

### 3. Two credentials, two deliberate paths

The daemon bearer token is resolved separately from the engine key. For `start`, it can come from an explicit token file, an explicitly named token variable, an explicitly named authentication alias's layered environment, or the selected start alias's `SPINLOOP_API_TOKEN`. For `list`, `metrics`, and `stop`, only an explicit token file, token variable, or authentication alias is accepted; ambient `SPINLOOP_API_TOKEN` is never an implicit read fallback. An explicitly selected empty credential is refused. The token is placed only in the HTTP `Authorization` header and is never included in a DTO, deploy config, argument, log, or file. A missing non-loopback credential is an actionable error; tokenless loopback start is allowed only when no explicit credential source was selected.

The engine key comes from `--engine-key-env` or a literal canonical `api-key` in the preset/PARAM snapshot. The named environment variable uses the same process/`.env`/`ENV` precedence. The key is put only in `StartRequest.EngineAPIKey`; credential flags are removed from `ServeArgs`, and the complete deploy config and derived argv are checked for duplication before transport. The existing daemon key-file rule remains authoritative, so a runner without a key-file option fails before the request.

### 4. Explicit CLI surface and safe errors

Canonical flags are `--daemon-url`, `--auth-alias`, `--api-token-file`, `--token-env`, `--engine-key-env`, and `--instance-id`. `start` takes the Spinloop alias/path positionally or through `SPINLOOP_ALIAS`; the other operations never infer one. `--daemon-url` defaults to `http://127.0.0.1:4242`. Outbound source and daemon URLs must be absolute HTTP(S); validation rejects userinfo, query, fragment, malformed/non-HTTP URLs, environment references, and credential values in every component before I/O where the value is known. Retained URL-valued parameters use the shared key-aware validator rather than a literal `://` substring check. Instance IDs are restricted to one safe path segment, repeated flags are parse errors, and flag diagnostics are sanitised. All unexpected resolution, parsing, and transport errors are converted to generic sanitised messages at the command boundary, while validation errors retain only their safe corrective text.

## Risks / Trade-offs

- **[Risk] A remote Spinloop's contents cannot be inspected before its source fetch.** Caller-supplied and alias-target URLs are validated before any fetch; once source bytes are available, `BASEURL`/`PRESET` credential components are rejected before preset or daemon network I/O. Remote PRESET URLs may not use environment references, and request-bound PARAM/preset text may not contain them, so a custom-named secret cannot be expanded into a later request unchecked. A malicious remote source can therefore cause its own source fetch before its contents are known, but cannot cause a preset or daemon request with a credential-bearing URL. → Keep the source-fetch boundary explicit and test the zero-request cases that are knowable before I/O.
- **[Risk] The instance API is not present on `origin/main`'s singular daemon.** The client deliberately does not emulate it or stop-all. Stop first requires the instance envelope and target, so the singular route is not called when that contract is absent. → Return a sanitised unsupported-operation error until the daemon instance contract is deployed; start remains compatible with the existing `/v1/start` route.
- **[Risk] Environment layering temporarily touches process variables.** Existing parsers read `os.Getenv`. → Use a scoped helper that records and restores every touched key, including the explicit config directory, and never persists the resulting environment.
- **[Risk] Daemon error bodies may contain secrets.** → Never include response bodies in errors and decode successful responses into allow-listed DTOs before printing.
