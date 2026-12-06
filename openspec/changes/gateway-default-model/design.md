# Design

## Context

See proposal.md — Why. The pieces the design hangs off, as they are today:

- `fleet.GatewayConfig` (the file's `gateway:` section) carries `url`,
  `tokenEnv` and `name`; `GatewaySection()` returns it with the token variable
  defaulted. The section is read both by the gateway that serves the file
  (`buildGatewayHandler`) and by the launch path (`routeThroughFleet` builds
  a `fleet.Choice` with `Gateway: true`, carrying `GatewayTokenEnv` and
  `Label` off the section).
- `gateway.Handler` refuses a completion whose `model` is empty with `400`
  before any routing; the body is read once (`requestModel`) and forwarded
  byte-for-byte.
- A gateway-routed launch with no model or alias fetches the gateway's
  `GET /v1/models` into `Selection.DiscoveredModels` (an apply-time field,
  never parsed from a Spinloop), and the adapters populate the harness's
  model list from it. `applySelection` passes `setDefaultModel: true`; the
  opencode adapter writes a fully-qualified `provider/model` default when the
  selection names a model, Pi has no persisted default (a note only), and
  lucinate's connection carries one model (`conn.Model` from `modelKey`).

## Goals / Non-Goals

**Goals:**

- One default model, declared in the file's `gateway:` section and
  overridable by `--default-model`, resolved identically on the foreground
  and Lambda-hosted gateways.
- A model-less request answered exactly as if it had named the default —
  same selection, same wake, same bounded wait, same failures — with the
  body's `model` field filled so engines that validate it are satisfied.
- The launch path sets the harness's default model from the section where the
  gateway reports the model, and warns where it does not.

**Non-Goals:**

- The orchestrator, `/v1/fleet` topology, `fleet route`, dashboard, and
  `gateway show` — none of them grow a default-model concept here.
- No per-node default model, no default-model validation beyond "a name the
  gateway lists" at launch time, and no change to what `GET /v1/models` lists.
- No rewrite of the scrambled scenario placement elsewhere in the fleet-gateway
  spec; the MODIFIED deltas carry the existing scenarios verbatim under their
  current requirement names.

## Decisions

### 1. The section carries the declaration; the flag overrides it

`GatewayConfig` gains `DefaultModel string` (`yaml:"defaultModel"`), beside
`url`/`tokenEnv`/`name`. `spinloop gateway` gains `--default-model`; the
resolution — flag when given and non-empty, else the served file's section,
else none — happens where the handler is built (`buildGatewayHandler`), so
the foreground command and `runGatewayLambda` share it, and the handler takes
one resolved `Options.DefaultModel`. This mirrors `Config.Preference(flag)`:
the flag wins, the file is the default. Alternative considered: a top-level
`defaultModel` — rejected, because the launch path already reads the section
as the gateway's description, and a second place to look would mean two
sources to reconcile.

`fleet.Choice` gains `GatewayDefaultModel`, carried off the section in
`routeThroughFleet` the way `GatewayTokenEnv` and `Label` are, so the launch
path needs no second read of the file.

### 2. The handler fills the model field, the one carve-out

`handleCompletion` keeps its shape: after `requestModel`, an empty model with
no default is the existing `400`; an empty model with a default sets
`model = h.defaultModel` and a `defaulted` flag, and the body goes through a
small `fillModelField`: empty body → `{"model": "<default>"}`; a JSON object
→ the `model` key set; the parsed-as-null case → a fresh map. Re-marshalling
is the only alteration — the spec says "nothing else in it altered", which is
semantic, not byte-level, and the routed log line gains a `defaulted` marker
beside model, node and outcome. Alternative considered: refuse model-less
requests still and let clients name the model — rejected, it is the whole
point of the change.

The fill happens only when the default applied; a request naming a model is
untouched, so the byte-for-byte rule stands for every request but the one
class of exception the spec now names.

### 3. The launch path sets the default only from what the gateway reports

`Selection` gains `DefaultModel string`, an apply-time field like
`DiscoveredModels` — never parsed from a Spinloop, so the invariant "the
harness never appears in a Spinloop, and neither does an alias" is untouched.
In `applyRoutedSpinloop`'s gateway branch, after a successful
`fetchGatewayModels`: when the section names a default and the fetched list
contains it (exact string match against the reported ids), set
`sel.DefaultModel`; when it does not, warn naming the model and let the launch
proceed with no default; when the fetch failed, the existing warning stands
and no default is set. Matching against the reported list — rather than
setting the default unconditionally — keeps the harness's default model
always a configured model: a default the gateway does not list is one no
request could be answered with, and pointing the agent at it would make every
session fail.

Adapters consume it where `modelKey(sel)` is empty and the selection carries
one:

- **opencode** (`opencodeBlock`): after the discovered models are merged, when
  `defaultModel` is still empty and `sel.DefaultModel` is set and present in
  the models map, `defaultModel = sel.Provider + "/" + sel.DefaultModel`. The
  existing `setDefaultModel` gate and the `Summary.DefaultModel` print cover
  the rest.
- **Pi** (`piProvider`): same, so the existing "Pi has no default-model
  setting; select %q" note names it; `Summary.DefaultModel` stays empty, as
  Pi has no persisted default.
- **lucinate** (`Apply`): the model passed to `BuildLucinateConnection` falls
  back to `sel.DefaultModel` when `modelKey(sel)` is empty, so the connection
  carries the default.

A selection that names a model or alias keeps it — the branch is only entered
when both are empty, so an explicit model already wins; the scenario is
pinned by a test, not by new logic.

### 4. Startup names the default when one is in force

`newGatewayServer`'s banner gains a line when a default is resolved, so an
operator can see at a glance what model-less requests will be answered with.
The line follows the banner's existing style (what it is, what to do with
it); no spec requirement hangs off it.

## Risks / Trade-offs

- [Re-marshalling the body alters whitespace and key order] → The spec's
  exception is semantic ("nothing else altered"); engines parse JSON, not
  bytes. Only the defaulted class is affected, and only its `model` key.
- [A default the gateway stops serving between launch and use] → The launch
  matched it against a live reading; a later stop is a fleet change, and the
  gateway's own wake handles it per request. No extra machinery.
- [The served-name-vs-model-id mismatch: the section names the model id while
  the gateway lists the served name] → The warning names what the gateway
  does report, so the operator fixes the declaration; routing itself already
  matches either name.
- [Pi and lucinate behave differently from opencode with the same file] →
  Each harness gets what its config format holds (a note, a connection
  default); the fleet-routing scenario set pins all three shapes.

## Migration Plan

No migration: a file declaring no `defaultModel` and a gateway started
without `--default-model` resolve to none and behave exactly as today. The
Lambda gateway picks the declaration up from the fleet file baked into its
ZIP on the next `spinloop gateway deploy`. Rollback is reverting the binary;
nothing on disk changes shape.

## Open Questions

None.