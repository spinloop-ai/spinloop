## Context

The gateway routes each completion with `h.cfg.Choose(ctx, h.reachable(results), want)`. In `internal/fleet/select.go`, `choose` filters the candidates (`running()`: answered, running, ready, serving the model) and then calls `rank`, which sorts by `IdleSeconds` under the activity preference. Because of this, consecutive turns of one session alternate between nodes (see proposal.md, Why).

These constraints shape the approach:

- **The gateway also runs on Lambda** (`lambda-gateway-hosting`), and that spec requires "the same routing" as the foreground gateway. Lambda has many short-lived execution environments that share no memory, so any session-to-node table held in memory would split across them.
- **The fleet-gateway spec requires determinism**: "the same fleet in the same state chooses the same node". Routing that depends on which requests a process has already seen breaks that.
- **No request body may be logged.** Derived session values come from the body, so they may not be logged either.
- **`Want.Node` is not honoured by `Choose`.** The pin only takes effect when `Select` scopes the config with `Only()` before the fan-out (`len(cands) == 1`). On the gateway's path, `running()` ignores `w.Node`. In addition, `candidates()` pairs results with `c.Nodes` by index, so passing a scoped config with unscoped results mismatches without any error. Affinity must not be built on either of these.
- **The full body is already in memory.** `requestModel` reads up to 64 MiB through `http.MaxBytesReader` before routing.

## Goals / Non-Goals

**Goals:**
- Keep a session's requests on one node across turns, gateway restarts, and Lambda execution environments.
- Leave every existing guard in charge, so affinity can only reorder nodes that are already valid candidates.
- Add no state, flags, dependencies, or network calls.

**Non-Goals:**
- **Prefix-aware routing (longest common prefix).** A shadow index of what each engine holds would need state shared across Lambda instances, and the case that matters most (a linear conversation) is already covered by a stable session. Revisit if the `conversation` log source shows sessions moving that should not.
- **Load-aware placement** (bounded-load consistent hashing). Nodes report no queue depth or slot occupancy, only activity time, so there is nothing to bound against yet.
- **Affinity when choosing which node to wake.** A woken node is the only candidate until another node serves the model, so the session's next request goes to it anyway.
- **Spinloop's own launches and the factory sending `X-Spinloop-Session`.** The header is honoured if present, but this change does not inject it. That is a follow-up that depends on how each harness configures headers.
- **Changing launch-time routing.** `spinloop harness`, `fleet route` and `fleet harness` without a gateway already choose once per launch, which keeps the session on one node.

## Decisions

### Rendezvous hashing, not an affinity table

For a request with a session, the gateway orders the matching candidates by `score(node) = H(sessionDigest ‖ node.Name)`, highest first, with the node name breaking ties. The winner is the top-scoring candidate.

- **Why**: the result depends only on the session and the set of candidates, which is what the "Affinity needs no shared state" requirement asks for. Every Lambda environment, a restarted gateway, and a second foreground gateway all agree without coordinating. When a node joins or leaves, only about 1/n of sessions move, and only to or from that node.
- **Alternative: an in-memory table (session → node, with TTL).** It survives the candidate set growing, but it breaks across Lambda environments and on restart, and it makes routing depend on history, which contradicts the determinism requirement. Rejected.
- **Alternative: a consistent-hash ring.** It has the same properties, but needs virtual nodes to balance and more code than rendezvous, which is trivial at fleet sizes of a few nodes to a few dozen. Rejected.
- **Hashing the node name, not its index**: reordering the fleet file must not move sessions (spec scenario).
- **Hash**: SHA-256 of the canonical session material gives a 32-byte digest, and FNV-1a 64 over the digest and the node name gives the score. Both are in the standard library and nothing here needs to resist attack. A caller who chooses the header value can already choose their node by trying values, which grants nothing beyond what the caller's token already grants.

### Affinity enters `choose` as an ordering, not a pin

`fleet.Want` gains `Affinity []byte`, the session digest, which is empty for no session. In `choose`, after `running()` has filtered the candidates, a non-empty `Affinity` sorts `matching` by rendezvous score instead of calling `rank`. Everything else is unchanged: the pinned-node path, `ErrNoneServing`, `Loading`/`WaitLoading`, the wake path and `choiceFor`.

