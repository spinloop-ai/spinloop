# Tasks

## 1. Degraded state on the work list

- [ ] 1.1 Add `gatewayDownSince time.Time` (zero = healthy) to `WorkList`
  in `internal/factory/worklist.go`, and a `GatewayState() (bool,
  time.Time)` accessor under `mu` for the API.
- [ ] 1.2 Rework `WorkList.run`'s per-pass health branch: on failure with
  `ctx` alive, enter degraded on first entry (set the field, log one Warn
  naming the gateway and the check error), skip `pass()` for the tick, and
  keep `reap`/`consumeAborts`/`refreshItems`/`save` running; on success
  while degraded, clear the field and log one Info with the outage
  duration. The pre-first-pass check enters the same degraded path on
  failure (Warn naming the gateway and the check error) instead of
  returning an error — the banner and API still start, nothing is admitted.
- [ ] 1.3 Update the doc comments that promise the old contract: `run`'s,
  `WorkList.run`'s, `Health.Healthy`'s and `GatewayHealth`'s in
  `internal/factory/gateway.go`, and `Run`'s in `internal/factory/run.go`
  (which names the gateway in failures — it now names patience expiry).

## 2. Outage-blamed failures return to the backlog

- [ ] 2.1 In `finish`, when the child ended in error and
  `gatewayDownSince` is set: delete the plain item's record (backlog) and
  note `gateway down, back in the backlog` in its log instead of recording
  `failed`.
- [ ] 2.2 In `finishStepLocked`, under the same condition route through
  `backToBacklogLocked` so the step returns to pending with completed steps
  standing, note the outage, and keep the log assembly rewrite on that
  path.

## 3. Patience: the run's bound on an outage

- [ ] 3.1 Add `GatewayPatience time.Duration` to `factory.Config`
  (`internal/factory/run.go`); zero waits forever. Thread it into
  `WorkList.run`; on a tick while degraded — including a run degraded from
  startup — if patience is declared and elapsed since `gatewayDownSince`
  exceeds it, `shutdown()` and return the error naming the gateway and the
  silence duration.
- [ ] 3.2 Add scalar `gateway-patience` to `FactoryConfig` in
  `internal/factory/factoryconfig.go`, parsed as a
  `time.ParseDuration` and refused by name at `LoadFactoryConfig` when it
  does not parse.
- [ ] 3.3 Add `--gateway-patience` to `factoryCmd` in
  `cmd/spinloop/factory.go` with a `resolveGatewayPatience` resolving flag
  over file the way `resolveConcurrency` does, and pass the result into
  `factory.Config`.

## 4. Degradation visible from outside

- [ ] 4.1 Extend `handleHealth` in `internal/factory/api.go` with the
  additive fields: `"gateway":"ok"`, or `"gateway":"down"` plus
  `"gatewayDownSince"` RFC 3339, read via `GatewayState()`.

## 5. Say it in help and docs

- [ ] 5.1 Rewrite the factory command's long help in
  `cmd/spinloop/factory.go` — a gateway that does not answer, at startup or
  mid-run, degrades the run with a warning (admission pauses, agents ride
  it out, recovery is automatic) unless `--gateway-patience` bounds the
  wait.
- [ ] 5.2 Update `docs/commands/factory.md` — the gateway contract around
  line 623, the startup behaviour, the `/health` payload, and the new
  flag/factory.yaml field — and check `docs/guides/work-items.md` for the
  same claim.

## 6. Tests

- [ ] 6.1 Invert the exit-pinning tests: `internal/factory/factory_test.go`
  (~1314) and `internal/factory/integration_test.go` (~322) now assert the
  run survives, pauses admission while down, and resumes after recovery;
  also invert any test pinning the startup unreachable-gateway exit.
- [ ] 6.2 New loop tests: blip then recovery admits again with no exit;
  in-flight agents are not stopped by the outage; patience expiry ends the
  run naming gateway and duration; no patience never ends; startup against
  a silent gateway logs the warning, serves the API with the backlog
  waiting, admits once the gateway answers, and ends non-zero on patience
  expiry.
- [ ] 6.3 New attribution tests: plain item ending in error while degraded
  shows backlog with its note; workflow step degraded-death keeps completed
  steps and resumes at the step; an error while healthy still records
  `failed`.
- [ ] 6.4 Config tests: `gateway-patience` parses, refuses junk naming the
  field, and the flag outranks the file; `/health` payload test for both
  gateway states.

## 7. Verify

- [ ] 7.1 `go build ./... && go vet ./... && go test ./... -cover` green
  with coverage at or above 80%; `gofmt -w` clean.
- [ ] 7.2 `openspec validate factory-survives-gateway-outage --strict`
  clean.
