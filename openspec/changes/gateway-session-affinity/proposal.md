## Why

The gateway picks a node for every completion request on its own, ranking the nodes that serve the model by the fleet's activity preference. Under the default, `prefer: idle`, the node a request has just used becomes the least idle, so the next turn of the same agent session goes to a different node. Each engine then has to process the whole conversation again, and the request it lands on pushes another session's prompt out of that engine's cache. A fleet with more than one node serving a model loses most of its prompt cache to this, and a long coding-agent session pays for a full prefill on almost every turn.

## What Changes

- When several nodes serve the model a request names, the gateway SHALL send requests from the same session to the same node, as long as that node is still a candidate.
- A session is identified by an `X-Spinloop-Session` header when the caller sends one. Otherwise, for `/v1/chat/completions`, it is a digest of the part of the conversation that stays the same for the whole session: the model, the tools, and the messages up to and including the first user message.
- The node is chosen by rendezvous hashing of the session over the nodes able to serve the request. It needs no stored state, so a restarted gateway and every Lambda execution environment send a session to the same node.
- A request with no session (such as a `/v1/completions` request without the header) is ranked by `prefer` as it is now. Readiness, model match, reachability and waking also work as they do now: affinity only orders nodes that could already serve the request, so it never makes a request fail.
- A new fleet-level setting, `affinity: session | off`, defaults to `session`. `off` restores the current per-request ranking.
- The routed-request log line records where the session came from (`header`, `conversation` or `none`). It never logs the session value or any part of the body.
- The topology reply (`/v1/fleet`) carries the `affinity` setting when the file declares it, in the same way it carries `prefer`.
- **BREAKING (behaviour)**: on a gateway fronting two or more nodes that serve the same model, chat requests stop going to the longest-idle node and stick to a node chosen per session. Spinloop launches (`harness`, `fleet route`, `fleet harness` without a gateway) are not affected.

## Capabilities

### New Capabilities

### Modified Capabilities
- `fleet-gateway`: routing ranks candidate nodes by session affinity when the request has a session, and by the activity preference otherwise. A new requirement covers how a session is identified, the header, and what is logged. The topology reply carries the affinity setting.
- `fleet-config`: adds the fleet-level `affinity` setting, its default and its validation.

## Impact

- `internal/fleet/select.go`: `Want` gains an affinity digest, and `choose` orders matching candidates by rendezvous hashing when one is set. `rank` is unchanged for launches.
- `internal/fleet/config.go`: the `affinity` field, its parse-time validation, and an accessor that resolves the default.
- `internal/gateway/gateway.go`: `requestModel` also extracts the session in the same decode. `handleCompletion` sets the affinity on the `Want` and adds the source to the log line. `Topology` gains `affinity`.
- No new flag, dependency, persistent state or network call. The Lambda-hosted gateway is covered without any change of its own, because the mapping is stateless.
- Docs: `docs/commands/gateway.md` (Routing a request) and `docs/fleet-file.md` (the new setting).
- Depends on the 64 MiB request body limit already in place (`gateway-max-request-bytes`), since deriving the session needs the full body.
