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
Deployment-independent credential and URL validation SHALL happen before source, preset, or network use when values are supplied by the caller or alias target. Unsupported credentials and malformed URLs SHALL fail closed.

#### Scenario: A credential-bearing daemon URL is rejected before I/O
- **WHEN** `--daemon-url` contains userinfo or a credential in another URL component
- **THEN** the command fails without reading a Spinloop, fetching a preset, or making a network request, and the error contains no userinfo or credential

#### Scenario: Unsupported engine credentials are refused
- **WHEN** an engine key is requested for a runner with no key-file option
- **THEN** the command fails before preset or daemon network I/O and does not print the key

### Requirement: Remote source references are fail-closed
Remote `PRESET` URLs SHALL be literal. Request-bound Spinloop `PARAM` and preset text SHALL NOT contain environment references. Safe expansion SHALL be allowed only for a local preset path whose resolved value remains local. Outbound source and daemon URLs SHALL be absolute HTTP(S).

#### Scenario: A file credential is refused for every runner
- **WHEN** any selected layer contains `api-key-file`, including a dashed spelling or a layer later overridden by a literal
- **THEN** the command refuses it before preset or daemon network I/O when the layer is known before the preset fetch

#### Scenario: Malformed BASEURL fails before preset I/O
- **WHEN** a Spinloop contains a malformed `BASEURL` or a credential-bearing URL
- **THEN** no preset or daemon request is made and the diagnostic contains no URL credential

#### Scenario: Remote PRESET expansion is refused
- **WHEN** a remote Spinloop names a `PRESET` through an environment reference that resolves to a remote URL
- **THEN** the preset and daemon requests are not made, even when the variable has a custom name

### Requirement: URL-valued parameters are validated
URL-valued `PARAM`, preset, and retained `ServeArgs` values SHALL be checked for userinfo and credential-bearing components in absolute, scheme-relative, bare, and encoded forms. Inline values and URL-capable `MODEL`/`BASEURL`/`PRESET` fields SHALL be checked before preset fetch; parsed preset values SHALL be checked before derivation, and retained `ServeArgs` SHALL be checked again at transport. Ordinary non-URL values SHALL NOT be rejected.

#### Scenario: Scheme-relative userinfo is refused before preset I/O
- **WHEN** `PARAM mmproj-url = //user:password@example.com/projector`
- **THEN** no preset or daemon request is made and no secret-bearing persistence occurs

#### Scenario: Encoded and bare URL forms are refused
- **WHEN** retained `ServeArgs` contains an encoded scheme-relative URL, encoded userinfo, or bare userinfo
- **THEN** the request is refused before transport and the diagnostic contains no credential

#### Scenario: Ordinary non-URL values remain valid
- **WHEN** parameters contain `org/model`, local paths, ordinary scalar values, or an email address
- **THEN** they are not rejected merely because they contain URL punctuation

### Requirement: Runner dialects and credential canonicalisation
Deployment derivation SHALL read context and final model fallback from the selected runner's own canonical vocabulary, including vLLM `max-model-len`/`hf-repo` and MTPLX `context-window`/`model`, and SHALL canonicalise credential flags before choosing or scrubbing them.

#### Scenario: vLLM context comes from max-model-len
- **WHEN** a vLLM preset supplies `max-model-len` without a Spinloop `CONTEXT`
- **THEN** the derived context size uses that value and the serve arguments do not lose it

#### Scenario: MTPLX context comes from context-window
- **WHEN** a MTPLX preset supplies `context-window` without a Spinloop `CONTEXT`
- **THEN** the derived context size uses that value

#### Scenario: MTPLX does not inherit llama.cpp's m alias
- **WHEN** a MTPLX preset contains `m = org/not-a-model` and no canonical `model` or Spinloop `MODEL`
- **THEN** derivation fails instead of treating `m` as the model and no daemon request is sent

#### Scenario: Credential aliases are recognised in the runner dialect
- **WHEN** a llama.cpp preset uses `hft` and a PARAM uses the canonical credential key
- **THEN** the later PARAM layer wins and no credential flag or value reaches serve arguments or output

### Requirement: Daemon authentication is internal
The CLI SHALL use the daemon bearer token only in the `Authorization` header. `start` MAY resolve the selected alias's layered `SPINLOOP_API_TOKEN`; tokenless loopback start is allowed only when no explicit credential source was selected. The token SHALL NOT be placed in deploy fields, URLs, arguments, JSON output, logs, or files.

#### Scenario: The daemon token stays out of the response and disk
- **WHEN** start uses a token from the selected alias's environment
- **THEN** the response and every file written by the client contain no token value

#### Scenario: Non-loopback authentication is explicit
- **WHEN** a non-loopback daemon is called without an explicit credential or authentication alias
- **THEN** the command fails with an actionable authentication error before sending a request

