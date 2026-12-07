# Proposal

## Why

When the orchestrator launches an item it reports the node it picked — `msg="item launched" item=one node=dev-1` — but it never actually picked anything: the gateway routes each agent request by the model the request names, so the node in that line is an illusion, a byproduct of tag-matching the orchestrator does that duplicates the fleet's own routing. Today the orchestrator reads the fleet's whole topology from the gateway on every pass, re-implements matching, ranking and wake eligibility the gateway already owns, and can describe an item only by a node the gateway may never use. The better architecture: the orchestrator knows nothing about the fleet's topology. Items name the model they run against, the gateway routes every request, and the orchestrator only admits and dispatches — at the pace its own config declares.

## What Changes

- **BREAKING** Work items gain a required `model` — the model the item's agent runs against, named the way the gateway serves it. The agent's provider block asks for that model, and the gateway routes each request to whichever node serves it, waking one where the fleet allows. An item no longer matches nodes.
- **BREAKING** Item tags stay, but as pure pacing labels: they no longer describe nodes an item can run on, they only group items the run's per-tag concurrency limits count.
- **BREAKING** The orchestrator reads no fleet topology: no node matching, no ranking, no wake-eligibility filtering, no topology read at all. Its one contact with the fleet is the gateway it dispatches to — a health check at startup and on each pass, where today's topology reads did the same duty, so an unreachable gateway still stops the command and a gateway that stops answering still ends the run.
- **BREAKING** Concurrency limits move from the fleet file to the orchestrator's own config: `harness.yaml` gains a `concurrency` section — `total`, plus the per-tag `tags` limits, which bound work items rather than nodes and are therefore the orchestrator's — with a `--concurrency` flag overriding the total, the way the `--harness` and `--dispatch` flags override their harness.yaml fields. The fleet file's `concurrency` section is removed.
- The run's records, the work list API, `spinloop work list`, the work board and the run's log lines carry the item's model where they carried the node.
- **BREAKING** The gateway's `/v1/fleet` topology no longer reports concurrency limits, the fleet file no longer declaring them; it keeps reporting nodes, tags, states, serving facts, wake and prefer for the fleet dashboard and `gateway show`.
- An item naming a model nothing serves is admitted and launched like any other: the gateway wakes a node where it may, or refuses the agent's first request and the item fails with that refusal in its kept output — rather than the item waiting in the backlog forever, which required the orchestrator to know what the fleet served.

## Capabilities

### New Capabilities

(none)

### Modified Capabilities

- `fleet-orchestrator`: items name a model and are admitted against limits from harness.yaml or the flag; the run holds no topology and reads none; state, work list and logs carry the model, not a node; gateway health replaces the topology reads.
- `agent-dispatch`: harness.yaml gains the `concurrency` section; a dispatch's provider block carries the item's model, and the dispatch is keyed and named by the gateway alone.
- `fleet-config`: the fleet file's `concurrency` section is removed; node tags remain the file's description of a node — reported by the topology, matched by nothing.
- `fleet-gateway`: the topology reply no longer carries the fleet file's concurrency limits.
- `work-commands`: `work add` takes the item's model; `work list` shows the model an item runs against where it showed a node.
- `work-board`: a running card shows the model the item runs against; the add form carries a model field.

## Impact

- Code: `internal/orchestrator` (topology and matching removed, limits resolved from harness.yaml and the flag, dispatch without a node, a gateway health check in the loop), `internal/fleet` (the `concurrency` section, its validation and its reporting removed), `internal/gateway` (the topology reply), `cmd/spinloop` (the orchestrator's flag and wiring, the work commands, the work board's rendering).
- Files: existing `work.yaml` items need a `model`; a fleet file declaring `concurrency` stops being honoured — the limits are declared in `harness.yaml` instead.
- Examples and CI: `examples/orchestrator` (its item gains a model), `examples/gateway-docker` (its gateway's fleet.yaml drops the section; its run-tests.sh orchestrator tests are reworked) — both example suites run per PR in CI.
- Docs: the orchestrator command page, the fleet-file page's concurrency section, the work guides, and the gateway/fleet pages that mention the limits.