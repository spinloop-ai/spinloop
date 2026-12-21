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

Add `internal/daemonclient` with a small HTTP client and DTOs for status, engine-list, metrics, and stop responses. It sends `Authorization: Bearer <token>` only when a token was explicitly resolved, bounds response bodies, decodes into known fields (including the instance ID used by the instance API), and re-encodes those DTOs. Unknown response fields are discarded rather than forwarded, which prevents a daemon or intermediary from smuggling credentials into CLI stdout. Transport and daemon errors become operation/status-specific sanitised errors; response bodies are never included.

The command uses `POST /v1/start` with a `daemon.StartRequest`, `GET /v1/engines`, `GET /v1/engines/{id}/metrics`, and `POST /v1/stop` with `{"instanceId":"..."}`. It does not offer `all:true` or a legacy stop-all path. A daemon that does not implement the instance contract receives a generic unsupported-operation error rather than a fallback that could stop the wrong engine.

### 2. Resolve and derive in one scoped snapshot

The Cobra layer resolves the source alias without calling the narration-producing general path. It validates caller-supplied daemon and source URLs before any source fetch, then reads the Spinloop once. A scoped environment helper applies the adjacent `.env` and `ENV` layers with the existing `ENV > process > .env` precedence, restores touched variables afterwards, and reasserts an explicitly supplied `SPINLOOP_CONFIG_DIR` after layering. Scalar, PARAM, and preset values are resolved against that same layered environment. The preset is fetched at most once and parsed from the bytes already held in the snapshot; no dry-run derivation is performed first.

The existing deploy derivation is refactored to return optional credential metadata alongside the deploy config. It uses the selected engine's dialect for context/model/parallel lookup and flag rendering. vLLM reads `max-model-len`, MTPLX reads `context-window`, and runner-owned context flags are removed from passthrough args before the daemon recomputes them. Literal `api-key` values are returned only as engine-credential metadata; `api-key-file` and other unsupported credential forms are rejected by this boundary rather than being forwarded or guessed.

### 3. Two credentials, two deliberate paths

The daemon bearer token is resolved separately from the engine key. It can come from an explicit token file, an explicitly named token variable, an explicitly named authentication alias's layered environment, or the selected start alias's `SPINLOOP_API_TOKEN`. It is placed only in the HTTP `Authorization` header and is never included in a DTO, deploy config, argument, log, or file. A missing non-loopback credential is an actionable error; a loopback target may be tokenless.

The engine key comes from `--engine-key-env` or a literal canonical `api-key` in the preset/PARAM snapshot. The named environment variable uses the same process/`.env`/`ENV` precedence. The key is put only in `StartRequest.EngineAPIKey`; credential flags are removed from `ServeArgs`. The existing daemon key-file rule remains authoritative, so a runner without a key-file option fails before the request.

### 4. Explicit CLI surface and safe errors

Canonical flags are `--daemon-url`, `--auth-alias`, `--api-token-file`, `--token-env`, `--engine-key-env`, and `--instance-id`. `start` takes the Spinloop alias/path positionally or through `SPINLOOP_ALIAS`; the other operations never infer one. `--daemon-url` defaults to `http://127.0.0.1:4242`. URL validation rejects userinfo and malformed/non-HTTP URLs before I/O where the value is known. All unexpected resolution, parsing, and transport errors are converted to generic sanitised messages at the command boundary, while validation errors retain only their safe corrective text.

## Risks / Trade-offs

- **[Risk] A remote Spinloop's contents cannot be inspected before its source fetch.** Caller-supplied and alias-target URL userinfo is rejected before any fetch; once source bytes are available, `BASEURL`/`PRESET` userinfo is rejected before preset or daemon network I/O. A malicious remote source can therefore cause its own source fetch before its contents are known, but cannot cause a preset or daemon request with a credential-bearing URL. → Keep the source-fetch boundary explicit and test the zero-request cases that are knowable before I/O.
- **[Risk] The instance API is not present on `origin/main`'s singular daemon.** The client deliberately does not emulate it or stop-all. → Return a sanitised unsupported-operation error until the daemon instance contract is deployed; start remains compatible with the existing `/v1/start` route.
- **[Risk] Environment layering temporarily touches process variables.** Existing parsers read `os.Getenv`. → Use a scoped helper that records and restores every touched key, including the explicit config directory, and never persists the resulting environment.
- **[Risk] Daemon error bodies may contain secrets.** → Never include response bodies in errors and decode successful responses into allow-listed DTOs before printing.
