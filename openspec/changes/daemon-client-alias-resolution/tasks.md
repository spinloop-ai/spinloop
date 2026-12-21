# Tasks

## 1. Transport and JSON contract

- [x] 1.1 Add `internal/daemonclient` with bounded HTTP calls, Authorization-only bearer handling, instance-scoped routes, allow-listed response DTOs, and sanitised errors; verify transport tests for headers, decoding, error redaction, and unknown-field removal pass
- [x] 1.2 Add the `daemon-client` Cobra group and register `start`, `list`, `metrics`, and `stop`; verify command-tree/completion tests and JSON contract tests pass

## 2. Alias, environment, and snapshot resolution

- [x] 2.1 Implement explicit config-directory alias resolution and scoped process/`.env`/`ENV` layering with restoration and config-directory reassertion; verify precedence, explicit-directory, and no-leak tests pass
- [x] 2.2 Implement one-read Spinloop/preset snapshot derivation and runner-dialect credential/context handling; verify single-fetch, vLLM `max-model-len`, MTPLX `context-window`, and credential canonicalisation tests pass
- [x] 2.3 Add deployment-independent URL/credential preflight and fail-closed validation; verify zero-network/zero-source-I/O tests for caller and alias-target inputs pass

## 3. Authentication and operation safety

- [x] 3.1 Implement internal daemon-token resolution and explicit engine-key handling without output, argument, log, or file leakage; verify credential-matrix and disk/response leakage tests pass
- [x] 3.2 Enforce explicit instance IDs for metrics/stop, no alias guessing, no `all:true`, and actionable non-loopback authentication errors; verify target-safety and stop-safety tests pass
- [x] 3.3 Add sanitised failure handling for resolution, parsing, transport, and daemon errors; verify process/stdout/stderr leakage tests pass

## 4. Documentation and verification

- [x] 4.1 Update the daemon guide, command reference, environment-variable documentation, OpenAPI-facing prose where relevant, and maintainer internals with the client contract and security boundaries; verify documentation links and examples are consistent
- [x] 4.2 Run gofmt, relevant Go tests, `go vet ./...`, coverage, broader Go tests where feasible, and OpenSpec validation; resolve regressions and record results
- [x] 4.3 Review the final diff for unrelated changes, cloud identifiers, and accidental edits to the separate worktree; verify the new branch is ready for a conventional-commit draft PR

## Workflow follow-up

- Archive `daemon-client-alias-resolution` after review and before merging; do not merge with the change un-archived.
