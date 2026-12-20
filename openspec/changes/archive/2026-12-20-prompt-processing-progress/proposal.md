# Proposal

## Why

When a large prompt is being processed, an operator watching the engine has no idea how far through it is or how long remains — the only clue is that generation speed reads zero while `prompt tokens` climbs. llama.cpp already prints the progress into its captured output (`slot print_timing: ... prompt processing, n_tokens = 2048, progress = 0.03, t = 41.95 s / 48.82 tokens per second`), but spinloop throws it away, exactly as it once threw away the generation speed. Surfacing it turns "is this engine stuck, or just chewing through a 68k-token prompt?" from a guess into a glance.

## What Changes

- Parse prompt-processing progress from the engine's captured output lines, the same way the generation speed is parsed: a generic, engine-neutral record (fraction complete) that each engine's log dialect decodes into. llama.cpp's `prompt processing` timing line is the first decoder; an engine that prints no such line simply reports no progress, as today.
- Track the progress in the daemon beside the speed tracker, estimating the time remaining to 100% from how fast the fraction is advancing, and lapse the figure after one sampling interval of quiet — so the row answers "how far through is it now?" and vanishes once generation starts.
- Report the current progress (percent) and the estimated seconds remaining on the metrics endpoint, with a progress point folded into each history entry, on the same absence-not-zero terms as the speed.
- Relay the figures through the cloud stats path, and draw a `Prompt` row on every surface that draws the resource series (bar, gauge, combined, and table formats), mirroring the `Speed` row: the percent figure, the estimated time remaining, and a history sparkline where history is drawn.
- Extend `docs/openapi.yaml`, `docs/http-api.md`, and the maintainer internals note to describe the new fields and parsing.

No breaking changes: every new field is optional on the wire and absent for engines and daemons that do not carry it.

## Capabilities

### New Capabilities

None — the behaviour extends capabilities that already own it.

### Modified Capabilities

- `engine-metrics`: parse a prompt-processing progress fraction from the engine's captured output lines, in an engine-neutral form, and estimate the time remaining to complete.
- `daemon-api`: the metrics endpoint reports the current prompt-processing progress and estimated remaining time while the engine is processing a prompt, and history entries carry a progress point per tick.
- `remote-stats`: the cloud stats reply relays the prompt progress and estimated remaining time, unchanged, and omits them on the same terms as the generation speed.
- `remote-metrics-bar-format`: every surface drawing the resource series draws a `Prompt` row wherever a reading carries a current progress or its history carries progress points.

## Impact

- `internal/metrics`: new prompt-progress parser and `Stats`/`HistorySample` fields.
- `internal/daemon`: a progress tracker beside `engineSpeed`, wired into `ObserveEngineLine`, the sampler tick, and `Metrics`.
- `internal/cloud` and `remote/lambda/shared/*`: relay the new fields on the stats shape.
- `cmd/spinloop`: `Prompt` row in the bar, gauge, combined, and table renderers (shared by `cloud metrics`, `fleet metrics`, the dashboard, and the serve view).
- `docs/openapi.yaml`, `docs/http-api.md`, `docs/maintainer/internals.md`: document the new fields.
