# Proposal

## Why

A launch routed at a fleet's gateway configures the harness with the gateway's
model list — ids only. The harness writes each model with no context limit, so
the harness shows the model with its own schema default (a large context window)
rather than the window the engine actually serves: a harness picking the model
fills the context, the engine — which was deployed with a smaller window —
cannot fit the request, and the agent can neither proceed nor compact. The
gateway knows each model's context size (the running node's own facts, or the
deploy config a stopped node would start with) but never reports it.

## What Changes

- The gateway's `GET /v1/models` SHALL carry each model's context size —
  alongside the id — where the gateway knows it: the running node's reported
  size, or the deploy config a stopped wakeable node would start with.
- The daemon's status and metrics replies, and a cloud node's status and stats
  replies, SHALL carry the context size the engine was started with / the
  stored deploy config recorded, so the gateway and any other reader can
  report it.
- A launch routed at a gateway SHALL configure the harness's model list with
  each model's context and output limits taken from the gateway's report —
  the output limit derived from the model's context the same way the Spinloop
  apply derives it — instead of leaving each model unlimited.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `fleet-gateway`: the models list carries each model's context size where the
  gateway knows it.
- `daemon-api`: the status and metrics replies carry the context size the
  engine was started with.
- `remote-node`: a cloud node's status and metrics replies carry the context
  size the stored deploy config recorded.
- `fleet-routing`: a gateway-routed launch configures the harness's models
  with the context and output limits the gateway reports.

## Impact

- `internal/gateway`, `internal/daemon`, `internal/fleet`, `internal/metrics`,
  `internal/cloud`, `internal/harness`, `internal/spinloop`, `cmd/spinloop`:
  new fields and their mappings; the models response gains a field; the
  gateway-launch apply writes limits.
- `remote/lambda/stats` and `remote/lambda/start`: the stats and status
  replies carry the stored deploy config's `contextSize` (a small CDK change,
  no resource or permission changes).
- Tests, the fleet-gateway spec, the daemon-api and remote-node specs, and the
  fleet-routing spec.
