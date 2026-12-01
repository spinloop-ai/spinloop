# Proposal

## Why

A gateway in front of two or more cloud nodes gets llama-server's `401 Invalid
API Key` on every request. Each cloud node's engine is started with its own key,
held by the control plane in Secrets Manager (`cloud-vm-llm/<node>/api-key`) and
generated at deploy unless one is supplied. A fleet client, though, reaches every
cloud node with one value: the variable named by the node's `engineTokenEnv`, or
else the fleet-wide `apiKeyEnv`. One value can match at most one generated key,
and a key that changes on a later deploy makes the copy in the environment
wrong. The gateway only works if every node was deployed with the same supplied
key and the gateway's environment holds that same value, so the order in which
nodes and the gateway are deployed matters when it should not.

A second fault shares this cause: when the gateway or `spinloop code --fleet`
wakes a stopped cloud node, the choice it returns carries the node's
daemon-style engine key (`engineTokenEnv` only, usually unset), so the first
request after a wake reaches the engine with no key at all.

## What Changes

- A fleet client reaches a cloud node with the key the control plane holds for
  that node, read from the plane's env endpoint, the same read `spinloop code
  --node` already makes. The node's `engineTokenEnv`, else the fleet-wide
  `apiKeyEnv`, is used only when that read fails.
- A cloud node naming no key reference is no longer an error, at gateway
  startup or at routing. A reference that is named but set nowhere is still a
  configuration error.
- The key read from the plane is kept in memory per node for the life of the
  process, never written to disk.
- When a cloud node's engine answers the gateway with `401` and the key came
  from the plane, the gateway reads the key from the plane again and, if it has
  changed, sends the same request once more to the same node with the new key.
  Otherwise the `401` reaches the caller unchanged.
- A woken cloud node is reached with its plane key, the same as one already
  running.
- The gateway hosted on Lambda gets the plane's env URL in its environment and
  permission to invoke the env function, so it can read the keys too. Without
  this the hosted gateway, which is the reported setup, would fall back to the
  same single variable.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `fleet-routing`: a cloud node's engine key comes from the control plane
  first, with the fleet file's references as the fallback; a cloud node naming
  no reference no longer fails routing; a woken cloud node is reached with its
  plane key.
- `fleet-config`: the fleet-wide `apiKeyEnv` (and a cloud node's
  `engineTokenEnv`) become the fallback for when the plane cannot supply the key,
  rather than the key itself.
- `fleet-gateway`: the key the gateway swaps in for a cloud node is the plane's;
  the gateway reads it again and resends once on an engine `401`; startup no
  longer requires a cloud node to name a key reference.
- `lambda-gateway-hosting`: the gateway stack states the env URL and grants
  invoking the env function, beside start and stats.

## Impact

- `internal/fleet`: cloud engine key lookup (`engineKeyFor`, `CloudEngineToken`,
  `choiceFor` for woken nodes), a per-node in-memory key cache on `Config`, and
  a flag on `Choice` saying the key came from the plane.
- `internal/gateway`: the proxy's transport reads the key again and resends
  once on a `401` from a cloud node.
- `cmd/spinloop/gateway.go`: startup check for cloud nodes.
- Callers now need control-plane credentials that can call the env endpoint;
  the gateway and routing already need them to read a cloud node's state.
- `remote/`: the control-plane stack exports `EnvFnArn`; the gateway stack
  takes an env URL, sets `SPINLOOP_CLOUD_ENV_URL` and adds the env function to
  its invoke grants. `spinloop gateway deploy` requires the `EnvFnArn`
  and `EnvUrl` outputs and passes the URL. An existing plane needs `spinloop
  cloud bootstrap` before the gateway is deployed again.
- Docs: the fleet file and gateway pages that describe `apiKeyEnv`.