### Requirement: Read authentication is explicit
`list`, `metrics`, and `stop` SHALL require an explicitly selected `--auth-alias`, `--token-env`, or `--api-token-file` and SHALL NOT fall back to ambient `SPINLOOP_API_TOKEN`. An explicitly selected but empty credential SHALL fail.

#### Scenario: Ambient read token is not implicit authentication
- **WHEN** `list`, `metrics`, or `stop` has ambient `SPINLOOP_API_TOKEN` but no explicit token-source flag
- **THEN** the command reports that explicit authentication is required and sends no request

### Requirement: Engine credentials stay separate
An engine key SHALL be supplied by an explicitly named environment variable or by canonical literal credential parameters in the preset/PARAM layers. The key SHALL travel only in the start request's engine credential field, and credential flags SHALL be scrubbed from serve arguments.

#### Scenario: A literal preset credential is scrubbed
- **WHEN** a preset contains a literal `api-key`
- **THEN** the start request carries the engine key separately and the deploy config contains neither that flag nor its value

#### Scenario: An explicitly named environment credential is layered
- **WHEN** `--engine-key-env` names a variable set by process, `.env`, and `ENV`
- **THEN** the start request uses the `ENV` value without exposing it in output or arguments

### Requirement: Engine credential containment is recursive
Before transport, the CLI SHALL recursively compare decoded JSON values against every deploy-config field and derived engine argument. Only the designated `EngineAPIKey` field MAY contain the engine key; duplication anywhere else SHALL refuse the request. JSON escaping SHALL NOT bypass these checks.

#### Scenario: MODEL cannot contain the engine key
- **WHEN** `MODEL $ENGINE_KEY` or a literal model duplicates the selected engine key
- **THEN** the command fails before the daemon request and does not print the key

#### Scenario: Escaped JSON cannot hide a credential
- **WHEN** a request or successful response contains a credential using JSON escapes
- **THEN** decoded recursive comparison rejects it before output or, for a request, before transport

### Requirement: Instance operations require explicit targets
`list`, `metrics`, and `stop` SHALL NOT infer an alias or instance from previously started instances. `metrics` and `stop` SHALL require exactly one non-blank, unambiguous `--instance-id`; repeated flags, null, `..`, escaped path syntax, and credential-bearing IDs SHALL be rejected before a request. Stop SHALL NOT default to `all:true`.

#### Scenario: Stop without an instance fails before a request
- **WHEN** `stop` is invoked without `--instance-id`
- **THEN** it fails before any daemon request and never sends `all:true`

#### Scenario: Metrics does not guess from status
- **WHEN** metrics is invoked with a daemon that has previous instances but no explicit instance ID
- **THEN** it fails rather than selecting the most recent or only instance

### Requirement: Instance responses enforce the target contract
Stop SHALL first require a valid `GET /v1/engines` envelope containing the requested target and SHALL NOT call the singular stop route. A successful metrics or stop response SHALL be a non-empty object identifying exactly the requested instance; empty, null, aggregate, malformed, or different-instance responses SHALL fail. List SHALL require a valid instance envelope with valid instance IDs.

#### Scenario: Legacy singular stop is not used
- **WHEN** the daemon lacks the instance envelope or does not contain the requested target
- **THEN** no stop request is sent, even if the singular `/v1/stop` route would report success

#### Scenario: Empty or null responses are rejected
- **WHEN** metrics or stop receives an empty body, `null`, `{}`, a null ID, or an aggregate response
- **THEN** the command fails instead of reporting a successful instance mutation or read

### Requirement: Daemon and source requests do not follow redirects
Daemon start, stop, and read operations SHALL disable redirect following, including when a caller supplies an `http.Client`. Spinloop and preset fetches used by this boundary SHALL also refuse redirects so a redirect target cannot receive credentials or a request body.

#### Scenario: A cross-origin redirect is not followed
- **WHEN** a daemon or preset endpoint redirects to another origin
- **THEN** the target receives no request, Authorization header, or body and the operation fails

### Requirement: Failures do not leak secrets
Failures SHALL use generic non-sensitive diagnostics and SHALL NOT include credential values, environment values, URL userinfo, deploy configs, or secret-bearing response bodies. Request and response credential checks SHALL use structured recursive JSON/value comparison so escaped characters cannot bypass them. The client SHALL NOT write secret-bearing snapshots or config files. Flag-parse diagnostics SHALL NOT echo a supplied instance ID or other credential value.

#### Scenario: A daemon error cannot echo a credential
- **WHEN** a daemon returns an error containing a supplied token or engine key
- **THEN** the CLI replaces it with a generic sanitised diagnostic

#### Scenario: No snapshot is persisted
- **WHEN** resolution succeeds or fails
- **THEN** the client writes no Spinloop, preset, environment, token, or deploy-config snapshot
