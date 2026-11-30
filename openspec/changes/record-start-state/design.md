# Design

## Context

See proposal.md — Why. The current state:

- `wake()` in `remote/lambda/start/index.ts` takes the per-environment lock, calls `wakeLocked()`, and releases the lock in a `finally`. The lock is held for the whole poll (launch → running → agent → daemon → health), so a read while a start is booting sees `starting`.
- A start that replies retryable — no capacity, seeding, terminal state, stopped-under-start, deadline — releases the lock in the `finally` before the reply goes out. A client reading during the wait window therefore sees no lock and no instance: the state read reports `undeployed`, and the dashboard, `fleet metrics` and the second session show the node as idle.
- The status read already reports `starting` + `start_in_progress: true` while the lock is held; the stats read (which the dashboard and `fleet metrics` use) reports only the instance's own state, and does not consult the lock at all.

The wake-lock change's design doc explicitly deferred this: "Showing it would need a record of the last start result, which is a separate feature." This change is that feature.

## Goals / Non-Goals

**Goals:**
- A start in progress is visible to every client, whatever the client that began it: the status and stats reads both report `starting` while a lock is held or a record is fresh.
- The record costs one SSM put per retryable reply and one GetParameter per read — the same cost class as the lock it extends.

**Non-Goals:**
- No change to what the start does: no new locks, no changes to the retry loop, no change to the client.
- No retry countdown on the read: the record carries freshness, not the phase, so the dashboard's tile for a non-action reading shows `starting` and nothing more. A client that ran the start still shows its own phase locally.
- The inventory (the plane's listing) is unchanged: it is about what the plane holds, not what EC2 is carrying right now, and adding a per-node read would widen the listing's latency for every caller.
- The record is not a start log: nothing is kept beyond the one parameter per environment.

## Decisions

**A per-environment SSM parameter as the record.** `/cloud-vm-llm/<env>/start-state`, value JSON `{"state": "starting", "at": <ISO>, "expiresAt": <ISO>}`. This mirrors the wake-lock pattern (an SSM parameter, created/read/deleted through the same grants), adds no infrastructure, and is per environment so one node's start cannot hide another's. Alternatives: reusing the wake-lock parameter (rejected — the lock is about mutual exclusion and must release when the reply goes out; a start waiting between attempts has no lock to hold); a CloudWatch log entry (rejected — write-only, and reading it costs a log query per read); a DynamoDB item (rejected — a table and a construct for one field, for the same race the wake-lock change explicitly accepted).

**The record is written by the start Lambda, in the wrapper, after `wakeLocked()` returns.** The wrapper inspects the reply: a 503 (retryable) writes the record; anything else — ready, boot-failed, or any other non-retryable reply — clears it. This is one place, covers every 503 the wake can return (seeding, no-capacity, no-ami, quota-exceeded, terminal, stopped-under-start, deadline), and cannot miss a reply site. The pre-lock replies (`unconfigured`, `undeployed`) are not recorded: they are errors the caller should fix, not a wait, and they must not touch a record another client's start left behind. An unexpected error that propagates out of `wakeLocked()` is not a reply at all, so it writes and clears nothing: the record in the store belongs to an earlier attempt of another client — this start wrote none — and it describes that client's wait, so it survives the error. The write and the delete are best-effort: a failure is logged and the reply is unaffected (the read treats an unreadable record as no record).

**Freshness is the record's own expiry, not a fixed TTL.** `expiresAt = at + retry_after_seconds + 60 s` grace. The client waits exactly the retry time before its next attempt; the grace covers the reply's journey. A start that dies before its reply is therefore not reported as in progress for longer than the wait it named — the same shape as the lock's own expiry. Alternative: a fixed TTL (rejected — it would claim a start is in progress for minutes after the wait it named has elapsed).

**The reads consult `wakeLockHeld() || recordFresh()`.** The status branch and the stats not-running branch both take the record's freshness as a second source of "a start is in progress", with the same failure handling as the lock (a read failure is logged and treated as absent — a state read must not fail over it). State is `starting` while a start is in progress and the instance is absent, stopped or still pending; otherwise the instance's own state. The status reply carries `start_in_progress: true` in every reply while a start is in progress, as it does today under the lock. The stats reply reports the same state (`starting`) and no new flag — the metrics reply is the state plus the figures, and the flag's audience is the status contract.

**The ready path clears the record.** The ready reply (200) is the one non-503 the wake can return on success; clearing the record there means a finished start is never reported as in progress even if the record was written by an earlier attempt of the same start and is still fresh (the re-wake path can return ready within seconds of the record's expiry). The clear needs `ssm:DeleteParameter` on the record parameter — one new grant on the start Lambda, beside the wake-lock grant, mirroring it.

**Undeploy clears the record too.** The undeploy teardown deletes the wake-lock and the deploy-config; the record is the same kind of per-node SSM state and goes with them, so a destroyed node is never reported as starting. The stop Lambda's undeploy grant gains the record parameter.

**The dashboard's health tier maps `starting` to attention.** The tile is a status, not a serving state: a node with a start in progress is yellow (working on something), never the faded grey of not serving, and never green (nothing is serving). The action-in-flight branch already reads attention; this extends the same tier to the settled-answer branch.

## Risks / Trade-offs

- **A stale record hides a failed start.** Bounded: the record expires at the end of the wait it named plus a grace, so at most a few minutes of a false `starting` — the same bound the wake-lock expiry gives. → Mitigation: the ready path clears the record; the expiry is short.
- **A record survives a stop or sweep.** The instance may be stopped mid-wait by the idle sweep; the state read still reports `starting` until the record expires, and the sweep stops the instance regardless. → Mitigation: the record is per-environment and bounded; a stale record is at worst a few minutes of an honest "a start was in progress". The stop Lambda's undeploy clears the record, but a plain stop does not — the record expires on its own.
- **The record hides a genuinely idle node if the start dies in the grace window.** Bounded by the grace; a `starting` state for a few seconds after the wait named has elapsed. → Mitigation: 60 s grace, short of any polling cadence the client would act on.
- **Two clients racing to write the record.** The record is not a lock and needs no compare-and-set; the last writer wins, and every writer writes the same shape. → Mitigation: none needed beyond the expiry.

## Migration Plan

Deploying the stack (or `spinloop cloud bootstrap`) grants the start Lambda `ssm:DeleteParameter` on the record parameter and the stop Lambda the same. Until a plane is redeployed, the new code simply writes and reads the record through the grants that already exist (the start Lambda can PutParameter; the reads can GetParameter) — the only new grant is the delete, and a delete failure is logged and ignored, so an ungranted plane degrades to the record expiring on its own: a start waiting for capacity is then reported as `starting` until the record expires, and not cleared on ready. No CLI or config change; a CLI deployed before this change reads the record's absence as today (`undeployed`).

## Open Questions

None — every decision above is settled by the specs.
