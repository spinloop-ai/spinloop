# Design

## Context

The daemon currently accepts explicit deploy configurations but does not resolve aliases registered on its own machine. The instance manager and instance-scoped API are supplied by the separate `daemon-multi-engine` change. Existing Go packages already cover Spinloop parsing, alias configuration, source/preset fetching, and deployment derivation; the desktop app should call the daemon API directly rather than reproduce that logic in Swift.

## Goals / Non-Goals

**Goals:**

- Resolve daemon-local aliases and derive one validated deployment for an alias start.
- Reuse existing Go parsing, source/preset resolution, environment layering, and deployment derivation where they overlap.
- Expose safe alias metadata and alias start routes while preserving explicit deploy-config start.
- Keep credentials instance-scoped, private, and undisclosed in metadata, errors, logs, URLs, and API fields.
- Preserve foreground `serve`, fleet-dispatching `up`, and explicit instance stop behaviour.

**Non-Goals:**

- Reading a client's working-directory Spinloop or a fleet file on the daemon.
- Stored-config or stored-key fallback for later starts.
- A second Spinloop grammar or a Swift implementation of Spinloop resolution.
- Changes to the desktop repository or the `daemon-multi-engine` artifacts.

## Decisions

### Shared resolution, one snapshot

Add a small shared resolver package alongside the existing `internal/config`, `internal/spinloop`, `internal/spinloopsrc`, `internal/preset`, and `internal/inference` packages. It composes those packages rather than introducing another grammar. Alias registration, source content, environment layering, and preset content are read once per operation; derivation uses that same snapshot. The CLI and daemon call the shared resolver, while their executors remain separate.

### Explicit alias API

Add `GET /v1/aliases/{alias}` for allow-listed, non-secret metadata and `POST /v1/aliases/{alias}/start` for alias-derived start. Keep `POST /v1/start` unchanged for complete deploy configs. Validate alias shape and request shape before registry or network access; unknown aliases return an actionable 404 and allocate nothing. Alias start uses the existing instance manager and returns the new `instanceId`.

### Daemon-local credentials are an alias-start exception

Explicit deploy-config starts retain client-supplied credentials and never inherit node credentials. Alias-derived starts may use credentials from the resolved daemon-local Spinloop, `.env`, `ENV`, or preset. Each such credential gets a dedicated owner-only key file for the new instance, passed to the engine by path. Credentials are never reused as a global fallback or returned to callers. Structured value checks, rather than raw substring checks, prevent credential containment bypasses through JSON escaping.

### Security before I/O

Remote alias metadata/start operations require TLS and bearer authentication before alias resolution, source fetching, or engine allocation. Other control API routes retain the `daemon-multi-engine` transport and authentication behaviour; optional daemon TLS is tracked in [spinloop#368](https://github.com/spinloop-ai/spinloop/issues/368). Deployment must terminate TLS at a reverse proxy or provide a TLS listener; the daemon's plain HTTP listener must not be exposed directly to remote alias clients. Validate source and preset references, including scheme-relative and encoded URL forms, before fetching. Reject credential-bearing outbound URLs and references, bound fetch timeouts and response sizes, and do not follow redirects that could forward credentials. Errors and logs use sanitised diagnostics without request bodies, response bodies, credentials, or credential-bearing URLs. The separate desktop client preflights every daemon operation and every redirect target before token resolution or transport.

### Lifecycle boundaries remain narrow

Alias start allocates through the same instance manager as explicit start and does not displace another instance. Top-level `spinloop serve` remains the foreground executor, and `up` retains fleet-first dispatch. Stop remains daemon-only with exactly one non-empty `instanceId` or explicit `all:true`.

## Risks / Trade-offs

- Daemon becomes configuration-aware → keep alias routes explicit and authenticated, restrict configuration discovery, and test that no client working-directory Spinloop or fleet file is read.
- Remote sources can exfiltrate credentials → reject unsafe URL forms and secret references before fetch, bound fetches, block credential-forwarding redirects, and use canary-secret tests.
- Alias metadata can leak configuration → use an allow-listed response schema and OpenAPI drift tests rather than serialising resolved configuration.
- Multiple instances can share key-file state → allocate and clean up one owner-only key file per instance without replacing another instance's file.
- The change depends on unarchived `daemon-multi-engine` work → reconcile and land the instance API and alias API together without editing that change's artifacts.

## Migration Plan

Deploy the daemon and its consumers together. Alias routes are additive; explicit deploy-config start remains available. Desktop clients can migrate to alias metadata/start routes without receiving credentials. Rollback disables the alias routes without restoring stored-config or stored-key fallback. Archive this change only after review and verification, and keep the `daemon-multi-engine` change un-archived until its own review is complete.
