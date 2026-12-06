# Design

## Context

See proposal.md — Why. The state of the code that shapes the approach:

- opencode v2 is client/server: `opencode run` talks to a long-running
  background service, and the service loads the harness config and
  substitutes `{env:VAR}` / `{file:PATH}` against **its own** process
  environment and filesystem (proven by wire capture: a literal `apiKey`
  arrives as `Authorization: Bearer …`, `{env:VAR}` with the variable only
  in the launching shell arrives with no header at all).
- `catalog.BuildProviderBlock` already renders an opencode key three ways:
  no option (local + optional + unset), `{file:PATH}` (a stored key file —
  the mechanism's own comment cites "a background service started without
  the variable"), or `{env:VAR}` (the default, including every non-local
  endpoint). The gateway-token case falls into the last branch today.
- The gateway provider key and display name already exist for the
  gateway-routed apply surface: `gatewayProviderKey(label)` = `"gateway-" +
  slugify(label)` and `catalog.CloudProviderLabel("Gateway", label)`, with
  the label from `fleet.GatewayConfig.Label()` (the section's `name`, else
  the URL's host, else the URL). The orchestrator's dispatch ignores all of
  this and keys per node.
- The docker dispatch backend shares `resolvePlan` with the bare backend but
  renders a fresh per-launch config into the item's mounted `config`
  directory and carries the token in the container's environment — where a
  fresh opencode service inherits it, so `{env:VAR}` resolves there.
- `spinloop.Selection` already carries machine-local, never-parsed fields
  (`DisplayName`, `DiscoveredModels`) alongside the parsed grammar.

## Goals / Non-Goals

**Goals:**

- One mechanism for both surfaces: where spinloop holds a gateway token, the
  opencode block references a spinloop-managed 0600 token file, and the
  file's life is the block's.
- The orchestrator's dispatch block joins the gateway-routed naming
  convention, reusing the same key function so both surfaces write the same
  block for the same gateway.
- The live failure stops: a dispatched item's agent authenticates to the
  gateway whatever environment loads its config.

**Non-Goals:**

- The general `{env:}` service-environment caveat for ordinary catalogue
  providers (e.g. a remote API provider whose key lives only in the shell)
  — out of scope; `{env:}` remains the default rendering there.
- An in-process auth-injecting proxy, or teaching the user to inject the
  token into the opencode service's environment — considered and set aside
  (proposal.md).
- Cleaning up pre-existing `spinloop-orchestrator-<node>` blocks or old
  `{env:}` gateway blocks; they are left in place and superseded on the next
  write.
- Changing the Pi or lucinate harnesses' key handling.

## Decisions

### 1. The token file lives under spinloop's config directory, keyed by the gateway provider key

`~/.config/spinloop/gateway-tokens/<gateway-provider-key>`, `0600`, contents
the token alone. The path and its lifecycle belong with `internal/config`,
which already owns spinloop's config location: a `GatewayTokenPath(key)`,
`WriteGatewayToken(key, token)` and `RemoveGatewayToken(key)` there, stdlib
only like the rest of the package.

Why not a per-run temp file: the apply/code surface's block outlives the
spinloop process by design (the user runs opencode later), and two
concurrent orchestrator runs against one gateway would flip a shared block
between two temp paths. A stable per-key path is race-tolerant — concurrent
writers write the same token to the same path — and its life matches the
block's, which is the rule the spec states.

### 2. `gatewayProviderKey`/`slugify` move to `internal/fleet`

Both surfaces must derive the identical key for the identical gateway, and
the label rule (`GatewayConfig.Label()`) is already fleet's. The functions
move beside it as `fleet.GatewayProviderKey(label)`; `cmd/spinloop` and
`internal/orchestrator` both call it. The orchestrator's gateway label:
`gw.Label()` where the run's gateway comes from the fleet file, and
`fleet.GatewayConfig{URL: addr}.Label()` for an explicit `--gateway`, so an
address-only run labels the same way the apply surface would.

### 3. The token file rides on `Selection` as a programmatic-only field

`spinloop.Selection` gains `APIKeyFile string`, never parsed from a Spinloop
file (like `DisplayName`/`DiscoveredModels`), carrying the path of the
managed token file when the caller holds a token for the endpoint. The
opencode adapter's `Apply` overrides the built block's `options.apiKey` with
`catalog.FileRef(sel.APIKeyFile)` when the field is set; the Pi and lucinate
adapters ignore it, keeping the environment-variable reference.

Why not a new `BuildProviderBlock` parameter: the builder's signature is
shared by three adapters and a wide test surface, and the rendering rule is
opencode-specific — the adapter is where the override belongs. Why not
thread it through `resolve`: `resolve` yields values, and the file form is
a rendering decision, not a value.

### 4. The bare dispatcher writes the file per launch; the docker backend keeps the environment

`dispatchConfig` gains the token-file path (set only for the bare backend,
from `internal/config`'s helper, keyed by the gateway provider key). The
bare `Dispatcher.Launch` writes the token (`WriteGatewayToken`) before
`Apply` and sets `plan.sel.APIKeyFile`; the docker launcher never sets the
field, so its fresh per-launch config keeps the `{env:}` form that the
container's environment resolves. The existing environment injection stays
as it is: Pi's one-shot form needs it, and for opencode it is harmless.

### 5. Removal takes the file with the block

Wherever a provider block is removed (`unapply`, `remove`), the removal path
also removes the token file for that provider key when one exists
(`RemoveGatewayToken` is a no-op for keys that never had one). The
orchestrator does not remove the file when the run ends: its block persists
between runs, and a dangling reference would fail the next launch's config
load for no gain — the file is rewritten on every dispatch anyway.

### 6. The apply surface writes the file before `applySelection`

The gateway-routed launch path (`cmd/spinloop/main.go`, where `choice.Gateway`
is handled) already holds the resolved token. It writes the token file for
`fleet.GatewayProviderKey(gatewayLabel)` and sets `sel.APIKeyFile` before
calling `applySelection`, which keys the block the same way. The failure
order is unchanged: an unresolvable token still fails before any config is
written.

## Risks / Trade-offs

- [The gateway token now lives on disk after every gateway dispatch or
  gateway-routed apply, until the block is removed] → Accepted deliberately
  (proposal.md): `0600`, under spinloop's own config directory, removed with
  the block, and the alternative mechanisms were set aside. Documented in
  the docs and `internals.md` so it is a known property, not a surprise.
- [A `{file:}` reference to a missing file substitutes empty — the same
  silent-empty failure mode as `{env:}`] → The file is written before every
  Apply that references it, and removed only with the block; the live
  verification task covers the end-to-end path.
- [Two gateways whose labels slugify identically share a block and token
  file] → Pre-existing property of `gatewayProviderKey` on the apply
  surface, unchanged here; the fleet file's `name` is the tie-breaker users
  already have.
- [opencode `{file:}` support is assumed] → Not new: the catalogue's stored
  -key path already depends on it, with the same background-service
  rationale in its comment.
- [Rollback: an older spinloop meeting a `{file:}` block] → The older binary
  overwrites the block with `{env:}` on its next apply/unapply and ignores
  the token file; nothing corrupts, and the file is removable by hand.

## Migration Plan

No data migration. Existing `{env:}` blocks keep working until the next
apply/dispatch rewrites them; pre-existing per-node `spinloop-orchestrator-*`
blocks are left in place for the user to remove. Rollback is a binary
revert, per the risk above.

## Open Questions

(none)