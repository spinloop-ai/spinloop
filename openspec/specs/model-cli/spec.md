# model-cli Specification

## Purpose

Defines the detailed `spinloop model` command family for explicit daemon operations while preserving the simpler foreground and fleet-aware convenience commands.

## Requirements

### Requirement: The model command group is daemon-only
`spinloop model` SHALL provide `serve`, `stop`, `status`, and `ls` subcommands for daemon operations. `model serve` SHALL NOT run an engine in the foreground, and no subcommand SHALL directly stop a foreground process.

#### Scenario: Model serve never runs foreground
- **WHEN** a user invokes `spinloop model serve` with valid explicit deployment parameters
- **THEN** the command calls the daemon and starts no foreground process

#### Scenario: Foreground ownership stays with serve
- **WHEN** a user runs top-level `spinloop serve`
- **THEN** the existing foreground engine launcher runs with its existing signal and supervision behaviour

### Requirement: Daemon URL resolution has explicit precedence
For HTTP(S) daemon URLs, model commands SHALL resolve the URL from `--daemon`, then `SPINLOOP_DAEMON_URL`, then `http://127.0.0.1:4242`. An explicit flag SHALL override the environment variable, and the environment variable SHALL override the loopback default. UDS endpoint selection is defined separately below.

#### Scenario: Flag overrides environment
- **WHEN** `--daemon` and `SPINLOOP_DAEMON_URL` are both supplied
- **THEN** the command uses the flag value

#### Scenario: Environment overrides the default
- **WHEN** `--daemon` is omitted and `SPINLOOP_DAEMON_URL` is set
- **THEN** the command uses the environment value

#### Scenario: Loopback is the final default
- **WHEN** neither `--daemon` nor `SPINLOOP_DAEMON_URL` is supplied
- **THEN** the command uses `http://127.0.0.1:4242`

### Requirement: Model status reads daemon instances
`model status` SHALL be read-only and SHALL accept an optional `--instance-id`. Without an ID it SHALL list all daemon instances; with an ID it SHALL return only that instance.

#### Scenario: List all instances
- **WHEN** a user runs `spinloop model status` without an instance ID
- **THEN** the command reads the daemon's instance list and returns its raw JSON

#### Scenario: Read one instance
- **WHEN** a user supplies `--instance-id`
- **THEN** the command reads that instance and requires the response to identify it

#### Scenario: Blank instance ID is refused
- **WHEN** a user supplies a blank instance ID
- **THEN** the command fails before making a request

### Requirement: Model ls lists daemon aliases
`model ls` SHALL be read-only and SHALL use the daemon's alias-list route rather than reading the client's alias registry. It SHALL return the daemon's raw JSON alias list with safe deployment metadata and per-alias resolution status.

#### Scenario: List aliases
- **WHEN** a user runs `spinloop model ls`
- **THEN** the command reads the daemon's alias list and returns its raw JSON

#### Scenario: Client registry is not read
- **WHEN** the client has a different alias registry or Spinloop files
- **THEN** only the daemon's registered aliases and metadata are returned

### Requirement: Model serve accepts an explicit deployment
`model serve` SHALL accept `--runner`, `--model`, `--context`, `--parallel`, `--served-name`, `--base-url`, repeatable `--param`, and `--engine-key-env`, and translate them into the existing explicit start request.

#### Scenario: Explicit parameters start an instance
- **WHEN** a user supplies a daemon URL and a valid explicit deployment
- **THEN** the command sends the explicit start request and returns the daemon's instance ID and initial status

#### Scenario: Runner parameters use the selected dialect
- **WHEN** a user supplies `--param` values for the selected runner
- **THEN** they are rendered using that runner's existing flag vocabulary and typed options take precedence

#### Scenario: Missing or invalid input is actionable
- **WHEN** required deployment values are missing or invalid, or the resolved daemon URL is invalid
- **THEN** the command fails before making a start request or allocating an instance

#### Scenario: Context remains explicit
- **WHEN** a user supplies `--context` and `--parallel` without a preset or Spinloop
- **THEN** the request carries those explicit values without inferring preset-origin context behaviour

### Requirement: Model serve starts daemon-local aliases
`model serve` SHALL accept one daemon-local alias as a single positional argument or `--alias`. Alias mode SHALL call `POST /v1/aliases/{alias}/start` without a deploy config or engine credential, delegate resolution to the daemon, and reject explicit deployment flags rather than silently ignoring them.

#### Scenario: Positional alias starts through the daemon
- **WHEN** a user supplies one positional alias
- **THEN** the command calls the daemon's alias-start route and returns its instance ID and initial status

#### Scenario: Alias flag starts through the daemon
- **WHEN** a user supplies `--alias` instead of a positional alias
- **THEN** the command uses the same daemon-local alias-start route

#### Scenario: Alias and explicit flags are not mixed
- **WHEN** alias mode is combined with an explicit deployment flag or both alias forms
- **THEN** the command fails before making a start request

