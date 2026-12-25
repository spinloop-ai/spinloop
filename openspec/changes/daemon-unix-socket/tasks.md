# Tasks

## 1. Daemon UDS listener and security

- [x] 1.1 Add the daemon-only `--api-socket [<path>]` alternative listener, default-path resolution, and flag-conflict/empty-value validation; verify with command tests for the bare-flag default, config-directory overrides, explicit paths, conflicts, empty values, preserved TCP defaults, and a real UDS request to an existing control route.
- [x] 1.2 Enforce owner-only socket and parent-directory permissions with optional bearer authentication; verify with daemon tests for private tokenless access, unsafe tokenless refusal, and configured-token `401` responses.
- [x] 1.3 Mark UDS connections for alias transport and request logging; verify with tests for alias preflight, spoofed peer names, a fixed `unix` log label, and credential/payload redaction.
- [x] 1.4 Implement listener cleanup, stale-path refusal, listener-error propagation, shutdown ordering, and state-directory singleton enforcement; verify with lifecycle tests for signals and default-path cleanup, pre-existing files and symlinks, listener failure, and a second daemon.
- [x] 1.5 Update `docs/openapi.yaml`, `docs/http-api.md`, and daemon command documentation for UDS, default and explicit socket paths, permissions, alias/proxy rules, and the desktop transport contract; verify with OpenAPI drift tests and a documented socket invocation.

## 2. Shared UDS client transport

- [x] 2.1 Add a reusable Unix-socket HTTP transport using a logical HTTP URL, no environment proxy, and the existing timeout, redirect, and response bounds; verify with tests against a real UDS listener.
- [x] 2.2 Add client-side owner-only checks for tokenless UDS and explicit bearer handling; verify with tests for unsafe tokenless refusal, explicit token headers, and no implicit ambient token use.

## 3. Model CLI socket configuration

- [x] 3.1 Add `--daemon` and `SPINLOOP_DAEMON_URL` UDS endpoint forms with flag-over-environment precedence, hidden legacy `--daemon-socket`/`SPINLOOP_DAEMON_SOCKET` compatibility, and URL/socket conflicts; verify with model CLI tests for precedence, conflicts, and unchanged HTTP behaviour.
- [x] 3.2 Wire model operations through the UDS transport for both `unix://` and `unix:` endpoints and update `docs/commands/model.md` and `docs/env-vars.md`; verify with model command tests and documented socket invocations.

## 4. Fleet socket configuration and client support

- [x] 4.1 Add fleet `apiSocket` parsing, validation, relative-path resolution, and per-node UDS client selection; verify with fleet config and client tests for empty values, missing hosts, no TCP fallback, error classification, authentication, and unchanged inference URLs.
- [x] 4.2 Update fleet documentation and a runnable example for `apiSocket`; verify with the documented fleet example or an integration test.

## 5. Integration and release checks

- [x] 5.1 Run a real UDS daemon with model and fleet clients and verify existing routes, private tokenless access, configured bearer authentication, and failure behaviour; verify with integration tests.
- [x] 5.2 Run `gofmt`, `go vet ./...`, `go test ./... -cover`, and `go build -o spinloop ./cmd/spinloop`; verify all commands pass with total coverage of at least 80%.
- [x] 5.3 Run `openspec validate daemon-unix-socket --type change --strict` and documentation consistency checks; verify validation passes and documentation links and commands are current.

## 6. Alias list status reporting

- [x] 6.1 Return every alias with `status: "ok"` for resolved entries and `status: "missing"` for failed resolutions, preserving sorted order and sanitised metadata; verify mixed-list, registry-failure, authentication, and single-alias behaviour.
- [x] 6.2 Update OpenAPI and user documentation for the status field and missing-entry shape; verify OpenAPI drift tests and the strict documentation build.
- [x] 6.3 Synchronise the delta specs with the implemented behaviour and validate the change before archive.

## Workflow follow-up

- Archive the change after review and verification, syncing the delta specs into `openspec/specs/`.
- Create the draft PR and check CI after local tests pass.
