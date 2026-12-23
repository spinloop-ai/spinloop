# Spec Delta

## ADDED Requirements

### Requirement: Alias metadata and start routes
The daemon SHALL expose `GET /v1/aliases/{alias}` for safe alias metadata and `POST /v1/aliases/{alias}/start` for an alias-derived start. The start response SHALL include the new `instanceId`; an unknown alias SHALL produce an actionable not-found response and allocate nothing.

#### Scenario: Metadata route is available
- **WHEN** a caller requests metadata for a registered alias
- **THEN** the daemon returns the alias metadata without requiring a CLI subprocess

#### Scenario: Alias start returns an instance
- **WHEN** an alias start succeeds
- **THEN** the response contains the new instance ID and the instance's initial status

#### Scenario: Unknown alias allocates nothing
- **WHEN** the requested alias is not registered
- **THEN** the daemon returns 404 with a repair hint and creates no instance or credential file

### Requirement: Explicit deploy-config start is preserved
`POST /v1/start` SHALL continue to accept a complete deploy-config request body and SHALL NOT resolve an alias or use a stored config or stored key as a fallback. Alias-derived start SHALL be available only through the alias start route; the metadata route SHALL be read-only and SHALL NOT start an engine.

#### Scenario: Explicit start still works
- **WHEN** a caller sends a valid deploy config to `POST /v1/start`
- **THEN** the daemon validates and starts that explicit workload and returns its instance ID

#### Scenario: Bare explicit start remains actionable
- **WHEN** a caller sends an empty body to `POST /v1/start`
- **THEN** the daemon returns 400 naming the required deploy-config body and starts nothing

### Requirement: Remote alias API requires transport security
Remote daemon access to alias metadata or start SHALL require TLS and the configured bearer authentication. A request that fails authentication or transport validation SHALL be rejected before alias resolution, source fetching, or engine allocation. Other control API routes retain the `daemon-multi-engine` transport and authentication behaviour; optional daemon TLS is tracked in spinloop#368.

#### Scenario: Plain remote HTTP is refused
- **WHEN** a remote caller uses plaintext HTTP for an alias route
- **THEN** the daemon refuses the connection without resolving the alias or starting an engine

#### Scenario: Missing authentication has no side effects
- **WHEN** an alias request lacks the configured bearer token
- **THEN** the daemon returns 401 and performs no source fetch or engine allocation

### Requirement: Alias request preflight is sanitised
Before network I/O, the daemon SHALL validate the alias name, request body, and source-reference policy. Errors and request summaries SHALL contain only sanitised diagnostics and SHALL NOT contain credentials, credential-bearing URLs, or request or response bodies.

#### Scenario: Malformed alias request does not fetch
- **WHEN** an alias request has an invalid name or body
- **THEN** the daemon returns a sanitised 400 response and makes no network request

#### Scenario: Diagnostics do not echo secrets
- **WHEN** source resolution fails after a credential-bearing reference was supplied
- **THEN** the API error and log summary redact the credential and credential-bearing URL
