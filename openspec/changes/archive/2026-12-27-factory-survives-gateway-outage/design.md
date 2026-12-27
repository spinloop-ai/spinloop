# Design

## Context

`WorkList.run` (`internal/factory/worklist.go`) checks `cfg.Health.Healthy`
before the first pass and once per tick. Today any failure that isn't
`ctx.Err()` — at startup or on a pass — triggers `shutdown()` and returns
`the gateway %s stopped answering`; the command exits non-zero. This change
routes both checks through one degraded path. Items whose agents died
mid-outage are recorded `failed` by `finish`/`finishStepLocked`, because a
failed item never retries on its own. The machinery the degraded design
needs already exists: `shutdown()` (stop agents, re-queue, save),
`backToBacklogLocked` (a workflow item back to its step), and record
deletion (a plain item back to backlog — backlog *is* the absence of a
record).

The factory's work list API (`internal/factory/api.go`) answers from the
run's shared `WorkList` view under `mu`, and its `/health` answers
`{"ok":true}` — the operator's way to "tell the factory down from the fleet
down" (its own comment).

See proposal.md — Why, for motivation.

## Goals / Non-Goals

**Goals:**

- Survive an arbitrarily long gateway outage with no operator action;
  resume admission automatically on recovery.
- Attribute outage-blamed agent deaths to the outage: back to backlog, not
  `failed`.
- One operator knob (patience) that restores the old give-up behaviour when
  wanted.
- Degradation readable from outside the process (log, `/health`).

**Non-Goals:**

- Tolerating items-file faults mid-run (a vanished or unparseable
  `work.yaml` still ends the run — there is no correct view to work, and
  that failure class has no self-recovery the gateway's has).
- Retrying agent-side HTTP against a briefly-unreachable gateway (the
  harnesses' own business) or changing the gateway's wake behaviour.
- Restarting or health-managing the gateway itself.

## Decisions

### Degraded state lives on the `WorkList`, guarded by the one lock

New field `gatewayDownSince time.Time` — zero means healthy — written by
the run loop at the transitions and read by `finish`/`finishStepLocked`
(attribution) and by an accessor for the API. Alternative considered:
threading a "gateway down" flag through `result` from the wait goroutine —
rejected, because the wait can't know the gateway's state when the child
ends, the API needs the same fact, and the `WorkList` already owns the one
lock the loop and API share.

### The loop pauses admission, nothing else

In the health-check failure branch (with `ctx` alive): on first entry set
`gatewayDownSince` and log one `Warn` naming the gateway and the check's
error; then, if patience is declared and `time.Since(gatewayDownSince)`
exceeds it, `shutdown()` and return the patience error; otherwise skip
`pass()` for that tick and continue the loop. On success while degraded:
clear the field, log one `Info` with the outage duration. Everything else
keeps running every tick — `reap`, `consumeAborts` (the API's controls must
still work), `refreshItems`, `save`. No new timers: the existing tick drives
the retry cadence (default 2s; a hung gateway costs one `gatewayTimeout`
per check, as today). Transition log lines only — no per-tick spam.

Alternative considered: stop in-flight agents and re-queue them as a clean
interrupt does — rejected after operator input: harnesses retry connection
errors themselves and a sub-minute recovery is invisible to the agent;
stopping every agent turns every blip into guaranteed lost partial work.

### Re-queue, not fail-then-auto-retry

`finish`: when `gatewayDownSince` is set and the child ended in error, a
plain item's record is deleted (backlog) and its log noted `gateway down,
back in the backlog`; `finishStepLocked` routes through the existing
`backToBacklogLocked` so the step returns to pending and completed steps
stand. Fail-then-immediately-retry was rejected because the spec's
"failed items stand until the operator acts" contract would show a
flickering `failed` state on the board for what is not the item's fault;
a record deletion is the same move a clean interrupt already makes.

Accepted ambiguity: attribution is at tick granularity — an agent that
crashed for its own reasons seconds before the first failed health check
rides the outage back to the backlog. The blast radius is one possibly
duplicated agent run, exactly what a clean interrupt already accepts;
punishing every mid-blip item with a manual retry is strictly worse.

### Patience: one duration, flag over file, zero means forever

`Config.GatewayPatience time.Duration` (zero = wait indefinitely).
factory.yaml gains scalar `gateway-patience` (a `time.ParseDuration`
string, validated at `LoadFactoryConfig`, named in the refusal), resolved
under `--gateway-patience` the way `resolveConcurrency` resolves
`--concurrency` over `concurrency.total`. Elapsed time is measured on the
tick from `gatewayDownSince`; no separate deadline timer, so a recovery
two seconds before expiry is never raced by a stray timer.

### Startup joins the degraded contract, with a warning

The pre-first-pass check no longer returns an error on failure: with `ctx`
alive it enters the degraded state exactly like a mid-run failure — sets
`gatewayDownSince`, logs one `Warn` naming the gateway and the check's
error — and the command still prints its banner and serves the work list
API, admitting nothing. The same tick loop and patience bound then cover
the wait uniformly, so a gateway that never answers ends the run only by
patience expiry or the operator's interrupt; recovery logs the usual `Info`
and admission begins. Recorded assumption: a startup token refusal (401/403)
is handled the same as any other health failure — warn and wait, the
warning naming the status — because the health endpoint is the run's only
fleet signal. "No gateway configured at all" is unchanged: that is a config
resolution error, raised before the run starts.

### `/health` grows additive fields

`{"ok":true,"gateway":"ok"}` healthy;
`{"ok":true,"gateway":"down","gatewayDownSince":"<RFC3339>"}` degraded.
Additive: existing consumers read `ok` and are unaffected. A separate
`/status` endpoint was rejected — `/health` is already the "factory down vs
fleet down" probe, and degradation is exactly that question.

## Risks / Trade-offs

- [Duplicated agent work when a self-crashed agent is blamed on the
  outage] → tick-granular attribution kept deliberately coarse; the
  duplicated-run risk equals the clean interrupt's existing one, and
  `--gateway-patience` bounds the window a supervisor can re-dial.
- [During a long outage, in-flight agents hammer a dead endpoint and burn
  tokens before dying] → they re-queue rather than fail; an operator who
  prefers a hard stop declares a patience; the board and `/health` say why
  nothing new is launching.
- [Two tests pin the exit behaviour (`internal/factory/factory_test.go`
  ~1314, `integration_test.go` ~322)] → they invert to survival/recovery
  assertions in the same commit as the loop change, so red tests never
  disagree with the spec.
- [`/health` shape change breaks a strict consumer] → fields are additive;
  `ok` stands, status stays 200 while the factory itself serves.

## Migration Plan

Behaviour-only change with additive surface: old commands keep working with
a new default (wait forever) that is strictly more durable than the old
exit. Operators who relied on the exit to bound a supervisor restart set
`--gateway-patience`. Operators who relied on startup fail-fast to catch a
mistyped gateway address or token now get a warning plus a degraded wait —
set a patience if they want a bounded startup too. Rollback is
revert-the-commit; the state format is untouched, so a downgraded factory
reads a backlog written by this one backlog-for-backlog.
