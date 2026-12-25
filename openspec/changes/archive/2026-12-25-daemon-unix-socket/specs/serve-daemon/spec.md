# Spec Delta

## ADDED Requirements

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
