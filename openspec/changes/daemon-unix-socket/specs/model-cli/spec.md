# Spec Delta

## ADDED Requirements

### Requirement: Model Unix socket endpoint selection
Model commands SHALL accept `--daemon-socket <path>` and `SPINLOOP_DAEMON_SOCKET` as an alternative to the daemon URL settings. An explicit socket flag SHALL override the socket environment variable; supplying a daemon URL together with a socket setting SHALL fail as a conflict. When no socket setting is present, the existing daemon URL precedence SHALL apply unchanged.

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
