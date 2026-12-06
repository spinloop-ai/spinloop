# Tasks

## 1. Widen the gateway pane's lifecycle filter

- [ ] 1.1 Extend `lambdaLifecycleLine` in `cmd/spinloop/dashboard_gateway.go` with the environment-lifecycle family — `INIT_START`, `INIT_RUNTIME_DONE`, `INIT_REPORT`, `RESTORE_START`, `RESTORE_RUNTIME_DONE`, `RESTORE_REPORT` — confirmed by `Runtime Version` / `Duration:` / `Status:`, keeping the `RequestId` confirmation for `START`/`END`/`REPORT`; update the function comment and the `showEvents` field comment. Verify: `go build ./...` succeeds and the package's existing tests still pass.
- [ ] 1.2 Extend the filter's unit tests (`TestLambdaLifecycleLine` in `cmd/spinloop/dashboard_gateway_test.go`): the environment-line shapes of all six keywords (`INIT_START Runtime Version: …`, `INIT_RUNTIME_DONE Status: …`, `INIT_REPORT Init Duration: …`, `RESTORE_START Runtime Version: …`, `RESTORE_RUNTIME_DONE Status: …`, `RESTORE_REPORT Restore Duration: …`) are lifecycle lines; a marker-less app line (`INIT_START processing the request`) and the crash/diagnostic lines (`RequestId: … Error: …`) are not; extend the `dropLambdaLifecycleLines` cases with an environment line. Verify: `go test ./cmd/spinloop -run TestLambdaLifecycleLine` passes.
- [ ] 1.3 Extend the pane's hidden-by-default test (`TestDashGatewayLifecycleEventsHiddenByDefault`) with an `INIT_START` event in the fetched logs: hidden by default alongside the per-invocation lines. Verify: `go test ./cmd/spinloop -run TestDashGatewayLifecycle` passes.

## 2. Docs

- [ ] 2.1 Update `docs/commands/dashboard.md`'s `e`-toggle description from the per-invocation START/END/REPORT lines to the full lifecycle family the runtime writes — per invocation, and when an environment initialises or restores. Verify: the changed section reads correctly and matches the spec delta's wording.

## 3. Integration check

- [ ] 3.1 Run `gofmt -l ./...`, `go vet ./...` and `go test ./... -cover` (total coverage ≥ 80%), and `openspec validate filter-init-phase-lifecycle-lines`; verify all pass.