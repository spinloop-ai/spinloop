# Tasks

## 1. Shared resolution and derivation

- [x] 1.1 Add a shared resolver package composing the existing config, Spinloop, source/preset, and inference packages; verify unit tests cover daemon-local alias lookup, environment precedence, relative and absolute presets, and single-snapshot derivation
- [x] 1.2 Reuse the shared derivation for CLI and daemon paths without adding another Spinloop grammar; verify representative runner tests produce the same deployment and serve arguments
- [x] 1.3 Add outbound URL, credential-reference, redirect, timeout, and response-size preflight checks; verify canary-secret tests prove invalid references make zero network requests and leak no secrets

## 2. Daemon alias API and instance integration

- [x] 2.1 Add alias metadata and alias start routes with alias/request validation, authentication, and allow-listed response schemas; verify route tests cover unknown aliases, malformed requests, and zero allocation on failure
- [x] 2.2 Integrate alias start with the existing instance manager and per-instance credential files; verify the returned instanceId, coexistence with another instance, owner-only key files, and absence of stored-config or stored-key fallback
- [x] 2.3 Update `docs/openapi.yaml` and `docs/http-api.md` for alias metadata/start routes, authentication, and the TLS-termination requirement for remote access; verify OpenAPI contract tests detect route and schema drift and the documented examples run

## 3. Security and lifecycle verification

- [x] 3.1 Add metadata, error, log, URL, and response redaction tests for daemon-local and remote credentials; verify canary secrets are absent from responses and logs and preflight failures make no network requests
- [x] 3.2 Verify foreground `serve`, fleet-dispatching `up`, and explicit instance stop behaviour remain unchanged; run the targeted lifecycle and command tests
- [x] 3.3 Run `gofmt`, `go test ./... -cover`, `go vet ./...`, strict OpenSpec validation, and the cloud-identifier check; verify all pass and total coverage remains at least 80%

- [x] 3.4 Make resolver environment handling concurrency-safe, recognise all valid preset model forms, preserve explicit-vs-preset context scaling, bound local reads, and sanitise shared resolver diagnostics; verify focused race, parity, and canary tests
- [x] 3.5 Fix daemon start/stop synchronisation, fresh instance-scoped state, owner-only key permissions, credential-safe argv logging, and gated metrics scraping; verify deterministic lifecycle and permission tests
- [x] 3.6 Enforce the documented alias-route remote TLS policy while preserving non-alias fleet/gateway behaviour, sanitise request logs, reject oversized/trailing API bodies, align empty stop-all, runner schemas, and colon-containing alias names, and correct daemon documentation; verify API contract and redaction tests
- [x] 3.7 Reconcile remote stats-relay and daemon-wrapper tests and rerun the complete Go and remote TypeScript verification without resource exhaustion
- [x] 3.8 Redact credential-bearing model and served-name values from alias, status, and metrics responses; verify canary tests for alias-derived and explicit-start values

## 4. Delivery

- [x] 4.1 Create a feature branch and conventional commits containing only this change's files; verify the diff preserves the existing `daemon-multi-engine` work and opens a draft PR with before/after API evidence and passing CI checks

## Workflow follow-up

- Archive `daemon-alias-resolution` after review and verification, before merging.
- Reconcile the instance API and alias API without editing the `daemon-multi-engine` artifacts.
- Handle the desktop app's daemon-API integration as a separate follow-up change; its shared client must preflight every daemon operation and every redirect target before token resolution or transport, rejecting non-loopback plain HTTP without following it and showing an actionable HTTPS warning. Optional daemon TLS is tracked in [spinloop#368](https://github.com/spinloop-ai/spinloop/issues/368).
