# Spec Delta

## Purpose

Defines the detailed `spinloop model` command family for explicit daemon operations while preserving the simpler foreground and fleet-aware convenience commands.

## ADDED Requirements

### Requirement: The model command group is daemon-only
`spinloop model` SHALL provide `serve` and `stop` subcommands for daemon operations. `model serve` SHALL NOT run an engine in the foreground, and neither subcommand SHALL provide an in-process foreground stop mechanism.

#### Scenario: Model serve never runs foreground
- **WHEN** a user invokes `spinloop model serve` with valid explicit deployment parameters
- **THEN** the command calls the daemon and starts no foreground process

#### Scenario: Foreground ownership stays with serve
- **WHEN** a user runs top-level `spinloop serve`
- **THEN** the existing foreground engine launcher runs with its existing signal and supervision behaviour

### Requirement: Daemon URL resolution has explicit precedence
Model commands SHALL resolve the daemon URL from `--daemon`, then `SPINLOOP_DAEMON_URL`, then `http://127.0.0.1:4242`. An explicit flag SHALL override the environment variable, and the environment variable SHALL override the loopback default.

#### Scenario: Flag overrides environment
- **WHEN** `--daemon` and `SPINLOOP_DAEMON_URL` are both supplied
- **THEN** the command uses the flag value

#### Scenario: Environment overrides the default
- **WHEN** `--daemon` is omitted and `SPINLOOP_DAEMON_URL` is set
- **THEN** the command uses the environment value

#### Scenario: Loopback is the final default
- **WHEN** neither `--daemon` nor `SPINLOOP_DAEMON_URL` is supplied
- **THEN** the command uses `http://127.0.0.1:4242`

### Requirement: Model serve uses explicit deployment parameters
`spinloop model serve [--daemon URL]` SHALL accept Spinloop-style deployment options and translate them into the existing explicit daemon `StartRequest`. It SHALL NOT read a Spinloop file, alias registry, Spinloop environment file, preset, or fleet file, and SHALL NOT use a stored config or stored key as a fallback.

#### Scenario: Explicit parameters start an instance
- **WHEN** a user supplies a daemon URL and a valid explicit deployment
- **THEN** the command sends the explicit start request and returns the daemon's instance ID and initial status

#### Scenario: Missing or invalid input is actionable
- **WHEN** required deployment values are missing or invalid, or the resolved daemon URL is invalid
- **THEN** the command fails before making a start request or allocating an instance

### Requirement: Model stop requires one explicit target
`spinloop model stop [--daemon URL]` SHALL require exactly one of `--instance-id ID` or `--all` and SHALL send the existing explicit stop request. It SHALL NOT stop instances by default, accept an ambiguous target, or stop a foreground engine.

#### Scenario: One instance is stopped
- **WHEN** a user supplies a daemon URL and one non-empty instance ID
- **THEN** only that instance is stopped and the daemon's stop response is returned

#### Scenario: Stop all is explicit
- **WHEN** a user supplies a daemon URL and `--all`
- **THEN** the request explicitly targets all instances on that daemon

#### Scenario: Missing or ambiguous targets are refused
- **WHEN** the resolved daemon URL is invalid, neither target is supplied, or both targets are supplied
- **THEN** the command fails before sending a stop request

### Requirement: Convenience commands retain their boundaries
Top-level `spinloop serve` SHALL remain the foreground executor, and `spinloop up` SHALL retain fleet-first dispatch with a `serve` fallback. They SHALL share alias/source/environment/preset resolution and deployment derivation with other CLI paths where practical, without turning `model serve` into a dual-mode executor.

#### Scenario: Up still chooses the fleet
- **WHEN** `spinloop up` runs in a directory containing both `fleet.yaml` and a Spinloop
- **THEN** the fleet is started and the local Spinloop is not used for dispatch

#### Scenario: Up falls back to foreground serve
- **WHEN** `spinloop up` runs without `fleet.yaml`
- **THEN** it resolves and runs the Spinloop through the existing foreground serve path

### Requirement: Model command output and credentials stay safe
Model commands SHALL preserve the existing daemon authentication and transport behaviour, write machine-readable daemon results to stdout with diagnostics on stderr, and SHALL NOT persist credentials or include them in URLs, logs, or error messages.

#### Scenario: Daemon result is machine readable
- **WHEN** a model command succeeds and its output is captured
- **THEN** stdout contains the daemon result and progress or warnings are written to stderr

#### Scenario: Credentials are not disclosed
- **WHEN** a daemon or engine credential is supplied through an explicit process or file mechanism
- **THEN** the command does not write the credential to disk, stdout, stderr, URLs, or logs

### Requirement: Model command help and completion follow CLI conventions
Model command help SHALL use the existing lowercase imperative, British-English CLI conventions, and completion SHALL remain silent and error-free when configuration or a daemon is unavailable.

#### Scenario: New commands read like existing commands
- **WHEN** a user reads `spinloop model` or its subcommand help
- **THEN** the descriptions follow the existing CLI wording conventions

#### Scenario: Completion fails silently
- **WHEN** completion is requested while the daemon or configuration cannot be read
- **THEN** no candidates, error, or diagnostic is written
