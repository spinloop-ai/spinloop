# daemon-alias-resolution Specification

## Purpose

Defines how a daemon resolves aliases registered on its own machine and turns the resolved Spinloop configuration into a safe, observable deployment request without exposing local credentials.

## Requirements

### Requirement: Daemon-local alias lookup
The daemon SHALL resolve an alias supplied to its alias API from the alias registry in spinloop's own config on the daemon's machine. A path-shaped or URL-shaped API value SHALL NOT trigger a registry lookup; alias start SHALL use the resolved local Spinloop source and SHALL NOT read a fleet file or a client's working-directory Spinloop.

#### Scenario: Alias resolves on the daemon
- **WHEN** an alias API request names a registered alias
- **THEN** the daemon uses the registry target stored on the daemon machine

#### Scenario: A path is not an alias lookup
- **WHEN** an alias API value contains a path separator or is a URL
- **THEN** the daemon rejects it as an alias name and performs no registry lookup

### Requirement: Alias metadata is safe and useful
`GET /v1/aliases/{alias}` SHALL return the alias name, resolved source kind, and non-secret deployment metadata needed by a direct client, such as provider, model, served name, context, and whether the source is local or remote. The response SHALL omit credentials, credential values, raw `.env`/`ENV`/preset contents, and credential-bearing URLs.

#### Scenario: Metadata describes the deployment
- **WHEN** a registered alias resolves to a valid Spinloop
- **THEN** the metadata identifies the alias and its derived deployment without requiring a CLI subprocess

#### Scenario: Metadata does not disclose secrets
- **WHEN** the resolved Spinloop, its `.env`, its `ENV`, or its preset contains an engine credential
- **THEN** no metadata field, error, or log contains the credential or a credential-bearing source URL

### Requirement: Alias start derives a complete deployment
`POST /v1/aliases/{alias}/start` SHALL resolve the alias, layer the daemon's local `.env` and `ENV` instructions, read the selected preset when required, resolve environment references, and derive a validated deploy config before allocating an engine instance. The derived config SHALL be used only for that start and SHALL NOT be persisted as a global daemon fallback.

#### Scenario: Alias start starts the derived workload
- **WHEN** a valid alias start request arrives and the daemon can derive a servable deployment
- **THEN** the daemon starts a new instance with that deployment and returns its `instanceId`

#### Scenario: Invalid alias configuration allocates nothing
- **WHEN** alias resolution, source fetching, preset parsing, environment resolution, or deploy-config validation fails
- **THEN** the response is an actionable error and no instance, config, or key file is allocated

### Requirement: Shared resolution and derivation
The daemon and CLI SHALL use the same Go Spinloop parsing, source/preset resolution, environment layering, and deployment-derivation behaviour where those operations overlap. The daemon SHALL NOT implement a second Spinloop grammar or silently apply different precedence rules.

#### Scenario: CLI and daemon derive the same deployment
- **WHEN** the same registered Spinloop and daemon-local environment are used by both paths
- **THEN** both paths derive the same runner, model, served name, context, parallelism, and serve arguments

#### Scenario: Existing grammar remains authoritative
- **WHEN** a Spinloop uses an existing instruction or environment-reference form
- **THEN** the shared parser and resolver handle it with the established CLI behaviour

### Requirement: Alias start reuses foreground command construction
Alias start SHALL use the same argv builder as foreground `spinloop serve`, using the resolver's resolved params and parsed preset snapshot rather than a second source read or a lossy deploy-config round trip. Literal credential flags SHALL be removed from that argv and supplied through the daemon's existing key-file path.

#### Scenario: Repo and file model flags survive
- **WHEN** a Spinloop supplies `PARAM hf` and `PARAM hff`
- **THEN** the launched argv contains both `--hf-repo` and `--hf-file`, not a standalone `--model` collapse

#### Scenario: Alias credentials stay out of argv
- **WHEN** the resolved Spinloop or preset contains an engine credential
- **THEN** the credential is absent from argv and is handled only by the daemon's key-file mechanism

### Requirement: Remote alias access is preflighted and bounded
Remote alias metadata/start access SHALL require TLS and authentication; other control API routes retain the `daemon-multi-engine` behaviour, with optional daemon TLS tracked in spinloop#368. Before network I/O, the daemon SHALL validate the alias, source references, and request shape; fetches SHALL have fixed timeouts and response-size limits. Diagnostics SHALL be sanitised and SHALL NOT include credentials, credential-bearing URLs, request bodies, or response bodies.

#### Scenario: Unsafe remote request is refused before I/O
- **WHEN** a remote alias request is malformed, unauthenticated, or names an unsafe source
- **THEN** the daemon refuses it before making the network request and returns a sanitised error

#### Scenario: Remote fetches remain bounded
- **WHEN** a remote Spinloop or preset fetch times out, returns a non-2xx status, or exceeds its size limit
- **THEN** the daemon fails without unbounded buffering and does not disclose source credentials

### Requirement: Alias start is instance-scoped
Alias start SHALL use the daemon's instance manager and return the new instance's ID. It SHALL NOT displace another running instance, and stop, status, metrics, and logs SHALL continue to use the explicit instance-scoped API from `daemon-multi-engine`.

#### Scenario: Alias start coexists with another instance
- **WHEN** an alias start creates an instance while another instance is running
- **THEN** both instances remain independently addressable and the alias start returns its own ID

#### Scenario: Stop remains explicit
- **WHEN** a caller stops an engine without an instance ID or explicit `all:true`
- **THEN** the daemon rejects the request and stops nothing

### Requirement: Daemon lists aliases with safe metadata
The daemon SHALL list aliases from its own registry through `GET /v1/aliases`, returning deterministic allow-listed metadata without reading a client's registry, source contents, credentials, serve arguments, or credential-bearing URLs. Every entry SHALL have `status: "ok"` or `"missing"`; failed entries SHALL contain only `alias` and `status`.

#### Scenario: List uses the daemon registry
- **WHEN** the client has a different alias registry or Spinloop files
- **THEN** only aliases registered on the daemon are returned

#### Scenario: Metadata does not disclose secrets
- **WHEN** an alias source contains an engine credential or credential-bearing URL
- **THEN** no metadata field, error, or log contains that credential or URL

#### Scenario: Resolution failure returns no partial list
- **WHEN** any registered alias cannot be resolved
- **THEN** the response is a complete list with that alias marked `status: "missing"` and no resolver details, while other aliases remain listed
