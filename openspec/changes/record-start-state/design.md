# Design

## Context

See proposal.md — Why. The current state:

- `wake()` in `remote/lambda/start/index.ts` takes the per-environment lock, calls `wakeLocked()`, and releases the lock in a `finally`. The lock is held for the whole poll (launch → running → agent → daemon → health), so a read while a start is booting sees `starting`.
- A start that replies retryable — no capacity, seeding, terminal state, stopped-under-start, deadline — releases the lock in the `finally` before the reply goes out. A client reading during the wait window therefore sees no lock and no instance: the state read reports `undeployed`, and the dashboard, `fleet metrics` and the second session show the node as idle.
- The retry loop itself lives in the CLI: `cloud.Start` loops POST → 503 → sleep → POST, so a CLI session that dies leaves the start half-finished — a record nothing refreshes, no schedule, no retry.
- `abortAction` in the dashboard ends the operator's wait, not the work: the wake continues server-side and the tile clears as if the operator had cancelled a start that had not started.
- Stops are single-shot (no retry loop) but still CLI-owned: the stop Lambda runs, the CLI blocks on it, and a second client sees nothing in flight.

This change is the feature the wake-lock change deferred: a record of the last start result, and — once the record exists — the control plane taking ownership of the lifecycle.

## Goals / Non-Goals

**Goals:**
- The control plane owns the start lifecycle: the record is the arbiter, the retry loop is the control plane's, and every client — triggering or observing — sees the same state, including the phase (waiting for capacity, seeding, booting) and the nominal wait.
- An abort cancels a pending start server-side, from any client.
- A start and a stop are never in flight together, whoever triggers either.
- Stop/pause get the same record and arbitration, without the retry-loop machinery (stops have no wait to continue) and without an abort (a stop is synchronous and already happens server-side).

