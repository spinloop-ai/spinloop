# Design

## Context

The daemon currently exposes one HTTP JSON control API over TCP. Its routes and supervisor are transport-neutral, but listener creation, alias peer checks, request logging, and client configuration assume TCP. Existing model and fleet clients already accept injectable HTTP clients, so UDS can be added without changing the API schema. See `proposal.md` for motivation and the delta specs for observable requirements.

## Goals / Non-Goals

**Goals:**

- Provide an opt-in HTTP-over-UDS daemon mode while preserving existing TCP behaviour.
- Keep bearer authentication optional, with a strict owner-only filesystem boundary for tokenless UDS.
- Reuse the existing control API for model, fleet, and desktop clients.
- Make socket lifecycle, alias security, logging, and client failures safe and explicit.

**Non-Goals:**

- A new non-HTTP control protocol or changes to route and response schemas.
- Dual TCP/UDS listeners in one daemon invocation or replacement of TCP for remote/cloud clients.
- Changes to inference engine endpoints, fleet routing, gateways, harness launches, or Lambda control-plane calls.
- Desktop-repository implementation or automatic stale-socket recovery beyond safe refusal and cleanup of sockets owned by the daemon.

## Decisions

### 1. UDS is an alternative listener mode

Add `--api-socket [<path>]` to `spinloop daemon`, mutually exclusive with `--api-addr` and `--loopback` using explicit flag-presence checks. A bare flag resolves to `<resolved-config-dir>/daemon/spinloop.sock`, using the existing daemon state directory and honouring `SPINLOOP_CONFIG_DIR` and `XDG_CONFIG_HOME`; an explicit path overrides it, while `--api-socket=` is rejected as empty. With no socket flag, the existing TCP defaults remain unchanged. A separate listener helper can create a filesystem Unix listener and pass it to the same HTTP server and handler.

**Alternatives considered:** dual listeners would complicate shutdown and client selection; replacing TCP would break remote fleet and cloud control-plane access. Neither is included.

### 2. HTTP over UDS, not a new protocol or `unix://` URL

The existing JSON routes, bearer header, response bounds, and OpenAPI schemas remain the wire contract. Clients use a valid logical HTTP URL and a transport that dials `unix`; they do not accept `unix://` as a daemon URL. A small shared client-transport helper can serve model and fleet callers, while the desktop app implements the equivalent transport in its own HTTP stack.

**Alternatives considered:** a new protocol would duplicate the API contract; overloading existing URL fields would weaken validation and create transport-authentication ambiguity.

### 3. Tokenless UDS relies on owner-only filesystem access

The initial UDS implementation creates a private parent directory (`0700`) and owner-only socket (`0600`), with ownership checks where the platform supports them. Tokenless operation is refused unless that boundary holds. A configured bearer token is still enforced, and every client verifies the boundary before sending credentials so an impostor socket cannot receive a bearer token; the initial mode does not rely on shared sockets. Abstract sockets, unsupported platforms, and unsafe paths are rejected rather than silently falling back to TCP.

**Alternatives considered:** requiring a token everywhere would be simpler but did not match the requested local tokenless mode; allowing shared tokenless sockets would make local users able to start, stop, and read engines.

### 4. Mark the actual UDS transport

Mark UDS connections through server connection context so alias and logging middleware can identify them reliably. Do not set `TLS` artificially and do not rewrite `RemoteAddr` to loopback. Alias locality comes from the marked transport plus the UDS security policy; a peer-provided name is never used to establish locality. Existing TCP loopback and remote TLS rules remain unchanged.

**Alternative considered:** parsing `RemoteAddr` would fail for Unix peers and could be spoofed by a peer-controlled socket name.

### 5. Explicit client configuration

Model commands add `--daemon-socket` and `SPINLOOP_DAEMON_SOCKET`; the flag overrides the environment, while URL and socket settings conflict. Fleet daemon nodes add `apiSocket`; relative paths resolve beside the fleet file, and `host`/`port` remain required for inference routing. A configured socket never falls back to TCP. Invalid configuration is a configuration error; a valid socket that cannot be connected to is unreachable.

**Alternative considered:** putting a socket path in `host` or accepting it in existing URL fields would conflate control transport with inference addressing and shared fleet-file portability.

### 6. Conservative socket lifecycle and singleton state

Create the listener only after validation. Close it on every exit path with explicit unlink-on-close behaviour, stop accepting new requests before the final engine stop, and surface listener failures. Initially refuse any pre-existing socket path; automatic stale-socket deletion is deferred because it can destroy a live or unrelated endpoint. Enforce the one-daemon-per-state-directory policy for UDS mode so different socket paths cannot accidentally share logs, keys, or instance state; TCP behaviour remains unchanged.

**Alternatives considered:** blindly unlinking stale paths and allowing multiple sockets per state directory are unsafe without additional locking and ownership verification.

## Risks / Trade-offs

- **Filesystem permissions are not a portable authentication mechanism** → use private directories, owner-only sockets, and ownership checks on supported Unix-like platforms; refuse unsupported tokenless configurations.
- **A local proxy can forward remote requests** → UDS does not replace TLS or authentication at a proxy; remote alias clients must still use the existing TLS/bearer boundary.
- **A logical `localhost` URL is not proof of a private socket** → clients apply the same owner-only check before any UDS transport, including bearer-authenticated requests.
- **Socket paths can be too long or unsupported** → validate paths and return actionable platform errors instead of falling back.
- **Crashes can leave stale sockets** → refuse pre-existing paths initially and document safe operator recovery; normal shutdown removes only the daemon's own socket.
- **Multiple daemons could share state** → enforce the state-directory singleton policy before serving UDS.

## Migration Plan

The change is additive. Existing TCP daemons and clients need no configuration changes. Operators opt in with `--api-socket`, model socket flags/environment, or fleet `apiSocket`; documentation and OpenAPI transport notes explain tokenless permissions and explicit token configuration. Rollback is to stop using the socket settings and return to the existing TCP mode. Desktop clients can migrate independently to the same HTTP/JSON contract over UDS.
