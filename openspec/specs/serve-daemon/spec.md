# serve-daemon Specification

## Purpose

The supervised engine lifecycle behind `spinloop daemon`: starting an engine on
request rather than on boot, capturing its log, tracking whether it is running,
stopped or crashed, and holding a stored deploy config as the source of what to
serve.

It exists so that running an engine is the same job on every machine — a
home-lab node, a laptop, a cloud instance. Before it, `spinloop serve` launched
an engine in the foreground and knew nothing else about it, while the cloud ran
a hand-rolled systemd unit. A crashed engine is deliberately reported and left
alone rather than restarted: the daemon states what is true, and restarting is
a policy for whoever is watching.

## Requirements

### Requirement: The daemon command

`spinloop daemon` SHALL run a long-lived foreground process that supervises
the engine and serves the control API — always on, the API being the
command's purpose, under the same listen-address and token rules as any API
exposure. It SHALL take no Spinloop path: what it runs comes from its API,
not from the directory it was started in.

#### Scenario: Daemon does not auto-start

- **WHEN** `spinloop daemon` runs on a machine with a stored deploy config
- **THEN** no engine starts, and status reports `idle` until a start request
  arrives

#### Scenario: A Spinloop path is refused

- **WHEN** `spinloop daemon ./Spinloop` runs
- **THEN** it fails saying the daemon takes no Spinloop, and points at the start
  request as the way to say what to serve

### Requirement: It SHALL NOT start an engine on

It SHALL NOT start an engine on boot — even when a stored deploy config is
present — and SHALL wait idle for API requests; the engine starts only on a
start request. The daemon SHALL keep running when the engine exits or is
stopped over the API, answering subsequent requests, and SHALL exit cleanly
on `SIGINT`/`SIGTERM`, stopping a running engine before exiting.

#### Scenario: Daemon survives engine exit

- **WHEN** the supervised engine process exits while the daemon runs
- **THEN** the daemon keeps running and records the engine's new state

#### Scenario: Stop keeps the daemon serving

- **WHEN** the engine started via the API is stopped over the API
- **THEN** the engine stops, the daemon keeps running, and subsequent status,
  metrics, and start requests are answered

### Requirement: Backgrounding the daemon is the user's concern

Backgrounding the daemon is the user's concern (tmux, systemd, launchd); the
daemon itself SHALL NOT detach. A Spinloop path given to `spinloop daemon`
SHALL be rejected with an error saying the daemon is driven by its API, and
naming the start request as the way to say what to serve — rather than being
accepted and quietly ignored.

#### Scenario: Daemon shutdown stops the engine

- **WHEN** the daemon receives `SIGINT` while the engine is running
- **THEN** the engine is stopped, then the daemon exits cleanly

### Requirement: Supervised engine lifecycle

The daemon SHALL track the engine's state as one of `idle` (nothing started),
`running`, `stopped` (stopped on request or exited with success), and
`crashed` (exited unexpectedly). A stop request SHALL terminate the engine
gracefully, escalating to a forced kill after a grace period. The daemon SHALL
NOT restart a crashed engine on its own; a crashed engine restarts only on an
explicit start request.

#### Scenario: Crash is reported, not restarted

- **WHEN** the engine process exits with a non-zero status unprompted
- **THEN** the daemon reports state `crashed` and does not start a new engine
  process

#### Scenario: Stop terminates gracefully

- **WHEN** a stop is requested for a running engine
- **THEN** the engine receives a graceful termination signal, and is force
  killed only if it has not exited after the grace period

### Requirement: Engine log capture

The daemon SHALL write the supervised engine's stdout and stderr to a log
file rather than the daemon's own stdio, and SHALL report the log file's
path in its status so the user can find it. The engine's stdout SHALL be
presented to the engine as a pseudo-terminal rather than the log file
itself: an engine that gates terminal-only output on stdout being a terminal
— a model download's progress among them — SHALL produce that output while
supervised.

#### Scenario: Engine output lands in the log file

- **WHEN** a supervised engine writes to stdout or stderr
- **THEN** the output is appended to the engine log file named in the daemon's
  status

#### Scenario: Terminal-only output is captured

- **WHEN** a supervised engine writes to stdout only when stdout is a
  terminal, as a model download's progress does
- **THEN** that output appears in the engine log file

### Requirement: The captured terminal output SHALL be

The captured terminal output SHALL be normalised into log lines: terminal
escape sequences SHALL NOT reach the log file, and a line the engine redraws
in place — a download progress bar among them — SHALL be recorded as its
state, the first state and the final state always and any further distinct
state at most once per fixed interval, so a long download leaves a legible
progression rather than an unbounded run of duplicates.

#### Scenario: A redrawing line is recorded as its state

- **WHEN** the engine redraws a line in place, as a download progress bar
  does
- **THEN** the log carries the line's first state, its final state, and each
  further distinct state at most once per the fixed interval, with no
  terminal escape sequences in any of the recorded states

#### Scenario: stderr is captured directly

- **WHEN** a supervised engine writes to stderr
- **THEN** the output is appended to the engine log file unaltered, as before
  the pseudo-terminal existed

### Requirement: The engine's stderr SHALL be written to

The engine's stderr SHALL be written to the log file directly, as before the
pseudo-terminal existed. Where a pseudo-terminal cannot be allocated, the
engine's stdout SHALL be written to the log file directly instead, no worse
than the capture did before.

