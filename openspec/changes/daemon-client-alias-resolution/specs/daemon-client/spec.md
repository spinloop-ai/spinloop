# Spec Delta

## Purpose

Defines the CLI-owned boundary a desktop client uses to resolve Spinloop aliases, resolve credentials without exposing them, and drive instance-scoped daemon operations as JSON.

## ADDED Requirements

### Requirement: A narrow JSON command surface
`spinloop daemon-client` SHALL provide `start`, `list`, `metrics`, and `stop` operations. Successful stdout SHALL contain only the daemon response JSON, with no deploy config, environment, token, or diagnostic wrapper.

#### Scenario: Start returns only status
- **WHEN** a start request succeeds
- **THEN** stdout decodes as the daemon's status response and contains no deploy config or credential field

#### Scenario: List returns the daemon's instance envelope
- **WHEN** `list` succeeds
- **THEN** stdout decodes as the daemon's engine-list response and contains only instance statuses

### Requirement: Start derives one snapshot
`start` SHALL read the selected Spinloop and its preset once and derive the deploy config and engine credential from that same snapshot, without a separate dry-run fetch or a second derivation.

#### Scenario: A changing remote source is not fetched twice
- **WHEN** a remote Spinloop and preset are each served by a changing test endpoint
- **THEN** each source is fetched once and the request is derived from those bytes

### Requirement: Alias and environment precedence
Alias resolution SHALL use the explicit `SPINLOOP_CONFIG_DIR` verbatim. Process environment SHALL override the adjacent `.env`, and Spinloop `ENV` SHALL override both; the explicit config directory SHALL be reasserted after layering so it cannot be redirected by either file layer.

#### Scenario: The explicit config directory survives layering
- **WHEN** the adjacent `.env` and `ENV` instructions name another config directory
- **THEN** the alias registry is read from the originally explicit directory and that directory remains in force

#### Scenario: Environment layers have the established precedence
- **WHEN** process, `.env`, and `ENV` values name different credentials
- **THEN** the `ENV` value wins, then the process value, then the `.env` value

### Requirement: Preflight fails closed
Deployment-independent credential and URL-userinfo validation SHALL happen before source, preset, or network use when those values are supplied by the caller or alias target. Unsupported credentials and malformed credential-bearing URLs SHALL fail with sanitised errors and zero network requests.

#### Scenario: A credential-bearing daemon URL is rejected before I/O
- **WHEN** `--daemon-url` contains userinfo
- **THEN** the command fails without reading a Spinloop, fetching a preset, or making a network request, and the error contains no userinfo

#### Scenario: Unsupported engine credentials are refused
- **WHEN** an engine key is requested for a runner with no key-file option
- **THEN** the command fails before preset or daemon network I/O and does not print the key

### Requirement: Runner dialects and credential canonicalisation
Deployment derivation SHALL read context from the runner's own vocabulary, including vLLM `max-model-len` and MTPLX `context-window`, and SHALL canonicalise credential flags before choosing or scrubbing them.

#### Scenario: vLLM context comes from max-model-len
- **WHEN** a vLLM preset supplies `max-model-len` without a Spinloop `CONTEXT`
- **THEN** the derived context size uses that value and the serve arguments do not lose it

#### Scenario: MTPLX context comes from context-window
- **WHEN** a MTPLX preset supplies `context-window` without a Spinloop `CONTEXT`
- **THEN** the derived context size uses that value

#### Scenario: Credential aliases are recognised in the runner dialect
- **WHEN** a llama.cpp preset uses `hft` and a PARAM uses the canonical credential key
- **THEN** the later PARAM layer wins and no credential flag or value reaches serve arguments or output

### Requirement: Daemon authentication is internal
The CLI SHALL resolve `SPINLOOP_API_TOKEN` internally and use it only as the daemon `Authorization` bearer token. It SHALL NOT place that token in deploy fields, URLs, arguments, JSON output, logs, or files. An explicitly selected authentication alias or token file may supply it; tokenless loopback MAY send no Authorization header.

#### Scenario: The daemon token stays out of the response and disk
- **WHEN** start uses a token from the selected alias's environment
- **THEN** the response and every file written by the client contain no token value

#### Scenario: Non-loopback authentication is explicit
- **WHEN** a non-loopback daemon is called without an explicit credential or authentication alias
- **THEN** the command fails with an actionable authentication error before sending a request

### Requirement: Engine credentials stay separate
An engine key SHALL be supplied by an explicitly named environment variable or by canonical literal credential parameters in the preset/PARAM layers. The key SHALL travel only in the start request's engine credential field, credential flags SHALL be scrubbed from serve arguments, and literal engine credentials SHALL NOT be printed or written by the client.

#### Scenario: A literal preset credential is scrubbed
- **WHEN** a preset contains a literal `api-key`
- **THEN** the start request carries the engine key separately and the deploy config contains neither that flag nor its value

#### Scenario: An explicitly named environment credential is layered
- **WHEN** `--engine-key-env` names a variable set by process, `.env`, and `ENV`
- **THEN** the start request uses the `ENV` value without exposing it in output or arguments

### Requirement: Instance operations require explicit targets
`list`, `metrics`, and `stop` SHALL NOT infer an alias or instance from previously started instances. `metrics` and `stop` SHALL require a non-blank, unambiguous `--instance-id`; stop SHALL NOT accept or default to `all:true`.

#### Scenario: Stop without an instance fails before a request
- **WHEN** `stop` is invoked without `--instance-id`
- **THEN** it fails before any daemon request and never sends `all:true`

#### Scenario: Metrics does not guess from status
- **WHEN** metrics is invoked with a daemon that has previous instances but no explicit instance ID
- **THEN** it fails rather than selecting the most recent or only instance

### Requirement: Failures do not leak secrets
Failures SHALL use generic non-sensitive diagnostics and SHALL NOT include credential values, environment values, URL userinfo, deploy configs, or secret-bearing response bodies. The client SHALL NOT write secret-bearing snapshots or config files.

#### Scenario: A daemon error cannot echo a credential
- **WHEN** a daemon returns an error containing a supplied token or engine key
- **THEN** the CLI replaces it with a generic sanitised diagnostic

#### Scenario: No snapshot is persisted
- **WHEN** resolution succeeds or fails
- **THEN** the client writes no Spinloop, preset, environment, token, or deploy-config snapshot
