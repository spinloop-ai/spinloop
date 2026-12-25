# Spec Delta

## ADDED Requirements

### Requirement: Unix socket API exposure
`spinloop daemon --api-socket [<path>]` SHALL serve the existing control API over a filesystem Unix domain socket instead of a TCP listener. The socket flag SHALL be mutually exclusive with `--api-addr` and `--loopback`; existing TCP behaviour SHALL remain unchanged when it is absent.

#### Scenario: Existing routes are served over UDS
- **WHEN** a daemon is started with `--api-socket` and a client calls an existing control route over that socket
- **THEN** the route returns the same JSON response and status behaviour as it does over TCP

#### Scenario: Conflicting listener flags are refused
- **WHEN** `--api-socket` is supplied with either `--api-addr` or `--loopback`
- **THEN** startup fails naming the conflicting flags and no listener is opened

#### Scenario: TCP remains the default
- **WHEN** no socket flag is supplied
- **THEN** the existing `--api-addr` and `--loopback` behaviour is unchanged

### Requirement: Default Unix socket path
A bare `--api-socket` SHALL use `<resolved-config-dir>/daemon/spinloop.sock`, honouring `SPINLOOP_CONFIG_DIR` and `XDG_CONFIG_HOME`. An explicitly empty `--api-socket=` value SHALL be rejected rather than treated as the default.

#### Scenario: Bare flag uses the default path
- **WHEN** a daemon is started with bare `--api-socket` and no path
- **THEN** it listens at `<resolved-config-dir>/daemon/spinloop.sock`

#### Scenario: Config directory overrides the default
- **WHEN** `SPINLOOP_CONFIG_DIR` or `XDG_CONFIG_HOME` changes the resolved config directory
- **THEN** the default socket path is resolved beneath that directory's `daemon` subdirectory

#### Scenario: Explicit empty value is rejected
- **WHEN** the daemon is given `--api-socket=`
- **THEN** startup fails naming the flag and no listener is opened

### Requirement: Tokenless Unix socket exposure
Tokenless UDS SHALL be permitted only when the socket and its parent directory are owner-only. A tokenless socket in a shared or otherwise unsafe location SHALL be refused at startup. A configured bearer token SHALL continue to be enforced on UDS requests.

#### Scenario: Private tokenless socket is allowed
- **WHEN** no bearer token is configured and the UDS socket and parent directory have owner-only permissions
- **THEN** the daemon serves requests without requiring an Authorization header

#### Scenario: Unsafe tokenless socket is refused
- **WHEN** no bearer token is configured and the socket or parent directory is accessible to another user
- **THEN** startup fails with an actionable permission error and no API is exposed

#### Scenario: Configured token is still required
- **WHEN** a bearer token is configured and a UDS request omits it or supplies an incorrect one
- **THEN** the request is rejected with `401` and no engine state changes

### Requirement: Local Unix socket alias transport
Local alias operations over a UDS connection SHALL be treated as local only under the UDS security policy; they SHALL NOT be treated as TLS. Tokenless alias operations SHALL be refused before resolution or allocation when the connection is not a permitted local UDS connection, while existing remote TLS and bearer requirements SHALL remain unchanged.

#### Scenario: Private tokenless UDS alias operation is local
- **WHEN** a tokenless alias request arrives over a permitted owner-only UDS connection
- **THEN** alias metadata or start processing may proceed without TLS or a bearer token

#### Scenario: Peer text does not establish locality
- **WHEN** a UDS request carries a peer name that resembles a TCP loopback address
- **THEN** locality is determined from the actual UDS transport and its security policy, not from that peer name

#### Scenario: Remote alias security is unchanged
- **WHEN** a non-local alias request lacks the required TLS or bearer authentication
- **THEN** it is refused before alias resolution, source fetching, or engine allocation

## MODIFIED Requirements

### Requirement: Alias list route

The daemon SHALL expose `GET /v1/aliases` for safe alias listing, returning an `aliases` array in deterministic alias-name order and an empty array for an empty registry. Every entry SHALL have `status: "ok"` or `"missing"`. Resolved entries SHALL contain allow-listed metadata without credentials or source contents; failed entries SHALL contain only `alias` and `status`. Registry-read failures SHALL return a sanitised error.

#### Scenario: List aliases
- **WHEN** a caller requests `GET /v1/aliases` with registered aliases
- **THEN** the response contains every alias in deterministic order with `status: "ok"` for resolved entries and no credentials or source contents

#### Scenario: Empty alias registry
- **WHEN** the daemon has no registered aliases
- **THEN** the response contains an empty `aliases` array

#### Scenario: Resolution failure is sanitised
- **WHEN** any registered alias cannot be resolved
- **THEN** the response is a complete list with that alias marked `status: "missing"` and no resolver details, while other aliases remain listed

#### Scenario: Registry read failure is sanitised
- **WHEN** the daemon cannot read its alias registry
- **THEN** the response is a sanitised error and contains no partial alias list
