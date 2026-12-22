# Design

## Context

`internal/daemon` currently couples one `Supervisor` with all activity, readiness, history, served-name, endpoint, and credential state on `Daemon`. The HTTP routes and fleet client also assume that one engine represents a node. The change must preserve the existing per-engine observation machinery while adding a manager for multiple instances.

## Goals / Non-Goals

**Goals:**

- Keep each engine's existing supervision and observation state isolated.
- Make every daemon API operation explicitly instance-scoped, except list and explicit stop-all.
- Keep fleet and gateway selection node-centric while carrying an explicit daemon instance through routing.
- Preserve foreground `serve --api` as the one pre-existing-engine exception.
- Update cloud and Lambda consumers without mixing EC2 and engine identifiers.

**Non-Goals:**

- Persistent daemon configuration or credentials across starts.
- Automatic load balancing, aggregation of instance metrics, or failover after proxying.
- A new cloud deployment model or any cloud identifier in the repository.

## Decisions

### Instance owns the existing engine state

Add an instance manager to `Daemon` and give each instance its own `Supervisor` plus the existing per-engine activity/readiness/history state. Reuse the current `Status`, `Metrics`, log, and sampling methods on that per-instance state rather than duplicating them. The manager holds instances by a generated, opaque ID and protects the map with a mutex. A foreground instance is registered once with a stable ID and marked foreground-owned.

This avoids a second observation implementation and ensures metrics, activity, readiness, and logs cannot leak between engines. The alternatives were a large rewrite of all observation types or one shared set of counters; both risk cross-instance contamination.

### Validate before allocation

Start decoding and validation happen before an ID, log file, key file, or supervisor is allocated. The request body is the complete `StartRequest`; empty bodies are 400. The per-instance start path builds argv from the supplied config and uses only the key supplied in that same request. Equivalent in-flight starts are coalesced by a canonical node/config key at the fleet/gateway layer and, where practical, by the daemon manager.

### Explicit HTTP contract

Routes become `GET /v1/engines`, `GET /v1/engines/{instanceId}`, `GET /v1/engines/{instanceId}/metrics`, `GET /v1/engines/{instanceId}/logs`, `POST /v1/start`, and `POST /v1/stop`. Start returns an object containing `instanceId` and status. Stop accepts exactly one of `instanceId` or `all:true`; empty and ambiguous bodies are 400. Retired routes remain unregistered so they return 404.

### Fleet carries instance identity

The fleet client lists instances and exposes explicit instance-aware status/metrics/logs/start/stop methods. Node results retain node identity and add instance identity to selected statuses. When multiple instances exist and no ID is supplied, the client returns a typed ambiguity error listing IDs; it never aggregates or chooses arbitrarily. Node start still refuses displacement when an engine is already running, while stop-all sends `all:true` explicitly.

### Gateway ranks instances, not aggregated nodes

A reading contains every instance on each node. Model matching considers all of them. Within each node, candidates are ranked by the existing activity preference and then by `instanceId`; node ranking still uses fleet-file order. The selected choice includes node, instance ID, and endpoint. Proxying has no failover after it starts. Wake singleflight keys include node, model, and a canonical deploy-config representation so unrelated workloads do not block one another.

### Foreground and cloud exceptions are narrow

`serve --api` registers its already-running supervisor as one foreground instance. Start is always refused; stop accepts that ID or `all:true`, after which the existing foreground wait/shutdown path ends serve. Cloud graceful shutdown sends `all:true` before EC2 stop. Cloud-node adapters and Lambda gateway code consume the same instance API, with EC2 IDs kept in separate cloud fields.

## Risks / Trade-offs

- **Port and endpoint collisions between instances** → configs must choose distinct engine endpoints; startup errors remain visible and no existing instance is displaced.
- **Key-file lifetime** → keys are per instance and never reused as fallback; files remain private and are not returned.
- **API breakage during alpha** → retire old routes explicitly and update all in-repository consumers and documentation together.
- **Ambiguous fleet reads** → return a typed ambiguity response listing IDs instead of hiding a selection rule in rendering.
- **Cloud shutdown partial failure** → retain best-effort EC2 stop while logging the daemon stop failure; forced stops retain their existing explicit behaviour.

## Migration Plan

Deploy the daemon and all fleet/gateway/Lambda consumers together for this alpha revision. Callers migrate from singular routes to `/v1/engines`, send a config on every start, and use returned instance IDs. Rollback requires reverting both the API and its consumers; no stored-config compatibility path is retained.