**Non-Goals:**
- No change to what the start does: the launch, the phases, the lock, the seeds, the health check — unchanged.
- No change to the schedule Lambda or the user-defined schedules.
- No retry countdown on the read beyond the record's nominal wait: the record carries the phase and the nominal wait, not a live countdown — a client that polls sees the current record each time.
- No change to the inventory (the plane's listing).
- No per-environment concurrency beyond the one record.

## Decisions

**One lifecycle record per environment, naming the action.** `/cloud-vm-llm/<env>/start-state`, value JSON `{action, state, at, retryAfterSeconds, seedId, expiresAt}`. This mirrors the wake-lock pattern (an SSM parameter, created/read/deleted through the same grants), adds no infrastructure, and is per environment so one node's start cannot hide another's. The `action` is `start` or `stop`; the `state` is the reply's state verbatim (`starting`, `no-capacity`, `seeding`, `quota-exceeded`, `no-ami`, `stopped-under-start`, `stopping`); `retryAfterSeconds` is the nominal wait when waiting (null otherwise); `seedId` is present when seeding. Alternatives: reusing the wake-lock parameter (rejected — the lock is about mutual exclusion and must release when the reply goes out; a start waiting between attempts has no lock to hold); a CloudWatch log entry (rejected — write-only, and reading it costs a log query per read); a DynamoDB item (rejected — a table and a construct for one field).

**The record is written and refreshed by the start Lambda.** The trigger's wake writes the record at the start of the work (expiry = the invocation's remaining time plus a grace), and the wrapper refreshes it on every retryable 503 reply (expiry = the reply's retry time plus a grace). The ready and non-retryable paths clear it. The abort deletes it. Undeploy deletes it beside the lock. The stop Lambda writes the record at the start of the stop (`stopping`, expiry = now + 120 s) and clears it when the stop returns. The writes and deletes are best-effort: a failure is logged and the reply is unaffected.

**The control plane owns the retry loop — a one-shot schedule per retry.** On every retryable 503 reply, the wrapper schedules a one-shot EventBridge Scheduler schedule named `retry-<hash>-start` (a name the user-defined schedule reconcile deliberately ignores — its prefix filter is `e-<hash>-`) at `now + retry_after_seconds`, targeting the start Lambda with `{source: 'spinloop.start-retry', environment: env}`. The ready and non-retryable paths delete the schedule. The abort deletes it. A scheduled retry checks the record first: a fresh record naming a start is continued; anything else — an absent, stale or stop-naming record — is a no-op. The retry's wake is the same `wake()` as the on-demand path, so a scheduled retry behaves exactly like a client trigger. Alternatives: a recurring sweep (rejected — a 30 s always-on schedule that reads the record for every environment to find nothing to continue, and one extra Lambda invocation per environment per sweep); the start Lambda waiting out the retry inline (rejected — the retry can run for hours, far past the Lambda's 15-minute limit); the CLI keeping its own loop alongside (rejected — two sources of truth, and the CLI's loop would be dead weight the moment the control plane owns it).

**The scheduled invocation is the same wake, not a new one.** `isStartRetryEvent` (source `spinloop.start-retry`) routes to `retryStart`, which reads the record and — only when a fresh start-naming record is in progress — calls `wake(env, context, null)`, the same function the on-demand trigger calls. A user-defined schedule firing is unchanged (`spinloop.schedule` → `scheduledStart`).

**The abort is an explicit action, not a context cancellation.** `POST /cloud-vm-llm/<env>/start-state?action=abort` — no: the abort is a query parameter on the start Lambda (`?action=abort`), so no new Lambda and no new endpoint. The abort reads the record; if it is absent, stale, or names a stop, it answers `200 {state: 'ignored'}`; otherwise it deletes the record and the pending retry schedule and answers `200 {state: 'aborted'}`. A running start sees the record gone on its next poll iteration — the polling loops check the record each iteration and return the aborted result — and releases the lock in the wrapper's `finally`. The abort leaves any launched instance alone: the abort is not a stop, and the idle sweep stops the instance later. The aborted wake returns `200 {state: 'aborted'}` and clears the record (already gone) and does not schedule a retry.

**One lifecycle action in flight at a time, both directions refused.** The start trigger refuses a start while a stop is in flight: the record is fresh and names a stop → 503 naming the stop. The stop Lambda refuses a stop while a start is in flight: the record is fresh and names a start → 503 naming the start. A stop that lands anyway (the idle sweep, a race) still ends the start: the polling loops still see the instance in a gone state and end the start promptly with a retryable reply naming the state — the abort is the escape hatch for the common case, and the loops are the backstop. The "a stop during a start ends the start" requirement is removed in favour of this rule.

**The trigger blocks for one attempt; the scheduled retry owns the loop.** The trigger (the POST) reads the deploy config (503 unconfigured), finds the EIP and security group (503 undeployed), checks the record and the lock (503 naming the in-progress lifecycle action), takes the wake lock, runs `wakeLocked()`, releases the lock in the `finally`, and returns the wake's reply — ready, retryable, aborted or failed — exactly as today. The retry loop is not the trigger's: the wrapper schedules the next retry, and the CLI polls the status for the retry window. A CLI session that dies mid-attempt does not strand the start: the record is written at the start of the work (a safety net covering the window between the trigger and the reply), the wrapper writes it on the retryable reply and schedules the retry, and the scheduled invocation continues the loop from there.

**The CLI triggers, then observes.** `cloud start` POSTs the trigger once (the wake runs, the CLI prints its local phase line and blocks), and on a retryable reply it polls the status, rendering the phase the record names — "waiting for capacity — retrying in N", "seeding the weights (seed X) — retrying in N" — until the node is ready or the user gives up. A second session's `cloud start` is refused by the trigger (503); the CLI reads the status and reports the phase once and exits. `fleet start` and the dashboard use the same model. The dashboard renders the phase from the last status reply (the record carried in the reply) rather than from a local phase machine: the refresh loop already reads the node on a short interval while an action is in flight, so the tile carries the phase within seconds. The `fleet.StartPhase` machinery is kept for daemon nodes (local starts, whose phases come from the daemon) but cloud nodes render from the record.

**The status and stats replies carry the record's fields.** The status reply gains `lifecycle_state` (the record's phase), `lifecycle_retry_after_seconds` (the nominal wait), `lifecycle_seed_id` (the seed id), and `lifecycle_action` (`start` or `stop`); the stats reply carries `state` (the lifecycle state) and the same record fields on the not-running branch. A reply with no record in flight carries `start_in_progress: false` and empty record fields. The flag stays `start_in_progress` (the start-specific name, unchanged): it is true while a start is in progress (the lock is held or the record names a start) and false otherwise.

