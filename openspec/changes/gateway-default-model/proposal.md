# Proposal

## Why

A gateway refuses every completion request that carries no `model` field, so a
client that speaks plain OpenAI against the gateway — an agent configured with
just a URL and a token, or a script that never names a model — cannot be
answered without first learning the fleet's model names. A fleet already
declares fleet-wide behaviour (`wake`, `prefer`, `concurrency`); which model
answers a model-less request is the same kind of fleet property, and it is
missing.

## What Changes

- A fleet file's `gateway` section MAY declare `defaultModel`, the model a
  completion request is answered with when it names none.
- `spinloop gateway` gains `--default-model`, which overrides the file's
  declaration. The same rule serves the Lambda-hosted gateway: the flag when
  given, the baked-in fleet file's section otherwise.
- With a default model in force, a completion request naming no model is
  routed to it exactly as if it had named it — selection, waking, and the
  bounded wait all behave identically — and the forwarded body's `model` field
  is filled with the default (the one carve-out from the body reaching the
  engine unmodified). A request naming a model is unaffected.
- With no default declared anywhere, a request naming no model is still
  refused, unchanged.
- A launch routed through a fleet whose `gateway` section names a
  `defaultModel` sets the harness's default model to it, so the agent runs
  against it out of the box — when the gateway reports the model among the
  ones it lists. A default the gateway does not report warns and leaves the
  launch as it is today.

## Capabilities

### New Capabilities

(none)

### Modified Capabilities

- `fleet-config`: the `gateway` section gains an optional `defaultModel`
  field — a declaration the file makes about how its gateway answers a request
  that names no model.
- `fleet-gateway`: the gateway gains a default model — resolved from
  `--default-model` over the fleet file's section — that answers a completion
  request naming no model; the body-reach rule gains the model-fill carve-out.
- `fleet-routing`: a launch routed at a fleet's gateway sets the harness's
  default model from the section's `defaultModel` where the gateway reports
  it, instead of leaving no default model set.

## Impact

- `internal/fleet`: `GatewayConfig` gains `DefaultModel`; `Choice` carries it
  to the launch path (`GatewayDefaultModel`).
- `internal/gateway`: `Options` gains `DefaultModel`; the completion handler
  applies it and fills the model field; the Lambda host takes it through.
- `cmd/spinloop`: the `--default-model` flag on `spinloop gateway` (foreground
  and Lambda paths); the launch path sets the selection's default model from
  the gateway's report.
- `internal/spinloop`: `Selection` gains an apply-time `DefaultModel` field,
  set the way `DiscoveredModels` is — never parsed from a Spinloop.
- `internal/harness`: the opencode, Pi and lucinate adapters consume the
  selection's default model for a gateway-routed launch.
- Docs: `docs/fleet-file.md`, `docs/commands/gateway.md`,
  `docs/http-api.md`.
- No breaking change: a file that declares no `defaultModel` and a gateway
  started without `--default-model` behave exactly as they do today.