#### Scenario: Client registry is not read
- **WHEN** alias mode is used with a different client registry or source files
- **THEN** only the daemon's registered alias is resolved

### Requirement: Explicit model serve does not read sources or stored state
In explicit deployment mode, `model serve` SHALL NOT read a Spinloop, alias registry, Spinloop environment file, preset, fleet file, stored deployment, or stored key. It SHALL NOT environment-expand `--param` values or use a stored config or key as a fallback.

#### Scenario: Explicit source files are not read
- **WHEN** an explicit model start is requested in a directory containing Spinloop, preset, environment, and fleet files
- **THEN** the client reads none of those files and uses no stored deployment or key

#### Scenario: Engine key is explicit
- **WHEN** `--engine-key-env` names a variable containing an engine key
- **THEN** the key is sent only in the start request and the CLI does not write it to output, URLs, logs, or disk; existing daemon-side per-instance handling is unchanged

### Requirement: Model commands authenticate explicitly
Model commands SHALL accept mutually exclusive `--api-token-file` and `--token-env` daemon credential sources and SHALL NOT use ambient `SPINLOOP_API_TOKEN` as an implicit client fallback. Loopback HTTP and permitted owner-only UDS may be tokenless; non-loopback calls SHALL require HTTPS and an explicitly selected bearer token. A configured bearer token SHALL be enforced on UDS requests.

#### Scenario: Explicit token source is used
- **WHEN** a user supplies `--api-token-file` or `--token-env`
- **THEN** the token is used only in the Authorization header and is not disclosed in output or errors

#### Scenario: Ambient token is not a fallback
- **WHEN** an authenticated daemon is called without an explicit token source but with ambient `SPINLOOP_API_TOKEN`
- **THEN** the command fails before sending a request

#### Scenario: Remote plain HTTP is refused
- **WHEN** a model command uses a non-loopback plain HTTP daemon URL
- **THEN** it fails before transport

### Requirement: Model commands use safe bounded transport
For HTTP(S) endpoints, the resolved daemon URL SHALL be an absolute HTTP(S) URL without userinfo, query, fragment, or credential references. UDS endpoints SHALL follow the Unix socket endpoint and authentication requirements below. Model commands SHALL refuse redirects, bound response handling, and sanitise daemon errors so credentials and response bodies are not disclosed.

#### Scenario: Credential-bearing URL is refused
- **WHEN** the resolved daemon URL contains userinfo or another credential reference
- **THEN** the command fails before transport without echoing the credential

#### Scenario: Redirect is not followed
- **WHEN** the daemon responds with a redirect
- **THEN** the command fails without forwarding the Authorization header or request body

#### Scenario: Oversized response is bounded
- **WHEN** the daemon returns more than the client's response limit
- **THEN** the command fails without buffering the entire response

#### Scenario: Timeout outcome is uncertain
- **WHEN** a request times out or is cancelled after it may have reached the daemon
- **THEN** the command reports that its outcome is uncertain rather than claiming it did not happen

### Requirement: Model stop requires one explicit target
`model stop` SHALL require exactly one of `--instance-id ID` or `--all` and SHALL send the existing explicit stop request. It SHALL NOT stop instances by default or accept an ambiguous target.

#### Scenario: One instance is stopped
- **WHEN** a user supplies a daemon URL and one non-empty instance ID
- **THEN** only that instance is stopped and the daemon's stop response is returned

#### Scenario: Stop all is explicit
- **WHEN** a user supplies a daemon URL and `--all`
- **THEN** the request explicitly targets all instances on that daemon

#### Scenario: Missing or ambiguous targets are refused
- **WHEN** neither target is supplied or both targets are supplied
- **THEN** the command fails before sending a stop request

#### Scenario: Empty or false targets are refused
- **WHEN** the instance ID is blank or `--all=false` is supplied without an instance ID
- **THEN** the command fails before sending a stop request

### Requirement: Model stop asks for confirmation
Stopping an engine SHALL ask for confirmation on stderr and default to declining. `--yes` SHALL skip the prompt for unattended use. A declined or abandoned prompt SHALL send no request.

#### Scenario: Declined confirmation changes nothing
- **WHEN** the user declines or abandons the stop confirmation
- **THEN** nothing is sent and the command says nothing was done

#### Scenario: Unattended stop skips the prompt
- **WHEN** the user supplies `--yes` with an explicit stop target
- **THEN** the stop request proceeds without a prompt

### Requirement: The alpha serve API flags are removed
`spinloop serve` SHALL NOT accept `-a`, `--api`, or the API-only `--api-addr` flag. Uses of those flags SHALL fail as unknown flags, with no compatibility alias or special migration hint.

#### Scenario: Removed API flag fails
- **WHEN** a user runs `spinloop serve --api`
- **THEN** the command fails as an unknown flag and starts no API listener

