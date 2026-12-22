# Spec Delta

## MODIFIED Requirements

### Requirement: The caller supplies the engine's key
For an explicit deploy-config start, the client SHALL supply the API key that engine is gated with in the start request, and the node SHALL NOT source a key from another start. An alias-derived start SHALL be allowed to source a credential from the resolved daemon-local Spinloop's `.env`, `ENV`, or preset; this exception does not permit credential disclosure.

#### Scenario: A start request gates the engine
- **WHEN** an explicit start request carries an engine API key
- **THEN** the engine is started requiring that key, and reports itself as requiring one

#### Scenario: The node supplies no key of its own
- **WHEN** an explicit deploy-config start carries no key and the node's own environment holds one
- **THEN** the explicit instance starts ungated: the node's environment is not a source

#### Scenario: An alias start can use its local credential
- **WHEN** an alias-derived start resolves a Spinloop whose local `.env`, `ENV`, or preset supplies an engine credential
- **THEN** the daemon uses that credential for the new instance without returning its value

### Requirement: A keyless start starts an ungated engine
An explicit deploy-config start that carries no engine API key SHALL start an ungated engine. An alias-derived start SHALL use a credential from its resolved daemon-local Spinloop configuration when one is present, and SHALL NOT inherit a credential from another start.

#### Scenario: No key starts an ungated engine
- **WHEN** an explicit deploy-config start carries no engine API key
- **THEN** the engine starts accepting unauthenticated requests, and reports that it requires no key

#### Scenario: An alias without a local credential stays ungated
- **WHEN** an alias-derived start resolves no engine credential
- **THEN** that instance starts ungated and does not reuse another instance's key

## ADDED Requirements

### Requirement: Locally sourced key files are private and instance-scoped
A credential sourced from a daemon-local Spinloop SHALL be written to an owner-only key file dedicated to the new instance and passed to the engine as a path, never as a literal command-line value. One instance's key file SHALL NOT replace another running instance's key file.

#### Scenario: The local key file is private
- **WHEN** the daemon writes a credential from a resolved Spinloop
- **THEN** the key file is readable only by the daemon user and belongs to the new instance

#### Scenario: The process list contains only a path
- **WHEN** an alias-derived engine starts with a local credential
- **THEN** its command line carries the key-file path and not the credential value

### Requirement: Local credentials are never disclosed
A daemon-local credential SHALL NOT appear in alias metadata, start responses, errors, API request or response fields, request summaries, engine logs, or daemon logs. Source URLs SHALL be redacted when they could contain a credential.

#### Scenario: Metadata and errors redact credentials
- **WHEN** alias metadata or a failed alias start involves a credential-bearing source
- **THEN** no response, error, or log contains the credential or credential-bearing URL

#### Scenario: API responses never return the key
- **WHEN** any alias or engine endpoint is called for a gated instance
- **THEN** the response reports only whether a key is required and never carries its value

### Requirement: Local credentials are not a stored fallback
A credential derived from a daemon-local Spinloop SHALL be used only for the alias-derived start that resolved it and SHALL NOT be persisted as a global daemon config or key fallback. A later explicit start SHALL NOT inherit it.

#### Scenario: A later explicit start does not inherit the local key
- **WHEN** an alias start uses a local credential and a later explicit deploy-config start carries no key
- **THEN** the later instance starts ungated and the alias instance retains its own credential

#### Scenario: Alias derivation is not global persistence
- **WHEN** an alias start derives a config and credential
- **THEN** no global stored config or stored key is created for subsequent starts
