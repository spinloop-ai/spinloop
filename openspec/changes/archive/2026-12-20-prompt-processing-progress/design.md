# Design

## Context

The generation speed flows through one pipeline: a `lineTee` hands each
complete engine output line to `Daemon.ObserveEngineLine`, which parses
it (`internal/metrics/speed.go`) into an `engineSpeed` tracker
(`internal/daemon/speed.go`). The tracker answers two questions with two
clocks — the sampler tick folds a point into `HistorySample`, a metrics
read reports the last figure until one sampling interval of quiet ages
it out — and the figure rides `metrics.Stats` to every renderer
(`renderSpeedBar`/`renderSpeedGauge`/`renderStatCombined`/
`renderSpeedTable`), the cloud relay (`internal/cloud`, the stats
Lambda's TypeScript types), and `docs/openapi.yaml`. This change adds
the parallel pipeline for prompt-processing progress, and the same
wiring order applies: parse where the bytes already become lines, track
with two clocks, expose beside the token counters, render on the same
surfaces.

## Goals / Non-Goals

**Goals:**

- The progress figure is engine-neutral end to end: only the line
  decoding knows an engine's dialect; everything downstream speaks one
  fraction.
- The time-remaining estimate reflects the rate at which the fraction
  is advancing now, and is marked as an estimate everywhere it shows.
- Every new wire field is optional and absent, never zero, on the same
  terms as the speed.

**Non-Goals:**

- Decoders for engines that do not report progress (oMLX, vLLM) — the
  table is ready for them; adding one is a one-pattern change.
- Per-slot tracking: the last progress line wins, as the speed does.
- Any change to how the engine is started, scraped, or health-checked.

## Decisions

**Parse a fraction, not a dialect.** `internal/metrics` gains
`ParsePromptProgress(line string) (float64, bool)` returning the
fraction complete (0–1). Its implementation is a table of engine
dialects tried in order — today one entry, llama.cpp's
`prompt processing, ... progress = <f>` — each decoding its own line
shape into the same fraction. The daemon, the stats shape, and the
renderers never name an engine. The alternative — parsing `n_tokens`
and `t / tokens per second` and deriving progress from them — was
rejected: the line already carries the fraction, and deriving it from
elapsed time would import the line's cumulative-average rate into the
figure itself.

**Estimate from the rate of advance, not the line's own rate.** The
tracker holds the previous observation (fraction, time) beside the
current one. When the fraction has advanced, the estimate is
`(1 − p) / (Δp / Δt)`. This mirrors the `tg_3s`-over-`tg` choice for
speed: the line's `t / tokens per second` is a whole-task average that
lags a rate that has changed (the example's first chunk runs at
48.82 t/s, the next at 39.42), while the most recent pair answers "how
fast is it going now". A single observation yields progress with no
estimate; a falling fraction means a new prompt, so the rate resets.
The trade-off is quantization: the engine prints progress to two
decimals, so a small Δp over a long Δt makes the estimate jumpy; the
`~` prefix and the spec's "estimate" language carry that honestly.

**One tracker, two clocks, same as speed.** The progress tracker sits
beside `engineSpeed` and mirrors it: the sampler tick folds a progress
point into `HistorySample` when the interval saw a figure, a metrics
read reports the last figure until one sampling interval of quiet ages
it out, and a new engine start drops the record together with the
speed's. The daemon converts the parsed fraction to a percent at the
`Stats` boundary, so the wire speaks percent like the other `c`/`m`
figures; the parser stays in the engine's native fraction.

**Wire fields.** `Stats.promptProgress` (percent, `*float64`),
`Stats.promptEtaSeconds` (seconds remaining, `*float64`), and
`HistorySample.p` (percent, `*float64`) — one-letter, like `s`, since
the history shape is a wire contract. The ETA stays a float: a
sub-minute prompt's remaining time rounds away to zero as an integer,
and the renderers format either through the shared duration formatter.

**Row drawn only while the figure stands.** Unlike `Speed` (which stays
drawn at 0.00 while its window holds points — a stopped engine is
generating at zero), the `Prompt` row is drawn only while a current
figure stands. A finished prompt has no "current progress"; drawing
0% would read as a fresh prompt starting. The bar-format sparkline
scales against the true 100% ceiling rather than the window's peak
(the speed's relative scaling), and all glyphs take the terminal's
default colour: a nearly-done prompt is not a pressure to flag.
Combined view draws the percent gauge, figure, and sparkline like the
other series; gauge and table formats carry the figure alone.

## Risks / Trade-offs

- [Progress prints to two decimals] → Δp quantizes to whole
  hundredths, so the estimate can jump between lines. Mitigation:
  estimate only from a pair with Δp > 0, mark every estimate with
  `~`, and let it settle as the pair refreshes.
- [Multiple slots interleave progress lines] → a second slot's prompt
  can drop the fraction and reset the estimate. Mitigation: last line
  wins, reset-on-decrease; the worst case is a transient missing
  estimate, not a wrong figure.
- [Cloud relay lag] → a control plane or client that predates the
  fields ignores them, exactly as with the speed. No migration needed.

## Migration Plan

None. The change is purely additive: optional fields on the metrics
reply and the stats relay, a new row on existing renderers. Old
daemons simply omit the figures; old clients ignore them.
