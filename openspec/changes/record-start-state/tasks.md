# Tasks

## 1. Shared record module

- [x] 1.1 Add `remote/lambda/shared/start-state.ts`: `startStateParam(env)`, `recordStart(env, retryAfterSeconds)` (writes `{state: "starting", at, expiresAt}` via PutParameter, best-effort), `recordFresh(env)` (reads and reports `expiresAt > now`, failing soft), and `clearStartRecord(env)` (best-effort delete). Verify with a new `remote/test/start-state.test.ts` covering the write, the freshness judgement, the read-failure case and the delete.

## 2. Start Lambda records the start

- [x] 2.1 In `remote/lambda/start/index.ts`, after `wakeLocked()` returns in `wake()`, inspect the reply: a 503 writes the record with the reply's `retry_after_seconds` (plus a grace); anything else clears the record. Verify with tests in `remote/test/wake-lock-start.test.ts` (and the existing start tests) that a retryable reply leaves a fresh record, that ready clears it, and that a non-retryable failure clears it.
- [x] 2.2 In the status branch, `starting` is `wakeLockHeld(env) || recordFresh(env)`, so a start waiting between attempts reports `starting` + `start_in_progress: true`. Verify with tests that a fresh record reports `starting` (instance absent, stopped, pending), a stale record does not, an unreadable record does not fail the read, and an unreadable lock still does not fail the read.

## 3. Stats Lambda reports the recorded start

- [x] 3.1 In `remote/lambda/stats/index.ts`, the not-running branch takes the record as a second source of "a start is in progress" and reports `starting` when a start is in progress and the instance is absent, stopped or pending. Verify with tests in `remote/test/stats.test.ts` (or a sibling) that a fresh record reports `starting`, a stale record does not, and a running instance still reports `running`.

## 4. Undeploy clears the record

- [x] 4.1 In `remote/lambda/stop/index.ts`, the undeploy path deletes the start-state record beside the wake-lock (dry run reports it, real run deletes it). Verify with a test in `remote/test/undeploy.test.ts` that the released list includes the record and that nothing is deleted on a dry run.

## 5. CDK grants and stack

- [x] 5.1 In `remote/lib/llm-stack.ts`, grant the start Lambda `ssm:DeleteParameter` on `/cloud-vm-llm/*/start-state` and the stop Lambda the same (undeploy). Verify with the stack tests (`remote/test/stack.test.ts`) and a `pnpm test` run.

## 6. Dashboard health tier

- [x] 6.1 In `cmd/spinloop/dashboard_render.go`, `dashHealthTierFor` maps a `starting` state to attention (yellow). Verify with a test in `cmd/spinloop/dashboard_render_test.go` or `fleet_dashboard_test.go` that a `starting` reading reads attention with no action in flight.

## 7. Documentation

- [x] 7.1 Update `docs/commands/cloud.md` (the "While a start is under way" paragraph: a start waiting for capacity is now shown, not hidden), `docs/maintainer/internals.md` (the lock paragraph: the record and its expiry) and `docs/troubleshooting.md` if it claims capacity-waiting starts are not shown. Verify by reading the changed sections.
- [x] 7.2 Run the full suites: `pnpm test` (remote) and `go test ./... -cover` (Go), with the docs updated. Verify both pass with coverage >= 80%.
