# Tasks

## 1. Parser: REMOTE is just an unknown keyword

- [x] 1.1 Remove the dedicated `REMOTE` rejection branch from `internal/spinloop/spinloop.go` (the `if kw == "remote"` migration-message error), so a `REMOTE` line falls through to the generic unknown-keyword error; verify `go test ./internal/spinloop/...` passes with the two dedicated tests removed
- [x] 1.2 Remove `TestParse_RemoteRejected` and `TestParse_RemoteRejectionIsNotTheGenericError` from `internal/spinloop/spinloop_test.go` and add nothing in their place — the generic unknown-keyword path is already covered by `TestParse_FleetIsAnUnknownKeyword`; verify `go test ./internal/spinloop/...` passes

## 2. Fleet deploy test

- [x] 2.1 Update `TestCmdFleetDeployResolvedButUndeployableSpinloopFailsOnlyThatNode` in `cmd/spinloop/fleet_deploy_test.go` so the undeployable node's Spinloop is rejected by the generic unknown-keyword error (expect "unknown keyword" and "REMOTE" in the output, not the migration message); verify `go test ./cmd/spinloop/... -run TestCmdFleetDeployResolvedButUndeployableSpinloopFailsOnlyThatNode` passes

## 3. Comments, docs and AGENTS.md

- [x] 3.1 Rewrite the `internal/spinloopsrc` package comment and `Resolve` doc comment: the package covers the Spinloop file itself and `PRESET` only, no path-form `REMOTE` (all four spots: the package header, the `ErrNotFound` comment, the `Resolve` bullet list, the "rule PRESET and REMOTE have always used" line); verify `go test ./internal/spinloopsrc/...` passes and the package still builds
- [x] 3.2 Remove the path-form `REMOTE` reference from `AGENTS.md` (the `internal/spinloopsrc` line); verify no `REMOTE` references remain in the file
- [x] 3.3 Update the stale "the same rule PRESET and REMOTE follow" comments: `internal/opencode/opencode.go` and `internal/opencode/opencode_test.go` (".env beside the Spinloop" rule), `cmd/spinloop/serve.go` ("the same rule REMOTE uses"), `cmd/spinloop/main.go` ("the one a REMOTE endpoint authenticates under"), and check `cmd/spinloop/commands.go`; verify `go build ./...` and `go vet ./...` pass
- [x] 3.4 Remove the "The `REMOTE` keyword was removed" note from `docs/spinloop-file.md`; verify the doc renders coherently with the surrounding bullets and no stale wording remains

## 4. Verify

- [x] 4.1 Run the full suite `go test ./...` and `go vet ./...` and `gofmt -w ./...`; verify everything passes and no `REMOTE` wording remains outside the archived changes, the CHANGELOG, or the `SPINLOOP_REMOTE_*` env var name (a different thing)
