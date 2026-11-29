# Proposal

## Why

The `REMOTE` keyword was removed from the Spinloop grammar, and a `REMOTE` line
is rejected with a dedicated migration message that names the replacement
(`--node`). That special case is now leftover scaffolding: a `REMOTE` line is just
an unknown keyword, exactly like `FLEET` was, and carrying a bespoke error, its
tests and its spec requirement only serves to drift from the generic path. The
parser should reject a `REMOTE` line the same way it rejects any other
unrecognised keyword — one message, one code path, no migration text.

## What Changes

- **BREAKING (error text only, not grammar)**: a `REMOTE` line in a Spinloop
  fails to parse with the generic unknown-keyword error ("unknown keyword
  \"REMOTE\" (expected PROVIDER, MODEL, ...)"), not the dedicated "REMOTE
  instruction was removed" migration message. The grammar itself is unchanged —
  `REMOTE` was already unrecognised; only the bespoke rejection disappears.
- Remove the dedicated `REMOTE` rejection branch and its dedicated tests in
  `internal/spinloop` (`TestParse_RemoteRejected`,
  `TestParse_RemoteRejectionIsNotTheGenericError`) and the `fleet deploy` test
  that expects the migration message.
- Remove the "REMOTE is a removed keyword" requirement and its scenarios from
  the `spinloop-files` spec, and rewrite the "Naming a cloud endpoint" scenario
  to describe the generic unknown-keyword failure (the same shape as the FLEET
  scenario).
- Remove the `REMOTE` migration note from `docs/spinloop-file.md`.
- Remove path-form `REMOTE` references from `AGENTS.md`, the
  `internal/spinloopsrc` package comment, and the stale "the same rule PRESET
  and REMOTE follow" comments in `internal/opencode`, `cmd/spinloop/serve.go`,
  `cmd/spinloop/main.go` and `cmd/spinloop/commands.go`.
- The `remote-spinloop-sources` capability keeps covering the Spinloop file and
  `PRESET` as `http(s)` URLs; any path-form `REMOTE` wording in it goes.

## Capabilities

### New Capabilities

(None — every behaviour change lands in an existing capability.)

### Modified Capabilities

- `spinloop-files`: the "REMOTE is a removed keyword" requirement is removed;
  the "Naming a cloud endpoint" scenario changes from a migration-message
  rejection to a generic unknown-keyword rejection.

## Impact

- `internal/spinloop/spinloop.go`: the dedicated `REMOTE` branch (and its
  `remote` special-case in the parser) goes away; a `REMOTE` line falls through
  to the generic unknown-keyword error.
- `internal/spinloop/spinloop_test.go`: the two dedicated `REMOTE` tests go away.
- `cmd/spinloop/fleet_deploy_test.go`: the resolved-but-undeployable-Spinloop
  test now expects the generic unknown-keyword error in the output.
- `openspec/specs/spinloop-files/spec.md`, `docs/spinloop-file.md`, `AGENTS.md`,
  `internal/spinloopsrc/spinloopsrc.go`, `internal/opencode/opencode.go`
  (and `opencode_test.go`), `cmd/spinloop/serve.go`, `cmd/spinloop/main.go`
  (comments), `cmd/spinloop/commands.go` (comments) — comment/doc/spec wording.
- Shared Spinloops carrying a `REMOTE` line fail to parse as an unknown keyword
  instead of with the migration message — same line number, same class of error,
  just the generic wording. No other behaviour changes.
