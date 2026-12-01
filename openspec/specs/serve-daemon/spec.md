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

### Requirement: One engine per daemon


The daemon SHALL supervise at most one engine at a time. A start request while
an engine is running SHALL fail, naming the running engine; it SHALL NOT stop
or replace the running engine implicitly.


#### Scenario: Start while running fails

- **WHEN** a start is requested and an engine is already running
- **THEN** the request fails with an error naming the running engine, which
  keeps running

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

### Requirement: What the daemon runs

When starting an engine, the daemon SHALL determine what to serve in this
order: a deploy config carried by the start request itself; else a deploy
config previously pushed and stored for this daemon. With neither, a start
request SHALL fail saying there is nothing to serve and naming what would
supply it. The daemon SHALL NOT read a Spinloop, a preset, or a fleet file
for this or any other purpose.

#### Scenario: A bare start serves the stored config

- **WHEN** a deploy config was pushed to the daemon and a start request with no
  body arrives
- **THEN** the engine starts serving the stored config

#### Scenario: Nothing to serve fails the start

- **WHEN** a bare start request arrives with no stored deploy config
- **THEN** the start fails saying there is nothing to serve and how to supply
  it, and the daemon keeps running

### Requirement: A node runs what it is told

A node runs what it is told to run: workload configuration belongs to the
client that asks, and a fleet file is that client's map of the fleet, which
a node has no use for and should not be handed. A pushed or start-carried
deploy config SHALL be persisted so a restarted daemon serves the same thing
on its next start.

#### Scenario: An adjacent Spinloop is not a source

- **WHEN** `spinloop daemon` runs in a directory holding a `Spinloop`, with no
  stored deploy config, and a bare start request arrives
- **THEN** the start fails as having nothing to serve: the adjacent file is not
  read

#### Scenario: Stored deploy config survives restart

- **WHEN** a deploy config was pushed to the daemon and the daemon is
  restarted
- **THEN** a bare start request serves the stored config