#### Scenario: No pseudo-terminal available

- **WHEN** the platform cannot allocate a pseudo-terminal for the engine
- **THEN** the engine's stdout is written to the log file directly, and the
  engine runs and is supervised exactly as before

### Requirement: Multiple engine instances per daemon
The daemon SHALL supervise multiple engine instances concurrently, each with its own state, log, activity, readiness, and metrics record. A start creates a new instance unless an equivalent in-flight start is coalesced; it SHALL NOT displace or implicitly stop another running instance.

#### Scenario: Independent instances run together
- **WHEN** two valid start requests create different engine instances
- **THEN** both instances are listed and retain independent status, logs, and metrics

#### Scenario: Equivalent concurrent starts are coalesced
- **WHEN** concurrent start requests for the same node, model, and config race
- **THEN** at most one equivalent engine instance is created

### Requirement: Alias start is an explicit daemon operation
The daemon SHALL start an alias-derived engine only when `POST /v1/aliases/{alias}/start` is received. The presence of a daemon-local alias registry or Spinloop SHALL NOT cause an engine to start on boot, and `spinloop daemon` SHALL continue to reject a positional Spinloop path.

#### Scenario: Registry presence does not auto-start
- **WHEN** the daemon starts with registered aliases but no start request
- **THEN** it remains idle and starts no engine

#### Scenario: Daemon path argument is still refused
- **WHEN** `spinloop daemon ./Spinloop` is invoked
- **THEN** the command fails and directs the caller to the alias start API

### Requirement: Alias starts use the instance supervisor
Alias-derived starts SHALL allocate through the daemon's instance manager, return an instance ID, and leave other running instances untouched. The instance-scoped status, metrics, logs, and stop behaviour from `daemon-multi-engine` SHALL apply to the resulting instance.

#### Scenario: Alias start does not displace an engine
- **WHEN** an alias start is requested while another instance is running
- **THEN** the existing instance remains running and the new instance has a distinct ID

#### Scenario: Alias instance can be stopped explicitly
- **WHEN** the caller stops the returned instance ID
- **THEN** only that alias-derived instance stops

### Requirement: Foreground serve and up dispatch remain separate

Top-level `spinloop serve` SHALL remain a foreground engine launcher, and `spinloop up` SHALL retain fleet-first dispatch when a `fleet.yaml` is present. Alias API start SHALL NOT turn either command into a daemon supervisor or bypass fleet selection.

#### Scenario: Foreground serve stays foreground

- **WHEN** a user runs `spinloop serve` with a Spinloop
- **THEN** the engine runs in the foreground and no daemon-only alias start is implied

#### Scenario: Fleet up still chooses the fleet

- **WHEN** `spinloop up` runs in a directory containing both `fleet.yaml` and a Spinloop
- **THEN** the fleet is started and the local Spinloop is not used for dispatch

### Requirement: Unix socket daemon lifecycle
The daemon SHALL clean up a socket it creates on startup failure and normal signal shutdown, SHALL stop supervised engines before exiting, and SHALL terminate with an error if its API listener fails rather than remaining alive without a working API.

#### Scenario: Signal shutdown removes the socket
- **WHEN** the daemon receives `SIGINT` or `SIGTERM` while serving over UDS
- **THEN** it stops any running engine, exits cleanly, and removes its socket

#### Scenario: Listener failure is not hidden
- **WHEN** the UDS API listener fails after the daemon reports ready
- **THEN** the daemon exits with an error instead of continuing without its control API

### Requirement: Existing socket paths are safe
The daemon SHALL refuse a pre-existing socket path unless it can prove that the path is a stale socket owned by the same daemon. It SHALL NOT remove a regular file, symlink, or a socket belonging to a live daemon.

#### Scenario: Stale path is actionable
- **WHEN** the requested socket path already exists and cannot be proven stale and daemon-owned
- **THEN** startup fails with an actionable message and leaves the existing path untouched

#### Scenario: Regular file is never removed
- **WHEN** the requested socket path names a regular file or symlink
- **THEN** startup fails without deleting or replacing it

### Requirement: Socket platform and state boundaries
UDS mode SHALL fail explicitly on platforms that cannot provide the requested filesystem socket and SHALL NOT silently fall back to TCP. Multiple daemon processes SHALL NOT share one daemon state directory through different socket paths unless the existing singleton state policy is enforced or the state is made daemon-specific.

#### Scenario: Unsupported platform is explicit
- **WHEN** the platform cannot support the requested UDS listener
- **THEN** startup fails with an unsupported-platform error and no TCP listener is opened

#### Scenario: Shared state is refused
- **WHEN** a second daemon is started with a different socket path but the same daemon state directory
- **THEN** startup fails with an actionable state-ownership error rather than allowing unsafe shared state

### Requirement: Default socket path and state directory
When a bare `--api-socket` selects the default path, the daemon SHALL use `<daemon-state-dir>/spinloop.sock` within the existing daemon state directory and apply the same owner-only permission and singleton-state rules as an explicit socket path.

#### Scenario: Default socket uses daemon state directory
- **WHEN** a daemon starts with bare `--api-socket`
- **THEN** the socket is created at `<daemon-state-dir>/spinloop.sock` with the required permissions

#### Scenario: Explicit path does not rekey state
- **WHEN** a daemon starts with an explicit `--api-socket <path>`
- **THEN** it continues to use the existing daemon state directory and singleton policy
