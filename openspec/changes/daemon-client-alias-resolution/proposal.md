# Proposal

## Why

The macOS app needs to resolve a registered Spinloop alias and authenticate to a daemon without keeping a second parser, environment-precedence implementation, or token-export command. The existing CLI can derive a deploy config, but it has no safe machine-readable client boundary: exporting one would disclose deploy fields and credentials, and returning a daemon token would bypass the CLI's ownership of secret handling.

## What Changes

- Add `spinloop daemon-client` with `start`, `list`, `metrics`, and `stop` operations. Successful stdout is JSON containing only the daemon's response; failures use sanitised, actionable diagnostics and never echo credentials or environment values.
- Resolve Spinloop aliases through the CLI's existing registry and `SPINLOOP_CONFIG_DIR`, layer process environment, the adjacent `.env`, and Spinloop `ENV` instructions with the established precedence, and restore the explicit config directory after layering.
- Derive a start request from one Spinloop/preset snapshot, including runner-specific dialects and credential canonicalisation. Perform deployment-independent credential and URL checks before source, preset, or network use where those values are available, and fail closed with no network request for unsupported credentials, malformed URLs, or credential-bearing URL components. Remote PRESET URLs must be literal and request-bound PARAM/preset environment references are refused. URL-valued inline parameters are checked before preset fetch, and retained or derived ServeArgs use the same validation for scheme-relative, bare, and encoded forms without rejecting ordinary non-URL values.
- Resolve `SPINLOOP_API_TOKEN` internally for the daemon's `Authorization` header only. Never put it in deploy fields, URLs, arguments, output, logs, or files. Reads require an explicitly selected credential rather than ambient fallback. Extract any engine key separately, scrub credential flags from serve arguments, recursively contain it across deploy fields and derived argv, and return only the daemon's status response after `/v1/start`.
- Use the instance-scoped daemon contract for `list` (`GET /v1/engines`), `metrics` (an explicit instance ID), and `stop` (an explicit instance ID). Never infer an alias or instance from prior status, never default stop to `all:true`, never call the singular stop fallback, and never follow redirects; the Swift UI retains stop confirmation.
- Add focused Go tests for the credential matrix, preflight zero-I/O behaviour, snapshot consistency, runner dialects, sanitisation, authentication/target safety, redirect and legacy-stop prevention, disk/response leakage, escaped JSON, and JSON decoding.

## Capabilities

### New Capabilities

- `daemon-client`: the CLI-owned alias, credential, authentication, and instance-scoped daemon-client boundary and its JSON contract.

### Modified Capabilities

- `alias-registry`: the client must honour an explicit config directory and an explicitly selected authentication alias without changing the existing path-versus-alias rules.
- `engine-credentials`: the client must extract and scrub engine credentials without disclosing them, while retaining the daemon's key-file-only engine gating.
- `inference-runners`: deployment derivation must read context from each runner's own flag (`max-model-len` for vLLM and `context-window` for MTPLX).
- `cli-ux`: machine-readable daemon-client stdout must remain pure JSON and failures must not leak secret-bearing diagnostics.

## Impact

Adds a narrow Cobra command and client/resolution implementation under `cmd/spinloop` and a small internal client package, with tests and documentation. It does not change the daemon supervisor, the separate multi-engine implementation, cloud deployment, the desktop repository, or the existing alias file format. The client targets the instance-scoped API contract and deliberately has no legacy stop-all fallback.
