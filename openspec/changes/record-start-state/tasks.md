# Tasks

## 1. Shared record module

- [x] 1.1 Extend `remote/lambda/shared/start-state.ts`: the record becomes `{action, state, at, retryAfterSeconds, seedId, expiresAt}` — `recordStart(env, action, state, retryAfterSeconds, seedId)` writes it (PutParameter, best-effort), `recordFresh(env)` reads it and reports `expiresAt > now` (failing soft), `recordStartInProgress(env)` reports a fresh record naming a start, `clearStartRecord(env)` deletes it. Add the retry-schedule naming and creation helpers: `startRetryScheduleName(env)` → `retry-<hash>-start`, `scheduleStartRetry(env, retryAfterSeconds)` and `deleteStartRetry(env)` — the name deliberately does not match the user-schedule prefix `e-<hash>-`, so the schedule reconciler leaves it alone. Verify with a new `remote/test/start-state.test.ts` covering the write, the freshness judgement, the action/state/seed id carried through, the read-failure case and the delete.

## 2. Start Lambda owns the lifecycle

- [x] 2.1 In `remote/lambda/start/index.ts`, the trigger (`POST`): reads the deploy config (503 unconfigured), finds the EIP/security group (503 undeployed), refuses a start while a stop is in flight (record fresh naming a stop → 503 naming the stop), writes the record at the start of the work, takes the wake lock, runs `wakeLocked()`, releases the lock in the `finally`, returns the wake's reply. Verify with tests that a start in flight is reported and a stop in flight refuses the start.
- [x] 2.2 In the wake's retryable paths, the wrapper refreshes the record (phase + nominal retry time + seed id), schedules the one-shot retry at the reply's retry time, and deletes the schedule when the start finishes or is aborted. The ready and non-retryable paths clear the record and delete the schedule. Verify with tests in `remote/test/wake-lock-start.test.ts` that a retryable reply leaves a fresh record and a schedule, ready clears both, and a non-retryable failure clears both.
- [x] 2.3 In `remote/lambda/start/index.ts`, the polling loops check the record each iteration; a record gone — aborted or cleared — ends the wake promptly with a reply naming the abort. Verify with a test that a running wake sees a deleted record and exits.
- [x] 2.4 In `remote/lambda/start/index.ts`, the `?action=abort` path: deletes the record and the pending retry schedule, answers `200 {state: 'aborted'}`; a record absent, stale or naming a stop answers `200 {state: 'ignored'}` and drives nothing. Verify with tests.
- [x] 2.5 In `remote/lambda/start/index.ts`, a scheduled invocation (`source: 'spinloop.start-retry'`) routes to a retry path that re-checks the record first — a fresh start-naming record continues the wake, anything else is a no-op — and calls the same `wake()` the on-demand trigger calls. Verify with tests.

## 3. Stop Lambda records and refuses

- [x] 3.1 In `remote/lambda/stop/index.ts`, the stop writes the record at the start of the stop (`stop`, `stopping`, expiry ≈ now + 120 s) and clears it when the stop returns; it refuses a stop while a start is in flight (record fresh naming a start → 503 naming the start). Verify with tests in `remote/test/undeploy.test.ts` and the stop tests.
- [x] 3.2 Undeploy deletes the record beside the lock as today. Verify with the undeploy test.

## 4. Stats and status carry the record

- [x] 4.1 In `remote/lambda/stats/index.ts`, the not-running branch reports `starting`/`stopping` and carries the record's phase, nominal retry time and seed id. Verify with tests in `remote/test/stats.test.ts`.
- [x] 4.2 In `remote/lambda/start/index.ts` (the status branch) and the stats reply, the record's fields are carried alongside the existing `start_in_progress` flag, which stays true while a start is in progress (lock held or record fresh naming a start) and false otherwise. Verify with tests.

## 5. CDK grants

- [x] 5.1 In `remote/lib/llm-stack.ts`, grant the start Lambda `scheduler:CreateSchedule` and `scheduler:DeleteSchedule` on the schedule group, beside the wake-lock grant; the stop Lambda keeps the record grant. Verify with `remote/test/stack.test.ts` and a `pnpm test` run.

