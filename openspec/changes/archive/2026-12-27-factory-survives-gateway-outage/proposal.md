# Proposal

## Why

Today any gateway blip kills the factory: the run's loop health-checks the
gateway on every pass, and the first failure that isn't the operator's
interrupt stops every agent, re-queues their items, and exits the command
non-zero. A gateway restart, a brief network hiccup, or a scale-to-zero
cloud gateway cold-starting therefore stops a long-running backlog until an
operator notices and restarts it — and every item whose agent died mid-blip
stands `failed`, needing a manual retry each. The factory is the least
durable part of a fleet that is otherwise built to wake and recover.

## What Changes

- A gateway that stops answering mid-run **degrades** the run instead of
  ending it: the run keeps working (reaping, re-reading the items file,
  serving the work list API) but admits no new agents while the gateway is
  down, and resumes admission by itself when the gateway answers again.
- Agents already in flight when the gateway goes down are **left running**:
  harnesses retry connection errors themselves, and a quick recovery is
  invisible to them.
- An item whose agent ends in error **while the gateway is known down**
  returns to the backlog instead of being recorded `failed` — the outage is
  the environment's fault, not the item's. Workflow items keep their step
  progress, as every other return to the backlog does.
- The run waits for the gateway **indefinitely by default**; a new
  `--gateway-patience` flag (and factory.yaml `gateway-patience:`) bounds
  the wait, after which the run ends the way it ends today — agents
  stopped, items back in the backlog, exit non-zero — naming the gateway
  and how long it was silent.
- Degradation is **visible**: the run logs the outage's start and recovery,
  and the work list API's `/health` reports the gateway's state and how
  long it has been down.
- Startup is fault tolerant too: where the gateway never answers at
  startup, the command logs a **warning** naming the gateway and what the
  check answered, still prints its banner and serves the work list API, and
  waits degraded like any other outage — the same patience bound applies,
  so a declared patience can end even a never-started run.

## Capabilities

### New Capabilities

_None — this change modifies the existing factory capability._

### Modified Capabilities

- `fleet-factory`:
  - REMOVED "A gateway that stops answering ends the run" — replaced by
    "A gateway outage degrades the run" (pause admission, keep running,
    auto-resume, patience bound, health-endpoint visibility).
  - ADDED "An item that ends in error while the gateway is down returns to
    the backlog" — the outage-blamed failure is not the item's failure.
  - MODIFIED "It SHALL authenticate to the gateway with" and "A" — their
    unreachable-gateway scenarios now warn and wait degraded instead of
    stopping the command at startup.

## Impact

- `internal/factory/worklist.go` — the `run` loop's health-check branch
  (degraded state, patience deadline), `finish`/`finishStepLocked`
  (outage-blamed re-queue, reusing `backToBacklogLocked`).
- `internal/factory/run.go` — `Config.GatewayPatience`.
- `internal/factory/factoryconfig.go` — factory.yaml `gateway-patience`.
- `internal/factory/api.go` — `/health` carries the gateway's state.
- `cmd/spinloop/factory.go` — `--gateway-patience` flag, resolved over the
  file's field like `--concurrency`; the command's long help says the run
  degrades rather than ends.
- Tests — the two that pin today's exit (`internal/factory/factory_test.go`
  ~1314, `internal/factory/integration_test.go` ~322) invert to survival;
  new coverage for the degraded round trip, re-queue attribution, and the
  patience bound.
- Docs — `docs/commands/factory.md` (the gateway contract and health
  endpoint), and the flag reference.
