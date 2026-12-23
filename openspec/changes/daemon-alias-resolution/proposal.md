# Proposal

## Why

The daemon currently requires a client to send a complete deploy config and cannot resolve the Spinloop aliases registered on its own machine. This makes direct daemon clients, including the desktop app, repeat CLI resolution and credential handling instead of using the daemon's local configuration.

## What Changes

- Add daemon-local alias metadata and start operations: `GET /v1/aliases/{alias}` and `POST /v1/aliases/{alias}/start`. The daemon resolves the alias in its own registry, applies the resolved Spinloop's local `.env`, `ENV`, and preset configuration, derives a deployment, and starts an instance.
- Reuse the existing Go Spinloop/source/preset resolution and deployment-derivation code for both CLI and daemon paths where practical; do not duplicate the Spinloop grammar.
- Allow daemon-local engine credentials for alias-derived starts, including credentials supplied by the resolved Spinloop's `.env`, `ENV`, or preset. This supersedes the rule that the node must never source a key itself. Alias-derived credentials must never appear in metadata, errors, logs, URLs, request fields, or API responses, and key files must remain private and instance-scoped.
- Keep explicit deploy-config start supported at `POST /v1/start`; alias start is an additional route, not a stored-config fallback. Keep `model stop` daemon-only with exactly one non-empty `instanceId` or explicit `all:true`. Top-level `spinloop serve` remains foreground and `up` preserves fleet dispatch.
- Require TLS and authentication for remote alias metadata/start access, preflight validation before network I/O, bounded fetches, and sanitised diagnostics. Other control API routes retain the `daemon-multi-engine` transport and authentication behaviour; optional daemon TLS is tracked in [spinloop#368](https://github.com/spinloop-ai/spinloop/issues/368). Remote source or preset credentials must not be exfiltrated through URLs or request fields.
- Update the OpenAPI contract, HTTP documentation, and tests for the new routes and security behaviour.

## Capabilities

### New Capabilities

- `daemon-alias-resolution`: daemon-local alias lookup and metadata, shared Spinloop/.env/ENV/preset resolution and deployment derivation, and remote-source preflight/redaction behaviour.

### Modified Capabilities

- `daemon-api`: add alias metadata/start routes while preserving explicit deploy-config start and the instance-scoped control API.
- `serve-daemon`: let the daemon start alias-derived instances without changing foreground `serve` or fleet-dispatching `up` behaviour.
- `engine-credentials`: permit daemon-local credentials for alias-derived starts while retaining private key files and strict non-disclosure.
- `daemon-api-contract`: describe and verify the alias routes, authentication, and safe response shapes in OpenAPI.

## Impact

The work affects the daemon supervisor and HTTP API, shared configuration/source/preset/deployment packages, CLI integration where resolution is reused, OpenAPI YAML, HTTP documentation, and Go tests. It depends on the unarchived `daemon-multi-engine` change for instance ownership, instance IDs, instance-scoped status/metrics/logs/stop, and per-instance credential files. Its artifacts must not be edited here; reconciliation is required so alias start returns an `instanceId`, uses the same instance manager, and does not reintroduce stored-config or stored-key fallback. The desktop app calls the daemon API directly; no CLI subprocess or secret export is required. Its daemon-API integration is delivered as a separate follow-up change.
