# Proposal

## Why

Cloud nodes never report the engine's current generation speed, even though their sparkline history is correct: the daemon's `/v1/metrics` reply carries a `speed` figure (and history entries carry `s` points), but the stats Lambda relays only a subset of fields — tokens, gpus, cpu, memory, history, the activity pair and errors — and the Go client's `StatsResponse`/`statsFromCloud` do not know the figure either. Every cloud surface that draws the resource series (the dashboard, `spinloop metrics`) then renders a `Speed` row whose sparkline shows the retained burst but whose figure reads `0.00 t/s`, answering "how fast is it generating?" with a zero the engine never reported. The fix is to relay the daemon's current speed figure through the same verbatim-relay path history already takes.

## What Changes

- The stats Lambda's daemon-metrics parsing (`remote/lambda/shared/daemon.ts`) declares the `speed` figure the daemon's reply carries.
- The stats Lambda (`remote/lambda/stats/index.ts`) copies the daemon's current speed figure into the reply, relayed verbatim like the history readings.
- The stats reply type (`remote/lambda/shared/stats.ts`) gains the `speed` field, and the retained history's per-sample speed point (`s`) is declared on the history sample shape, matching the daemon's `metrics.HistorySample`.
- The Go client's stats reply (`internal/cloud/cloud.go` `StatsResponse`) gains the `speed` field, and `statsFromCloud` maps it onto `metrics.Stats` so every fleet/cloud surface (dashboard, `spinloop metrics`, JSON) renders the figure from the same shape a local daemon answers with.

No rendering changes: the surfaces already draw the `Speed` row wherever history carries speed points — they simply gain the figure.

## Capabilities

### New Capabilities

- None.

### Modified Capabilities

- `remote-stats`: the stats reply SHALL carry the on-instance daemon's current generation speed, relayed verbatim (and omitted when the daemon predates the figure, the engine reports none, or the daemon is unreachable), and the client SHALL map it onto the shared stats shape.

## Impact

- TypeScript control plane: `remote/lambda/shared/daemon.ts`, `remote/lambda/shared/stats.ts`, `remote/lambda/stats/index.ts` (+ `remote/test/` relay tests).
- Go client: `internal/cloud/cloud.go` (`StatsResponse`), `internal/fleet/cloud_node.go` (`statsFromCloud`) (+ tests).
- No breaking changes: an older control plane omits the field and readers already treat its absence as "not reported", never as zero.
