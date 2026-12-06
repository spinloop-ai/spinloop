# Design

## Context

See proposal.md — Why. The filter is `lambdaLifecycleLine` in
`cmd/spinloop/dashboard_gateway.go`, applied when the gateway details pane
renders (`dropLambdaLifecycleLines`, driven by the `e` toggle's
`dashGateway.showEvents`). It matches a line whose first field is `START`,
`END` or `REPORT` and which contains `RequestId` — the guard that keeps an
app line beginning with one of those common words from being hidden.

The gateway function is a `provided:al2` custom runtime
(`remote/lib/gateway-stack.ts`), so its log group carries the custom-runtime
lifecycle family. The formats, from the AWS docs and real custom-runtime
logs:

- `INIT_START Runtime Version: provided:al2.v143 Runtime Version ARN: arn:…`
  — written every time an execution environment initialises (each cold
  start), with no request id on it. This is the line the operator sees.
- `INIT_REPORT Init Duration: 8.77 ms Phase: init Status: error Error Type:
  Runtime.ExitError` — written when init or invoke fails (and always under
  SnapStart or provisioned concurrency), also without a request id.
- `INIT_RUNTIME_DONE Status: …` — the init trio's third member; the Telemetry
  API names it alongside the other two, though no observed custom-runtime
  log sample carries it.
- `RESTORE_START` / `RESTORE_RUNTIME_DONE` / `RESTORE_REPORT` — the SnapStart
  restore family, in the same shapes (`Runtime Version`, `Status`,
  `Duration`). The gateway runs no SnapStart today, so these are defensive.

The per-invocation lines (`START`/`END`/`REPORT`) are already filtered; the
buffer keeps every line either way — the filter is a rendering fact, and the
`e` toggle re-shows what was fetched.

## Goals / Non-Goals

**Goals:**

- The pane hides every lifecycle line the runtime writes, by default, across
  both families — per invocation and per environment.
- The false-positive guard survives the widening: an app line that merely
  begins with a lifecycle keyword is not hidden.
- The `e` toggle shows everything the filter hides, unchanged.

**Non-Goals:**

- Error and diagnostic lines stay visible: `RequestId: <id> Error: …`,
  `… Task timed out after …`, `Unknown application error occurred …` are not
  lifecycle markers — they are the only signal that the function died or was
  killed, and hiding them would hide the one thing the pane exists to debug.
- `spinloop logs --node gateway` stays raw: the 2026-12-05-gateway-node-logs
  change decided the CLI's log is the raw source and the dashboard is the
  filtered view.
- No retention change: the buffer keeps everything, as today.

## Decisions

### 1. Widen `lambdaLifecycleLine`, not a second filter

The pane has one filter and one toggle, and the environment lines are the
same kind of noise — runtime lifecycle markers, not gateway output. Two
filters would mean two behaviours under one `e` key. The function keeps its
shape (first-field keyword, then a confirmation) and grows a second keyword
family with its own confirmation.

### 2. Two families, two confirmations

The invoke family keeps its `RequestId` confirmation — `START`/`END`/`REPORT`
are common English words, so the confirmation is what tells a lifecycle line
from an app line. The environment family carries no request id, so it is
confirmed by the fields the runtime always writes with it instead: the line
must contain `Runtime Version` (the start lines), `Duration:` (the report
lines) or `Status:` (the done lines).

Alternative — keyword alone, on the grounds that no app line begins with
`INIT_START` (it is not an English word, unlike `START`): rejected. The
confirmation costs one `strings.Contains`, keeps the two families symmetrical,
and keeps the spec's "an app line is not hidden" scenario testable.

### 3. The SnapStart restore lines are included defensively

`RESTORE_START`, `RESTORE_RUNTIME_DONE` and `RESTORE_REPORT` cannot appear
for the gateway today — SnapStart does not apply to its custom runtime. They
join the filter anyway: the family is documented, the keywords are inert if
they never arrive, and a rendering-only filter gains nothing from being
partial. The alternative — filtering only what the gateway can emit today —
was rejected as it would invite the same widening later.

### 4. `INIT_RUNTIME_DONE` is included for the same reason

It is named by AWS as part of the init trio, though no observed custom-runtime
log sample carries it. If it ever arrives it is a lifecycle line by name.

## Risks / Trade-offs

- An app line that begins with an environment keyword *and* contains
  `Runtime Version`, `Duration:` or `Status:` would be hidden → the
  confirmation makes this narrower than the keyword alone, the keywords are
  Lambda-specific, and the `e` toggle shows everything regardless.
- Lambda's log formats are not contractually fixed (AWS warns of "minor
  differences between the structure and content of system log messages") →
  a format change degrades to today's behaviour (the line shows), never to
  lost data: the buffer keeps every line either way.
- The restore-family keywords are speculative for this runtime → inert if
  they never arrive; accepted for family completeness.

## Migration Plan

No migration: a rendering-only change to the dashboard's gateway pane. The
spec delta modifies one `fleet-client` requirement; the docs' `e`-toggle
description is updated to match.