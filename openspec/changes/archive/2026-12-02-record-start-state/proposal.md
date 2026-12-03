# Proposal

## Why

A CLI session that starts a cloud node shows the node's start state — the spinner, the verb and the phase — while a different session, even on another machine, shows the node as `undeployed` or `idle`. The control plane knows the truth (it refused the attempt, is polling a boot, or is waiting on a seed), but a start that replies retryable — e.g. no capacity in any zone, or the weights still seeding — holds no lock between attempts, so the state read reports nothing. The state is then only what the one session that ran the start happens to know, and the dashboard, `fleet status` and `fleet metrics` disagree with each other and with `spinloop status` (issue #309).

The same gap shows up a step further: the retry loop itself lives in the CLI session. If that session is terminated — Ctrl+C, a dropped network, a laptop closing — the control plane is left holding a record and no retry schedule, and the start silently stops. The node is left untracked and nothing finishes the start.

## What Changes

- The start Lambda records the start's state — the phase, the nominal retry time and the seed id — before every retryable reply, and refreshes it while the start works, so the environment is reported as `starting` (or `stopping`) to every client while the start runs, not only to the client that began it. The record is the control plane's lifecycle record: every read of a node's state consults it.
- The control plane owns the retry loop. A retryable reply schedules a one-shot re-invocation of the start Lambda at the reply's retry time (EventBridge Scheduler), so the start continues and retries after the CLI session that began it is gone. The scheduled invocation re-checks the record before waking and is a no-op when the start was aborted or finished.
- An abort cancels a pending start: it clears the record, deletes the pending retry schedule, and a running start exits on its next poll. A launched instance is left running — the abort is not a stop — and the idle sweep stops it later. The abort is the escape hatch for a hung start: a stop is refused while a start is in flight, and a start is refused while a stop is in flight, so the abort is how you get out of either.
- Stop/pause get the same lifecycle record and the same arbitration: the stop Lambda writes the record at the start of the stop, clears it when the stop returns, and refuses a stop while a start is in flight. The start Lambda refuses a start while a stop is in flight. A start and a stop are never in flight together.
- A second CLI session does not start the node: `cloud start` for a node already starting reports the start's current phase once and exits; the dashboard does not offer the start key for an already-starting node and renders the phase from the state reply, not from a local phase machine.
- The status and stats reads carry the record's phase, retry time and seed id, so every client sees the same situation the triggering session sees.
- The `endpoint-lifecycle`, `remote-stats` and `fleet-client` specs are updated to match: the "a start waiting for capacity is not in progress" rule is retired, and the "a stop during a start ends the start" rule is replaced by symmetric arbitration with the abort as the escape hatch.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `endpoint-lifecycle`: "Status shows a start in progress" — the state carries the record's phase; the record is refreshed throughout the start; a start continues via a scheduled one-shot; a start can be aborted; a start and a stop are never in flight together.
- `remote-stats`: the stats reply reports the recorded start state and its phase.
- `fleet-client`: the dashboard renders the start's phase from the state reply; start is not offered for an already-starting node; abort is a real cancellation of the start.

## Impact

- `remote/lambda/shared/start-state.ts`: the record gains the phase, retry time, seed id and action; a new module (or the same one) holds the retry-schedule naming and creation.
- `remote/lambda/start/index.ts`: the wake writes the record at the start of the work, the wrapper writes it on every retryable reply (and schedules the retry), the loops check the record each iteration and exit when it is gone, the trigger refuses a start while a stop is in flight, and an `?action=abort` path cancels the start.
- `remote/lambda/stop/index.ts`: the stop writes the record at the start of the stop, clears it when the stop returns, refuses a stop while a start is in flight, and the undeploy clears the record as today.
- `remote/lambda/stats/index.ts`: the not-running branch reports the record's phase alongside the state.
- `remote/lib/llm-stack.ts`: the start Lambda gains `scheduler:CreateSchedule`/`DeleteSchedule` on the schedule group (beside the wake-lock grant) and the stop Lambda the record grant.
- `internal/cloud/cloud.go`: the start triggers the wake and, on a retryable reply, polls the status; the second session reports the start's phase once and exits; abort is a real cancellation.
- `cmd/spinloop/cloud.go`, `internal/fleet/cloud_node.go`, `internal/fleet/start_phase.go`, `cmd/spinloop/dashboard_model.go`, `cmd/spinloop/dashboard_render.go`: the CLI and dashboard render the phase from the state reply; the dashboard offers start only for a node with no lifecycle in flight; the abort key cancels the start server-side.
- No new config, no new CLI flags, no new API shapes beyond the record fields carried in the status and stats replies. A control plane deployed before this change reports no record and no phases, exactly as it does today; nothing fails.
