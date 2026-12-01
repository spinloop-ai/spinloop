# Design

## Context

See proposal.md - Why. The daemon already parses and relays a current generation speed and per-tick speed points in its `/v1/metrics` reply; the relay path drops the current figure at the TypeScript boundary and the Go client drops it again at the mapping.

## Goals / Non-Goals

**Goals:**
- Relay the daemon's current speed figure through the stats Lambda verbatim, the same way the retained history readings already ride it.
- Map the figure onto the shared `metrics.Stats` shape every fleet and cloud surface reads from, so the dashboard, `spinloop metrics` and JSON all render it with no rendering changes.

**Non-Goals:**
- No rendering changes: the surfaces already draw the `Speed` row from history points; they only gain the figure.
- No re-parsing or re-shaping in the relay: the daemon decides what counts as a figure (the three-second `tg_3s` rate where usable, the instantaneous `tg` otherwise) and what is absent; the relay passes it through.
- No changes to the local-daemon path, which already reports speed.

## Decisions

- **Add `speed` to the relay's daemon-metrics type and the stats reply type, and copy it through in the handler.** Mirrors the `history` handling: the reply carries what the daemon reported, and the client decides what to do with it. Alternative considered: parsing the figure out of the daemon's logs in the Lambda — rejected; it would duplicate the daemon's parser and violate the "the daemon decides" boundary the history relay already keeps.
- **Declare the per-sample speed point (`s`) on the history sample shape in the TypeScript stats types.** At runtime the parsed history already passes through untouched (JSON.parse preserves the field), which is why the sparkline draws today; declaring it makes the interface honest and keeps the pass-through deliberate rather than incidental.
- **Map `speed` in `statsFromCloud` onto `metrics.Stats.Speed`, and add the field to the client's `StatsResponse`.** The shared shape is what every surface reads, so the figure reaches the dashboard, `spinloop metrics` and JSON from one mapping. Absence stays absence — `*float64` with `omitempty`, never a zero — exactly as the daemon-side Stats already treats it.

## Risks / Trade-offs

- [Old daemons / older control planes omit `speed`] → The reader treats absence as "not reported": the surfaces render the row from history points with a lapsed figure (0.00) or omit it, the same as a daemon that never reported a figure. No migration needed.
- [Relay ordering vs the 4KB SSM budget] → The `speed` figure is one small number beside the history already relayed; the window's forty samples and the current reading are unchanged in size. No impact.
- [Type drift between the daemon's `metrics.Stats` JSON and the Lambda's types] → The `speed` field is one small scalar beside the existing one-letter-field history; keeping the two in sync is a one-line change in each, and the relay tests pin the round trip.
