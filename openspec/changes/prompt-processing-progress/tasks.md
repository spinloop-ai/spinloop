# Tasks

## 1. Parse prompt-processing progress

- [x] 1.1 Add `ParsePromptProgress` to `internal/metrics` as an engine-neutral fraction (0–1) decoded by a table of engine dialects, starting with llama.cpp's `prompt processing` timing line; verify with table-driven tests in `internal/metrics/progress_test.go` over the issue's real lines, plus generation-line, out-of-range, and no-figure cases, that `go test ./internal/metrics/` passes
- [x] 1.2 Add `PromptProgress` and `PromptEtaSeconds` to `metrics.Stats` and `Prompt` to `metrics.HistorySample` with the wire names from the design (`promptProgress`, `promptEtaSeconds`, `p`), and verify `go build ./...` passes

## 2. Track progress in the daemon

- [x] 2.1 Add a progress tracker beside `engineSpeed` in `internal/daemon` with the same two clocks (tick fold, stale-after-one-interval current), the rate-of-advance ETA, reset on a falling fraction, and drop on engine start; verify with unit tests in `internal/daemon/progress_test.go` (two observations establish an estimate, one does not, a fall resets, a quiet interval lapses) that `go test ./internal/daemon/` passes
- [x] 2.2 Wire the tracker into `ObserveEngineLine`, the sampler tick's history fold, and `Daemon.Metrics`, converting the parsed fraction to a percent at the `Stats` boundary; verify with a daemon-level test that feeding prompt-processing lines through the supervisor's output hook yields `Stats.PromptProgress` and `PromptEtaSeconds` that `go test ./internal/daemon/` passes

## 3. Relay through the cloud stats path

- [x] 3.1 Add the progress and ETA fields to `internal/cloud`'s stats shape, mapped from the daemon's reply like `Speed`, and verify `go test ./internal/cloud/` passes
- [x] 3.2 Add the optional fields to the stats Lambda's TypeScript types (`remote/lambda/shared/daemon.ts`, `remote/lambda/shared/stats.ts`) and run the remote test suite (`pnpm test` in `remote/`) to verify they pass

## 4. Render the Prompt row

- [x] 4.1 Draw a `Prompt` row in `cmd/spinloop/metrics_render.go` on the bar, gauge, combined, and table formats — percent figure with `~<duration> left` where an estimate exists, a 100%-ceiling sparkline in the bars' own column for the bar and combined formats, drawn only while a current figure stands; verify with renderer tests in `cmd/spinloop/metrics_render_test.go` (row with sparkline, row without estimate, no current figure → no row) that `go test ./cmd/spinloop/` passes
- [x] 4.2 Pass the new figures through the dashboard, fleet, and serve-view call sites that already pass `Speed` and `History`, and verify `go test ./cmd/spinloop/` passes

## 5. Document the contract

- [x] 5.1 Document `promptProgress`, `promptEtaSeconds`, and the history `p` point in `docs/openapi.yaml` beside `speed` and `s`, and verify `go test ./internal/daemon/ -run TestOpenAPI` passes
- [x] 5.2 Add the new figures to `docs/http-api.md`'s metrics description and the parsing/tracking wiring to `docs/maintainer/internals.md`, and verify the docs build (`scripts/docs-serve.sh` or `mkdocs build`) succeeds

## 6. Verify the whole

- [x] 6.1 Run `go test ./... -cover` and confirm total coverage stays >= 80%, `go vet ./...` is clean, and `gofmt -l .` reports nothing

## Workflow follow-up

- Archive the change after the draft PR's CI is green.
