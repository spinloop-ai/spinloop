# Spec Delta

## ADDED Requirements

### Requirement: Daemon ping endpoint
The daemon SHALL expose `GET /v1/ping` as a lightweight liveness endpoint returning `status` and the daemon `version`, without changing engine state or returning credentials, configuration, or source contents.

#### Scenario: Successful ping
- **WHEN** a client requests `GET /v1/ping` with the required authentication and transport
- **THEN** the daemon returns `200` with a JSON body containing `status: "ok"` and the daemon's `version`

#### Scenario: Authentication is enforced
- **WHEN** a ping request lacks the configured bearer token or supplies an incorrect token
- **THEN** the daemon returns `401` and performs no engine or alias operation

#### Scenario: Ping works over existing transports
- **WHEN** a permitted client requests ping over TCP or a permitted Unix domain socket
- **THEN** the same liveness response and authentication policy apply without changing listener behaviour

#### Scenario: Ping is read-only
- **WHEN** a ping request is made while engines are running, stopped, or crashed
- **THEN** the response reports daemon liveness only and does not start, stop, restart, or inspect an engine or alias