- **Why**: the guards (readiness, model match, and the gateway's `reachable()` marking) run before the ordering, so a session's node that has gone away simply drops out of the candidates and the request goes to the next-highest-scoring node. That is why affinity cannot cause a failure (spec: "Session affinity").
- **Alternative: set `Want.Node`.** This does not work on this path, as explained in Context. Rejected.
- **Why replace `rank` rather than add a leading sort key to it**: rendezvous already produces a full order, and putting the idle ranking underneath it would never change the result.
- Launches never set `Affinity`, so the fleet-routing behaviour and its tests are unaffected.

### What identifies a session

In order of precedence:

1. The `X-Spinloop-Session` header, if it is present and non-empty after trimming. The digest is SHA-256 of a domain tag (`hdr\x00`) followed by the value.
2. For `/v1/chat/completions` only: the canonical JSON of `{model, tools, messages[0..k]}`, where `k` is the index of the first message whose `role` is `user`. If no message has `role: user`, there is no session. The digest is SHA-256 of a domain tag (`conv\x00`) followed by that canonical JSON.
3. Otherwise there is no session, and the request is ranked by `prefer`.

The domain tags keep a header value from ever colliding with a derived digest.

- **Canonicalisation**: decode the selected fields into `any`, then use `json.Marshal`, which sorts map keys and drops insignificant whitespace. `tools` is included because harnesses send the tool schemas ahead of the conversation, and different schemas mean a different cached prefix. A missing `tools` field and an empty one are treated as the same.
- **Why stop at the first user message**: it is the shortest prefix that stays constant for the whole session and still tells sessions apart. The system message and tools alone are shared by every session from the same harness, so stopping there would send them all to one node. Including later messages would change the session on every turn.
- **Why `user` is not used**: OpenAI defines `user` as an end-user identifier, not a session identifier. A harness that sets it to an account would send every session that person has, such as all of a factory run's items, to one node. Rejected, and stated in the spec so nobody adds it later as a "helpful" fallback.
- **Why `/v1/completions` gets no derived session**: its `prompt` is a single string that grows each turn, with no structured boundary that stays constant. Any fixed-length cut is either shared by every session (if short) or changes between turns (if long). The header still works for these requests.
- **Derivation never refuses a request**: today only `model` is decoded, so a body whose `messages` is not an array of objects still routes. Any failure to derive a session (wrong shape, no user message, an undecodable `tools`) results in "no session", never an error. Only the existing `model` decode can still produce a `400`.
- **Why `tools` belongs in the session**: tool schemas render ahead of the messages, so when a harness's tool list changes mid-session (for example, an MCP server that connects after the first turn), the engine's cached prefix is invalidated anyway. Moving the session at that moment costs nothing extra.
- **Single decode**: `requestModel` widens its decode struct to `model`, `tools json.RawMessage` and `messages []json.RawMessage`, then decodes `role` only as far as the first user message. The body is parsed once, as it is now.

### Configuration

The fleet file gets a top-level `affinity: session | off`, modelled on `prefer`: a `string` type, `ParseAffinity`, and validation in `Config.validate`. `Config.Affinity()` resolves an empty value to `session`. The topology reply includes `affinity` only when the file declares it, as it does for `prefer`. Node-level keys are not decoded strictly, so a node-level `affinity` is ignored like any unknown key, which is consistent with how the rest of the file is handled.

- **Default `session`**: the gateway is the only router that decides per request, so it is the only place where the current default actively harms caching. The default changes behaviour only for gateways that front two or more nodes serving the same model.

### Logging

The routed line gains `slog.String("session", source)`, where the source is `header`, `conversation` or `none`. The digest is not logged.

## Risks / Trade-offs

- **[A harness rewrites its first messages during a session]** (for example, compacting context into a new opening, or putting a clock in the system prompt). The derived session then changes and the session moves once. → This costs one prefill and causes no failure. The `conversation` source in the log makes it diagnosable, and the header is the escape hatch.
- **[Unrelated sessions with an identical opening share a node].** → Usually beneficial, because they share a cached prefix. The node's own slot selection handles them from there.
- **[Hash spread ignores load]**: two heavy sessions can land on one node while another node idles. → Accepted for now (see Non-Goals). `affinity: off` restores spreading by idleness.
- **[`prefer: active` users expect consolidation]**: affinity spreads sessions instead. → Requests without a session are still consolidated. Fleets that want everything on one node can set `affinity: off`. This is documented.
- **[The candidate set grows]**: when a second node starts serving a model, about half of that model's sessions move once. → This is inherent and bounded (spec: "A new candidate moves only some sessions").
- **[Decode cost]**: the messages array is now decoded, not just skipped. → It is a single pass over a body that is already in memory, which is small next to the prefill it saves. Benchmark it against a 64 MiB body in the tests.

## Migration Plan

No migration is needed. Upgrading the gateway turns affinity on. If routing regresses, set `affinity: off` in the fleet file, which needs no redeploy for a foreground gateway (it re-reads on restart) and a `spinloop gateway deploy` for Lambda (the fleet file is baked into the ZIP).