## 6. CLI and dashboard

- [x] 6.1 In `internal/cloud/cloud.go`, `Start` triggers the wake once; on a retryable reply it polls the status, rendering the phase the record names ("waiting for capacity — retrying in N"), until ready or the user gives up. A second session's `cloud start` is refused by the trigger (503); it reads the status and reports the phase once and exits. Abort is a real cancellation (`?action=abort`). Verify with Go tests in `internal/cloud/cloud_test.go` (or sibling).
- [x] 6.2 In `cmd/spinloop/cloud.go`, `cloud start` renders the outcome from the trigger reply, then polls the status; a second session reports the phase once and exits.
- [x] 6.3 In `internal/fleet/cloud_node.go` and `internal/fleet/start_phase.go`, the cloud node's start uses the trigger+poll model; the dashboard phase renders from the status reply rather than a local phase machine. Verify with Go tests.
- [x] 6.4 In `cmd/spinloop/dashboard_model.go` and `cmd/spinloop/dashboard_render.go`, the phase renders from the last status reply; the abort key calls the real abort action; `startOffered()` hides start for an already-starting node; the abort key is offered for a recorded start too. Verify with tests in `cmd/spinloop/dashboard_test.go` (or sibling).
- [x] 6.5 In `internal/fleet/wake.go`, the fleet wake path uses the same trigger+poll model. Verify with tests.

## 7. Documentation

- [x] 7.1 Update `docs/commands/cloud.md`, `docs/maintainer/internals.md`, `docs/commands/fleet.md` and `docs/troubleshooting.md` to describe the lifecycle record, the scheduled retry, the abort, the symmetric arbitration and the stop record. Verify by reading the changed sections.
- [x] 7.2 Run the full suites: `pnpm test` (remote) and `go test ./... -cover` (Go), with the docs updated. Verify both pass with coverage >= 80%.

## 8. Code-review fixes

- [x] 8.1 The wake's catch block clears the record only when it names a start — the wake's own write at the top of the try overwrote whatever was there, so a record naming a start is this start's; a record naming a stop is another client's stop and survives. Verify with tests in `remote/test/wake-lock-start.test.ts`.
- [x] 8.2 The retention deadline the trigger carries rides the record (the one durable carrier the scheduled retry reads back) and the retry re-applies it, so a `--keep` survives the retry the trigger alone started. Verify with a scheduled-retry test asserting the tag and the reply.
- [x] 8.3 The record's time written is carried through the status and stats replies and through the Go `Lifecycle`, so a recorded wait counts down from the deadline the record was written against rather than from the moment a client renders it; the dashboard's repaint chain runs while a recorded action is in flight. Verify with tests in `internal/fleet`, `internal/cloud` and `cmd/spinloop`.
- [x] 8.4 The status-poll transition rule reports a phase change when the nominal retry time moves, not only when the state or seed id moves. Verify with a Go test in `internal/cloud`.
- [x] 8.5 The local-start abort test asserts the real control-plane abort the returned command drives. Verify by reading the test.
- [x] 8.6 The fleet wake's already-running classification is deliberate: only the daemon's 409 and the control plane's held-lock refusal are joined — a lock-error refusal is not a start and is refused, not joined. Verify with tests in `internal/fleet`.
- [x] 8.7 The wake's catch block clears only a record this wake actually wrote — a best-effort record that did not land leaves the store holding a record that is not this start's to clear — and re-reads the record before deleting, comparing its time written, to narrow a stop landing in the gap. Verify with tests in `remote/test/wake-lock-start.test.ts`.
- [x] 8.8 The CLI's recorded countdown anchors to the record's time written: `cloud.Phase` carries the record's time and the pre-lock refusal and status-poll branches both report it, so a wait counts down from the deadline the record was written against in `spinloop cloud start` as well as in the dashboard. Verify with a Go test in `internal/cloud`.
- [x] 8.9 The lifecycle record's time written rides the status Lambda's replies, the metrics path's `Lifecycle` and the record-in-flight repaint chain, with tests covering each: the status reply carries `lifecycle_at`, the Go `MetricsCall` maps it, and a refresh landing a record while the chain runs starts no second chain.
