# Design

## Context

See proposal.md for why. The relevant current state:

- `fleet.Config.engineKeyFor` returns `CloudEngineToken(n)` for any `kind: cloud`
  node: the node's `engineTokenEnv`, else the file's `apiKeyEnv`, resolved from
  the environment or the `.env` beside the fleet file. It fails when neither is
  named.
- `choiceFor` skips `engineKeyFor` for a woken node and uses the key passed by
  the wake, which `wake.go` resolves with `EngineToken`: the node's own
  `engineTokenEnv` only. A cloud node's `StartWith` ignores that key anyway.
- The control plane's env endpoint (`cloud.Env`) returns `base_url` and
  `api_key` for a node; `spinloop code --node` already uses it. The instance's
  engine reads the same Secrets Manager value at boot, so the env endpoint
  returns the key the engine accepts.
- `fleet.Config` already holds one in-memory cache, `plane *planeInventory`, as
  a pointer set by `Load`/`Target` and shared by narrowed copies of the config.
  A config built by hand has none and reads each time.
- The gateway proxies with `httputil.ReverseProxy`, has the request body
  buffered as `[]byte`, and sets `Authorization` from `Choice.APIKey` before
  `ServeHTTP`.
- `cmd/spinloop/gateway.go` checks at startup that every cloud node's
  `CloudEngineToken` resolves.

## Goals / Non-Goals

**Goals:**

- One function returns a cloud node's engine key for every fleet client
  (gateway and `spinloop code --fleet`): plane first, references as fallback.
- The gateway recovers from a key that changed after it was read, without a
  restart.

**Non-Goals:**

- Changing how daemon nodes are keyed.
- Changing the control plane: the env endpoint already returns what is needed.
- A time-based expiry for cached keys. A `401` is the signal that a key is
  stale; a timer would add plane calls without fixing anything the `401` path
  does not.
- Coalescing concurrent refreshes of one node's key. Each request that hits a
  `401` reads the plane once; this only happens right after a key changes.

## Decisions

### The plane's key wins over the fleet file's references

The engine on a cloud instance is started with the plane's stored key, so that
value is correct by construction. A reference in the environment is a copy that
can only be equal to it or out of date. Putting the references first would keep
the user's file (`apiKeyEnv: OPENAI_API_KEY`) broken. The references stay as the
fallback for a plane whose env endpoint cannot be read (an older stack without
`env_url`, or credentials that may read state but not the secret), which keeps
existing fleets that relied on them working in that case.

Alternative considered: use the plane only when no reference is named. Rejected:
the reported fleet names `apiKeyEnv` and would still fail.

### `cloudEngineKey(ctx, n, fresh)` in `internal/fleet`

A new unexported method returns `(key, fromPlane, err)`:

1. Unless `fresh`, return the cached plane key for `n.Name` if there is one.
2. Resolve the node's plane config (`planeConfig`) and call `cloud.Env` under a
   bounded timeout. A non-empty `api_key` is cached and returned with
   `fromPlane = true`.
3. Otherwise, if the node or the file names a reference, resolve it the way
   `CloudEngineToken` does (a named but unset variable is an error naming it)
   and return it with `fromPlane = false`.
4. Otherwise fail, naming the node, the plane's error, and both places a
   reference can be named.

`engineKeyFor` gains a `ctx` and calls this for cloud nodes. `choiceFor` calls
`engineKeyFor` for a woken cloud node too, instead of using the wake's key.
`CloudEngineToken` keeps its role as the fallback resolver; the "must be set"
error moves to step 4 since naming nothing is now valid.

`Choice` gains `KeyFromPlane bool`, so the gateway can tell a refreshable key
from a fallback one. An exported `RefreshCloudEngineKey(ctx, n)` calls
`cloudEngineKey(ctx, n, true)` and returns the key only when it came from the
plane.

### The key cache sits beside the plane inventory cache

`Config` gains `engineKeys *engineKeyCache` (a mutex and a `map[string]string`),
created where `plane` is created, so narrowed configs share it and a config
built by hand reads each time. Keys stay in memory only.

Alternative considered: cache in the gateway. Rejected: routing for `spinloop
code --fleet` and the gateway would then resolve keys differently.

### Resend once on `401`, in the proxy's transport

The gateway's `ReverseProxy` gets a `Transport` that wraps the default one for
this request. When the response is `401` and `choice.KeyFromPlane` is set, it
calls `RefreshCloudEngineKey`. If that returns a different non-empty key, it
closes the first response and sends a copy of the request with the new
`Authorization` and a new reader over the buffered body; the second response is
returned whatever it is. Otherwise the first response is returned unchanged.

A `401` from llama-server arrives before any streamed body, so a resend never
follows partial output. Doing it in the transport means `ReverseProxy`'s
streaming and error handling are unchanged.

Alternative considered: `ModifyResponse` that only drops the cached key, so the
*next* request works. Rejected: the caller's first request after a key change
would still fail, and the reported failure is exactly that request.

### The hosted gateway gets the env endpoint

The Lambda-hosted gateway states its plane through `SPINLOOP_CLOUD_*`
variables and may invoke only the functions its role names. It gains
`SPINLOOP_CLOUD_ENV_URL` and invoke rights on the env function, imported from a
new `cloud-vm-llm:EnvFnArn` export. The env function reads the secret itself,
so the gateway's role needs no Secrets Manager permission. This lets the
gateway read every node's key, which it already had to hold before (in its
environment), so nothing new is exposed.

### Gateway startup checks only named references for cloud nodes

The startup loop calls the fallback resolver for a cloud node only when the node
or file names a reference, so an unset named variable still fails startup and a
fleet naming none starts.

## Risks / Trade-offs

- [Every first request per cloud node, per process, costs one plane env call] →
  The call is the same one `spinloop code --node` makes, it is bounded by a
  timeout, and the result is cached for the life of the process.
- [The gateway's credentials need permission to read the env endpoint] → The
  gateway already signs status and stats calls to the same plane; the fallback
  references still work where the env read is refused.
- [Concurrent `401`s for one node each read the plane] → Only happens in the
  short window after a key changes; bounded by one read per affected request.
- [The key is held in the gateway's memory] → It already held the same value
  from the environment; nothing is written to disk or logged.

## Migration Plan

No migration. A fleet file naming `apiKeyEnv` keeps working: the reference is now
used only when the plane cannot supply the key. Users can drop `apiKeyEnv` from a
cloud-only fleet file once their gateway runs this version.
