# Tasks

## 1. TypeScript control plane: declare and relay the speed figure

- [x] 1.1 Add `speed?: number` to the daemon-metrics type (`remote/lambda/shared/daemon.ts`) and to the stats reply type (`remote/lambda/shared/stats.ts`), declaring the per-sample speed point (`s?: number`) on the history sample shape, with comments matching the daemon's own field semantics; verify with `pnpm test` in `remote/`
- [x] 1.2 Relay the figure in the stats Lambda (`remote/lambda/stats/index.ts`): copy `daemon.speed` into the reply verbatim, omitted when the daemon reports none; verify with `pnpm test` in `remote/` and a new relay test (speed carried through unchanged; absent when the daemon predates the field / is unreachable / instance is stopped)
- [x] 1.3 Declare the figure in the parse test (`remote/test/stats.test.ts`): the parse keeps the speed the daemon's reply carries; verify with `pnpm test` in `remote/`

## 2. Go client: map the speed figure onto the shared stats shape

- [x] 2.1 Add `Speed *float64` (`json:"speed,omitempty"`) to `cloud.StatsResponse` (`internal/cloud/cloud.go`); verify with `go test ./internal/cloud/...`
- [x] 2.2 Map `Speed: resp.Speed` in `statsFromCloud` (`internal/fleet/cloud_node.go`); verify with `go test ./internal/fleet/...` and a test asserting a reply carrying the figure maps it through and an absent one stays absent

## 3. Verify

- [ ] 3.1 Run `go test ./...` and `pnpm test` in `remote/`; verify all suites pass
