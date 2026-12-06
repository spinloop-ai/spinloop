# Proposal

## Why

The gateway details pane hides lambda lifecycle lines by default, but its
filter only recognises the per-invocation START/END/REPORT lines. The gateway
function — a `provided:al2` custom runtime — also writes init-phase lifecycle
lines, above all `INIT_START Runtime Version: …` on every environment
initialisation, and those are not filtered: cold-start noise keeps showing up
in a pane meant for the gateway's own output.

## What Changes

- Widen the gateway pane's lifecycle-line filter to hide the init-phase
  lifecycle lines the runtime writes as well: `INIT_START`,
  `INIT_RUNTIME_DONE`, `INIT_REPORT` and `RESTORE_REPORT`.
- Keep the filter's false-positive guard, extended to the new family: the
  per-invocation lines are told apart from app lines by their `RequestId`,
  the init-phase lines by the fields the runtime always writes with them
  (`Runtime Version` / `Duration:`).
- Update the `fleet-client` requirement so it names the full set of lifecycle
  lines the runtime writes, not only the per-invocation three.
- Update the dashboard docs' description of the `e` toggle to match.
- No change to `spinloop logs --node gateway`, which prints the raw log by
  design.

## Capabilities

### New Capabilities

<!-- none -->

### Modified Capabilities

- `fleet-client`: the requirement "The gateway card's details screen SHALL
  hide the lambda lifecycle lines by default" widens from the per-invocation
  START/END/REPORT lines to every lifecycle line the runtime writes — the
  per-invocation lines plus the init-phase lines (INIT_START,
  INIT_RUNTIME_DONE, INIT_REPORT, RESTORE_REPORT).

## Impact

- `cmd/spinloop/dashboard_gateway.go` — `lambdaLifecycleLine` and its
  comment; the `showEvents` field comment.
- `cmd/spinloop/dashboard_gateway_test.go` — the filter's unit tests and the
  pane's hidden-by-default tests.
- `openspec/specs/fleet-client/spec.md` — updated through this change's delta.
- `docs/commands/dashboard.md` — the `e` toggle's description.