**The record is the arbiter for every read.** The status branch and the stats not-running branch both consult `wakeLockHeld() || recordFresh()` and report `starting` while a start is in progress and the instance is absent, stopped or pending; a stop in progress reports `stopping` regardless of the instance. An unreadable record or lock is logged and treated as absent — a state read must not fail over it. The inventory is unchanged.

**The dashboard's abort is real.** The abort key calls `?action=abort` on the start Lambda, clears the local action, and reports "start aborted" on the status line. The in-flight start's goroutine returns when the status no longer reports a start in progress, and its `dashActionMsg` lands with the abort's outcome. The abort is not a cancellation of an in-flight daemon start; for cloud nodes it cancels the start server-side. The abort remains start-only (a stop is not abortable — it is synchronous and already happens server-side).

**The CDK grants.** The start Lambda gains `scheduler:CreateSchedule` and `scheduler:DeleteSchedule` on the schedule group ARN pattern, beside the wake-lock grant; the stop Lambda keeps the `ssm:DeleteParameter` on the record parameter (already granted) and gains no new grant. The stop Lambda writes the record through the existing `ssm:PutParameter` grant on `/cloud-vm-llm/*`.

## Risks / Trade-offs

- **A stale record hides a failed start.** Bounded: the record expires at the end of the wait it named plus a grace, so at most a few minutes of a false `starting` — the same bound the wake-lock expiry gives. → Mitigation: the ready path clears the record; the expiry is short.
- **A scheduled retry fires for a start another client already aborted.** The scheduled invocation re-checks the record and is a no-op when the record is absent, stale or names a stop — the abort is the one action that can outrun the retry, and it is covered.
- **A second trigger races the first.** Both triggers read the record, both write it (last writer wins — the shape is the same), and both try to schedule the retry: the deterministic schedule name makes the second `CreateSchedule` fail, and the second trigger answers 503 (a start is in progress). → Mitigation: the schedule-name collision is the tiebreaker, the same shape the wake-lock's `createIfAbsent` gives.
- **The abort leaves a launching instance running.** The abort is not a stop; the instance is left to the idle sweep. This is the honest trade of a cancellation that does not terminate anything. → Mitigation: documented in the specs and docs; the sweep stops the instance.
- **The record is best-effort — a write failure hides a start.** A start whose record write fails is reported by the lock while in flight and by nothing between attempts — exactly the old behaviour, no worse. → Mitigation: the write failure is logged.
- **The stop record's expiry (120 s) outlives a fast stop.** The stop clears the record when it returns; the expiry is a safety net for a stop killed mid-flight, bounded at the stop Lambda's own timeout. → Mitigation: the clear is immediate.
- **The scheduled retry's wake races a client trigger.** The scheduled retry takes the lock like any other wake; the client trigger refuses (503) while the lock is held and reports the in-flight start. → Mitigation: the lock, unchanged.
- **The trigger's record overwrite on a race.** Last writer wins; the shape is the same, so no client reads a malformed record. → Mitigation: the same as the lock's.

## Migration Plan

Deploying the stack (or `spinloop cloud bootstrap`) grants the start Lambda `scheduler:CreateSchedule`/`DeleteSchedule` on the schedule group. Until a plane is redeployed, the new code simply schedules through the grants that already exist — `scheduler` is not granted to the start Lambda yet, so the schedule write fails, is logged, and the start is reported exactly as it is today (the record carries the phase; the retry loop is the CLI's). The stop Lambda's record write is covered by the existing `ssm:PutParameter` grant on `/cloud-vm-llm/*`. No CLI or config change; a CLI deployed before this change reads the record's absence as today (`undeployed`).

## Open Questions

None — every decision above is settled by the specs.