#### Scenario: Plain serve remains foreground
- **WHEN** a user runs `spinloop serve` without the removed flags
- **THEN** the engine runs in the foreground without a control API listener

### Requirement: Convenience commands retain their boundaries
Top-level `spinloop serve` SHALL remain a foreground engine launcher, and `spinloop up` SHALL retain fleet-first dispatch with a `serve` fallback. They SHALL NOT become daemon supervisors or bypass fleet selection.

#### Scenario: Up still chooses the fleet
- **WHEN** `spinloop up` runs in a directory containing both `fleet.yaml` and a Spinloop
- **THEN** the fleet is started and the local Spinloop is not used for dispatch

#### Scenario: Up falls back to foreground serve
- **WHEN** `spinloop up` runs without `fleet.yaml`
- **THEN** it resolves and runs the Spinloop through the existing foreground serve path

### Requirement: Model command output and credentials stay safe
Model commands SHALL write the daemon's JSON result to stdout with diagnostics on stderr. Long operations SHALL report their current situation on stderr. The CLI SHALL NOT persist credentials or include them in URLs, logs, or error messages.

#### Scenario: Daemon result is machine readable
- **WHEN** a model command succeeds and its output is captured
- **THEN** stdout contains only the raw daemon result and progress or warnings are written to stderr

#### Scenario: Long operation keeps reporting
- **WHEN** a model operation takes longer than a few seconds
- **THEN** stderr reports its current situation and redirected output contains no spinner or escape sequences

#### Scenario: Credentials are not disclosed
- **WHEN** a daemon or engine credential is supplied through an explicit process or file mechanism
- **THEN** the CLI does not write the credential to disk, stdout, stderr, URLs, or logs; existing daemon-side handling is unchanged

### Requirement: Model command help and completion follow CLI conventions
Model command help SHALL use the existing lowercase imperative, British-English CLI conventions, and completion SHALL remain silent and error-free when configuration or a daemon is unavailable.

#### Scenario: New commands read like existing commands
- **WHEN** a user reads `spinloop model` or its subcommand help
- **THEN** the descriptions follow the existing CLI wording conventions

#### Scenario: Completion fails silently
- **WHEN** completion is requested while the daemon or configuration cannot be read
- **THEN** no candidates, error, or diagnostic is written

### Requirement: Model Unix socket endpoint selection
Model commands SHALL accept `--daemon` and `SPINLOOP_DAEMON_URL` with HTTP(S) or `unix://`/`unix:` endpoints, with the flag overriding the environment and the loopback default when neither is set. The legacy `--daemon-socket` and `SPINLOOP_DAEMON_SOCKET` settings SHALL remain supported as hidden compatibility options; a daemon URL together with either legacy socket setting SHALL fail as a conflict.

#### Scenario: Daemon flag accepts UDS URL forms
- **WHEN** `--daemon` is `unix://<path>` or `unix:<path>`
- **THEN** the command uses that socket path without TCP fallback

#### Scenario: Daemon URL environment accepts UDS forms
- **WHEN** `SPINLOOP_DAEMON_URL` is a `unix:` endpoint and no `--daemon` flag is supplied
- **THEN** the command uses the environment socket path

#### Scenario: Socket flag overrides socket environment
- **WHEN** both `--daemon-socket` and `SPINLOOP_DAEMON_SOCKET` are supplied
- **THEN** the command uses the flag value

#### Scenario: URL and socket settings conflict
- **WHEN** a daemon URL is supplied together with either socket setting
- **THEN** the command fails before transport rather than choosing a transport silently

#### Scenario: URL behaviour is preserved without sockets
- **WHEN** neither socket setting is supplied
- **THEN** `--daemon`, `SPINLOOP_DAEMON_URL`, and the loopback default retain their existing precedence

### Requirement: Model Unix socket authentication and transport
UDS model calls SHALL use the existing bounded HTTP JSON behaviour, including redirect refusal and explicit token sources. Tokenless UDS SHALL be allowed only when the client verifies that the socket and parent directory are owner-only; a configured bearer token SHALL be used when explicitly selected, and ambient `SPINLOOP_API_TOKEN` SHALL NOT be used implicitly.

#### Scenario: Private tokenless UDS is allowed
- **WHEN** no token source is selected and the model client verifies an owner-only UDS socket and parent directory
- **THEN** the command sends the request without an Authorization header

#### Scenario: Unsafe tokenless UDS is refused
- **WHEN** no token source is selected and the socket or parent directory is not owner-only
- **THEN** the command fails before transport

#### Scenario: Explicit UDS token is used
- **WHEN** a user selects `--api-token-file` or `--token-env` for a UDS daemon
- **THEN** the token is sent only in the Authorization header and is not disclosed

#### Scenario: Ambient token is not sent implicitly
- **WHEN** only ambient `SPINLOOP_API_TOKEN` is available for a UDS request
- **THEN** the command does not use that value as an implicit credential
