# Tasks

## 1. Daemon UDS listener and security

- [ ] 1.1 Add the daemon-only `--api-socket [<path>]` alternative listener, default-path resolution, and flag-conflict/empty-value validation; verify with command tests for the bare-flag default, config-directory overrides, explicit paths, conflicts, empty values, preserved TCP defaults, and a real UDS request to an existing control route.
- [ ] 1.2 Enforce owner-only socket and parent-directory permissions with optional bearer authentication; verify with daemon tests for private tokenless access, unsafe tokenless refusal, and configured-token `401` responses.
- [ ] 1.3 Mark UDS connections for alias transport and request logging; verify with tests for alias preflight, spoofed peer names, a fixed `unix` log label, and credential/payload redaction.
- [ ] 1.4 Implement listener cleanup, stale-path refusal, listener-error propagation, shutdown ordering, and state-directory singleton enforcement; verify with lifecycle tests for signals and default-path cleanup, pre-existing files and symlinks, listener failure, and a second daemon.
- [ ] 1.5 Update `docs/openapi.yaml`, `docs/http-api.md`, and daemon command documentation for UDS, default and explicit socket paths, permissions, alias/proxy rules, and the desktop transport contract; verify with OpenAPI drift tests and a documented socket invocation.

## 2. Shared UDS client transport

- [ ] 2.1 Add a reusable Unix-socket HTTP transport using a logical HTTP URL, no environment proxy, and the existing timeout, redirect, and response bounds; verify with tests against a real UDS listener.
- [ ] 2.2 Add client-side owner-only checks for tokenless UDS and explicit bearer handling; verify with tests for unsafe tokenless refusal, explicit token headers, and no implicit ambient token use.

## 3. Model CLI socket configuration

- [ ] 3.1 Add `--daemon-socket` and `SPINLOOP_DAEMON_SOCKET` to model commands with flag-over-environment precedence and URL/socket conflicts; verify with model CLI tests for precedence, conflicts, and unchanged URL behaviour.
- [ ] 3.2 Wire model operations through the UDS transport and update `docs/commands/model.md` and `docs/env-vars.md`; verify with model command tests and the documented socket invocation.

## 4. Fleet socket configuration and client support

- [ ] 4.1 Add fleet `apiSocket` parsing, validation, relative-path resolution, and per-node UDS client selection; verify with fleet config and client tests for empty values, missing hosts, no TCP fallback, error classification, authentication, and unchanged inference URLs.
- [ ] 4.2 Update fleet documentation and a runnable example for `apiSocket`; verify with the documented fleet example or an integration test.

## 5. Integration and release checks

- [ ] 5.1 Run a real UDS daemon with model and fleet clients and verify existing routes, private tokenless access, configured bearer authentication, and failure behaviour; verify with integration tests.
- [ ] 5.2 Run `gofmt`, `go vet ./...`, `go test ./... -cover`, and `go build -o spinloop ./cmd/spinloop`; verify all commands pass with total coverage of at least 80%.
- [ ] 5.3 Run `openspec validate daemon-unix-socket --type change --strict` and documentation consistency checks; verify validation passes and documentation links and commands are current.

## Workflow follow-up

- Archive the change after review and verification, syncing the delta specs into `openspec/specs/`.
- Create the draft PR and check CI after local tests pass.
