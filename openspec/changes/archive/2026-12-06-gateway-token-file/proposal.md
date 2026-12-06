# Proposal

## Why

A dispatch's provider block points the agent at the fleet gateway but
delivers the gateway's token as opencode's `{env:OPENAI_API_KEY}` reference —
and opencode v2 resolves `{env:…}` references in the environment of its
config-loading process, which is its long-running background service, normally
started (by launchd or the desktop app) without the token. The agent's
requests then arrive unauthenticated and the gateway refuses them:
`missing or invalid bearer token` (reproduced against the live gateway with a
correctly-resolved token in the orchestrator's own environment). The same
mechanism breaks any `spinloop apply`/`code` launch routed at a token-requiring
gateway. Separately, the orchestrator names its dispatch block after the node
it matched ("Spinloop fleet (dev-1)") while the block's base URL is the
gateway — contradicting the gateway-routed naming convention
(`fleet-routing`: "Gateway (<label>)", keyed by the gateway) and leaving one
orphan block per node in the harness config.

## What Changes

- The opencode provider block for a gateway-token endpoint SHALL reference a
  spinloop-managed token file by path (opencode's `{file:…}` form) instead of
  the environment-variable reference: opencode reads the file itself when it
  loads the config, whatever its own environment. The token file is written
  `0600` and holds the token and nothing else. The resolved secret is still
  never written into the harness config.
- The token file's life is the block's: written or rewritten whenever the
  block is written, removed whenever the block is removed (`unapply`,
  `remove`). One managed file per gateway provider key, shared by the
  orchestrator dispatch and the gateway-routed apply surface, which key the
  same block the same way.
- The docker dispatch backend keeps delivering the token through the
  container's environment (the container's own opencode resolves `{env:…}`
  there, its service inheriting the container environment) — unchanged.
- The Pi and lucinate harnesses keep the environment-variable reference and
  the launched agent's environment: both resolve the variable in the agent
  process itself, which the dispatch already carries the token in.
- **The orchestrator's dispatch block SHALL be keyed and named by the
  gateway, not the node**: display name "Gateway (<label>)" with the label
  the fleet file's `gateway` section gives by `name`, or the gateway's
  address otherwise; the same key and shape the gateway-routed apply surface
  already uses. One block per gateway, no per-node orphans.
- Non-breaking: existing `{env:…}` blocks keep working until re-applied, and
  pre-existing `spinloop-orchestrator-<node>` blocks are left in place (harm
  clutter the user may remove; this change does not rewrite harness configs
  unprompted).

Accepted trade-off (deliberate): the gateway token now lives on disk, `0600`,
under spinloop's config directory, for as long as the block referencing it
lives. The alternatives — teaching the user to inject the token into the
opencode service's own environment, or an in-process auth-injecting proxy —
were considered and set aside.

## Capabilities

### New Capabilities

(none)

### Modified Capabilities

- `provider-catalog`: a new rendering rule — where spinloop holds a gateway
  token on the caller's behalf, the opencode block's key is a file reference
  to a spinloop-managed token file (path form, `0600`, secret never in the
  config), the file's life is the block's, and the other harnesses keep the
  environment-variable reference.
- `opencode-integration`: amends "Secrets and file permissions" — the block's
  `apiKey` is the `{env:VAR}` reference except where spinloop supplies a
  token file for the endpoint, where it is the file reference instead; the
  resolved secret appears in the config in neither case.
- `agent-dispatch`: the dispatch block is keyed and named by the gateway (the
  `fleet-routing` convention) rather than the matched node; the token the
  dispatched agent needs reaches it in a form the agent's own config loader
  resolves — the file reference for opencode, the container environment for
  the docker backend — rather than assuming the agent's config loader shares
  the dispatch's environment.

## Impact

- `cmd/spinloop/orchestrator.go` — the gateway's label (the fleet file's
  `gateway.name`, else the address) threads through to the dispatcher;
  `internal/orchestrator/dispatch.go` — block key/name by gateway, token-file
  write, resolve/plan changes; `cmd/spinloop/main.go` — the gateway-routed
  apply writes the managed token file; `internal/catalog` — the token-file
  writer and the rendering rule; `internal/harness/adapters.go` — the token
  file reaches the block builder; the remove/unapply paths remove the file
  with the block.
- The gateway provider key becomes shared between the apply surface
  (`gatewayProviderKey`) and the dispatch surface — one block per gateway,
  both surfaces writing it.
- Tests: dispatch plan/naming tests, catalog rendering tests, the
  code-fleet launch tests, and a live-gateway verification that a dispatched
  item's agent authenticates.
- Docs: the docs pages describing dispatch and the gateway-routed provider
  block, and `docs/maintainer/internals.md` where the token-file mechanism is
  recorded.