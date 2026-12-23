# Proposal

## Why

The daemon currently supervises one engine and the fleet treats that engine as the whole node. This alpha revision needs to run several explicitly identified engine instances on one node, while keeping fleet and gateway routing node-centric and preventing accidental stops, displaced engines, or ambiguous aggregation.

## What Changes

- **BREAKING**: Replace the singular daemon status, metrics, logs, and deploy-config API with instance-scoped routes: `GET /v1/engines`, `GET /v1/engines/{instanceId}`, and their `/metrics` and `/logs` subroutes. Start returns an `instanceId` and requires a validated deploy-config body; stop requires exactly one `instanceId` or `{ "all": true }`.
- A daemon start allocates an instance only after request validation and has no stored-config or stored-key fallback. Concurrent equivalent wakes are coalesced or made idempotent.
- `spinloop serve --api` exposes only its pre-existing foreground engine through the instance routes, rejects API start, and permits only that instance or an explicit whole-node stop.
- Fleet and gateway consumers retain explicit node selection. Multi-instance status, metrics, and logs require an `instanceId` or return an ambiguity response; no implicit aggregation or arbitrary instance choice is allowed. Gateway routing considers every instance, prefers activity, breaks ties by `instanceId`, proxies to one engine, and never retries another engine after proxying starts.
- Node-level stop-all targets the whole node explicitly. Cloud shutdown stops every daemon engine instance before stopping the EC2 instance; EC2 instance IDs remain distinct from daemon engine instance IDs.
- **BREAKING**: Retire global deploy-config persistence and stored-key reuse for this alpha revision. Update the OpenAPI contract, HTTP documentation, consumers, tests, and maintainer guidance accordingly.

## Capabilities

### New Capabilities

None; the existing daemon, fleet, gateway, and cloud capabilities own this behaviour.

### Modified Capabilities

- `daemon-api`: instance routes, required start bodies, explicit stop targets, and retired singular/global routes.
- `serve-daemon`: multiple supervised instances and the single foreground-engine API exception.
- `engine-credentials`: per-start keys with no stored-key fallback and no credential disclosure.
- `fleet-client`: explicit daemon-engine instance selection for status, metrics, logs, start, and stop.
- `fleet-routing`: no-displacement and instance-aware wake/selection behaviour.
- `fleet-gateway`: all-instance matching, deterministic single-instance proxying, and no post-proxy retry.
- `remote-node`: cloud-node adaptation without confusing EC2 and daemon instance IDs.
- `endpoint-lifecycle`: explicit stop of all daemon engine instances before EC2 shutdown.

## Impact

The daemon supervisor/API, fleet client and routing/wake logic, gateway and Lambda consumers, cloud stop Lambdas, CLI/API tests, OpenAPI YAML, HTTP API documentation, and OpenSpec artifacts are affected. This is an intentional alpha API break; no cloud identifiers or credentials may be committed.
