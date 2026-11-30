# Design

## Context

See proposal.md — Why. The gateway lists models as ids only today:
`handleModels` in `internal/gateway` reads each node's facts, builds the
list, and writes a plain OpenAI-shaped response. A launch routed at the
gateway then applies that list to the harness with no limits, and the
harness shows each model with its own schema default. The gateway knows the
size it serves — the running node's own facts, or the deploy config a stopped
node would start with — but the reply path drops it.

## Goals / Non-Goals

**Goals:**
- Every model the gateway lists carries the context size the gateway knows for
  it, in the same reply.
- A gateway-routed launch configures the harness's model list with each
  reported model's context and output limits.
- The daemon's status/metrics replies and the cloud node's status/stats
  replies carry the context size they already have in hand, so the gateway —
  and any other reader — can report it.

**Non-Goals:**
- Changing what the engine serves (the engine's context size is fixed at
  deploy time; nothing here resizes it).
- A new field on the harness's provider blocks beyond the model list (a
  single-model launch keeps today's behaviour).
- Live-deployment verification is a separate step, not part of this change's
  implementation.

## Decisions

- **Carry the context size in the stats and status replies, not by re-reading
  the source.** The daemon already holds the deploy config when it reports
  status, and the stats/start Lambdas already read the stored deploy config;
  threading the size through those replies keeps one source of truth per
  node. Alternative considered: the gateway re-reading each node's source or
  re-fetching each cloud node's config on every models request — rejected,
  it duplicates the read and the latency.

- **One field on the wire: `contextSize` on the models reply, and a typed
  `Discovery` on the Go side.** The OpenAI list shape has no home for a
  per-model limit, so the context size rides alongside the id on the item
  (an extra field, which OpenAI-compatible clients ignore). The Go side
  changes `DiscoveredModels []string` to a typed slice carrying the id and
  the context size, so the harness apply can write the limit where it knows
  it. Alternative considered: a second endpoint — rejected, the launch
  already fetches `/v1/models`, a second call is a second failure mode.

- **Output limit derived from the context, never stored.** The output limit
  is derived from the model's context the same way the Spinloop apply derives
  it (`contextsize.DefaultOutput`), so a model configured from the gateway
  carries the same ratio as one configured from a Spinloop. The Spinloop
  `OUTPUT` value remains authoritative where a Spinloop declares one.

- **A running node's size comes from its own facts; a stopped wakeable
  node's from the config it would start with.** This matches the existing
  naming rule (a running node contributes only what it reports) and keeps
  the gateway's reply a faithful read of the fleet, not a re-derivation.

## Risks / Trade-offs

- [The stats/start Lambdas change] → The change is confined to the two
  Lambdas and their tests; the deploy is additive (a new field in the reply)
  and old replies remain valid.
- [A client parsing `/v1/models` strictly] → An extra field on a list item is
  ignored by OpenAI-compatible clients; the shape is unchanged.
- [A gateway that cannot see a node's size] → The model is listed unlimited,
  the same terms it is today; the launch warns and continues, matching the
  existing unreachable-gateway behaviour.
- [Output derived from a context size that is itself an estimate] → The
  derivation is the same one the Spinloop apply uses; it is a conservative
  default, not a stored fact, and the harness's own default remains the
  fallback where nothing is reported.

## Migration Plan

- The daemon and gateway are built from this tree; the CDK change is applied
  with the redeploy step. Rollback is the previous binary and previous
  Lambdas; the new field is additive, so an old gateway still parses an old
  reply and a new one ignores nothing an old reply could carry.

## Open Questions

None.
