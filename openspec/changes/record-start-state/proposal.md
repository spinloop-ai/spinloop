# Proposal

## Why

A CLI session that starts a cloud node shows the node's start state — the spinner, the verb and the phase — while a different session, even on another machine, shows the node as `undeployed`. The control plane knows the truth (it refused the attempt, is polling a boot, or is waiting on a seed), but a start that replies retryable — e.g. no capacity in any zone, or the weights still seeding — holds no lock between attempts, so the state read reports nothing. The state is then only what the one session that ran the start happens to know, and the dashboard, `fleet status` and `fleet metrics` disagree with each other and with `spinloop status` (issue #309).

## What Changes

- The start Lambda records a start's state before every retryable reply, so the environment is reported as `starting` to every client while the start waits to retry, not only to the client that began it.
- A start that finishes clears its record. A record whose freshness has passed is treated as absent.
- The status and stats reads consult the record in addition to the lock: while a start is in progress (lock held or record fresh) and the instance is absent, stopped or pending, the reported state is `starting` and the status reply carries `start_in_progress: true`; otherwise the state is the instance's own.
- The dashboard's health tier treats a `starting` node as attention (yellow), not healthy.
- The `endpoint-lifecycle`, `remote-stats` and `fleet-client` specs are updated to match; the "a start waiting for capacity is not in progress" rule is retired.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `endpoint-lifecycle`: "Status shows a start in progress" — a start in progress is shown from the record as well as the lock, so a start waiting between attempts is reported as in progress.
- `remote-stats`: the stats reply reports the environment's `starting` state while a start is in progress.
- `fleet-client`: the dashboard's health tier treats a `starting` node as attention.

## Impact

- `remote/lambda/start/index.ts`: the wake's retryable replies record the start's state; the ready path clears it.
- `remote/lambda/stats/index.ts`: reports the recorded start state on the not-running branch.
- `remote/lambda/shared/`: a small new module holds the record (read/write/clear), mirroring `wake-lock.ts`.
- `remote/lib/llm-stack.ts`: the start Lambda gains `ssm:DeleteParameter` on the start-state parameter (the record is cleared on ready).
- `cmd/spinloop/dashboard_render.go`: the health tier maps `starting` to attention.
- No change to the CLI's commands, config, or the Go client's rendering: the state string already flows through the existing paths.
- No CLI, config or API shape change. A control plane deployed before this change reports no record and no `starting` state for capacity-waiting starts, exactly as it does today; nothing fails.
