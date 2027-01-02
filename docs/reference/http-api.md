# HTTP Control API

When running `spinloop daemon`, a control API is exposed on `:4242` (or `--api-addr`; `--loopback` binds `127.0.0.1:4242`). Alternatively, `--api-socket [<path>]` serves the same HTTP JSON API over a filesystem Unix domain socket. A bare flag uses `<resolved-config-dir>/daemon/spinloop.sock`; an explicit path overrides it, and `--api-socket=` is rejected. The socket flag is mutually exclusive with `--api-addr` and `--loopback`. Top-level `spinloop serve` remains foreground-only and does not expose this API.

> **The machine-readable contract is [`openapi.yaml`](../openapi.yaml)**. Use it for routes, authentication, request bodies, and response schemas. `internal/daemon/openapi_test.go` checks that contract against the handler and Go JSON types.

All requests must include `Authorization: Bearer $SPINLOOP_API_TOKEN` when a token is configured. The daemon token comes from `--api-token`, `--api-token-file`, or `SPINLOOP_API_TOKEN`; obtaining that token does not read a Spinloop or adjacent `.env`. Alias resolution separately uses the daemon-local Spinloop configuration described below. A non-loopback TCP listen without a token is refused; loopback may be tokenless. Tokenless UDS is permitted only when the socket and its parent directory are owner-only; UDS clients verify that boundary for tokenless and bearer-authenticated calls, and a configured bearer token is still enforced. Remote alias routes additionally require bearer authentication.

Remote access to the alias routes requires HTTPS. TLS must be terminated at a reverse proxy or provided by a TLS listener; the daemon's plain HTTP listener must not be exposed directly to remote alias clients. UDS is a local transport, not TLS, and does not replace TLS or authentication at a proxy. Loopback HTTP remains available for local clients and for a reverse proxy that forwards to the daemon over loopback. For remote alias access, the proxy must terminate TLS and either forward the bearer token or, with a tokenless loopback daemon, enforce authentication itself. Other control API routes retain the `daemon-multi-engine` transport and authentication behaviour; optional daemon TLS is tracked in [spinloop#368](https://github.com/spinloop-ai/spinloop/issues/368).

## Unix domain sockets

```sh
spinloop daemon --api-socket
curl --unix-socket "$HOME/.config/spinloop/daemon/spinloop.sock" http://localhost/v1/engines
```

Use `--api-socket <path>` to choose another filesystem socket. For a token-configured daemon, add `-H "Authorization: Bearer $SPINLOOP_API_TOKEN"` to the request. UDS clients require an owner-only socket and parent directory; tokenless access relies on that boundary, and a local proxy must still enforce the remote alias TLS and authentication rules. UDS is available on supported Unix-like platforms; an unsupported platform returns an error and never opens a TCP listener.

The daemon rejects every pre-existing socket path, including a stale socket, regular file, or symlink. After confirming that no daemon is using the path, remove it manually and restart; spinloop does not delete it automatically. UDS mode also requires the daemon state directory to be owner-only so its singleton lock cannot be replaced; TCP mode does not take that lock.

Under `spinloop daemon`, nothing runs until a start request is received. Stopping an engine never ends the daemon.

## Daemon liveness

### GET `/v1/ping`

Returns `200` with `{"status":"ok","version":"<daemon version>"}` when the daemon is alive. The version supports client compatibility checks. Ping uses the same bearer authentication and transport policy as the other control API routes, including permitted Unix domain sockets. It is read-only: it does not start, stop, restart, or inspect an engine or alias, and it does not return configuration or credentials.

## Daemon-local aliases

Alias routes resolve only aliases registered in the daemon's own Spinloop configuration. They do not read a client's working-directory Spinloop or a fleet file. Metadata is read-only and allow-listed: responses omit source URLs, raw `.env`/`ENV`/preset contents, serve arguments, and engine credentials. The examples assume `SPINLOOP_API_TOKEN` is set; omit the authorization header for a tokenless loopback or permitted UDS daemon.

### GET `/v1/aliases`

Lists aliases from the daemon machine's own registry in deterministic alias-name order. The response is an `aliases` array, including an explicit empty array when no aliases are registered. Every entry has `status: "ok"` when resolved or `status: "missing"` when resolution failed. Resolved entries also use the same allow-listed metadata as single-alias reads: `sourceKind`, `provider`, `model`, and optional `servedName` and `contextSize`. A missing entry contains only `alias` and `status`; the remaining aliases are still listed. Source contents, serve arguments, credentials, credential-bearing URLs, and resolver error details are omitted. A failure to read the registry itself still returns an error.

```json
{
  "aliases": [
    {
      "alias": "friendly",
      "status": "ok",
      "sourceKind": "local",
      "provider": "llamacpp",
      "model": "org/model",
      "servedName": "friendly",
      "contextSize": 32768
    },
    {
      "alias": "broken",
      "status": "missing"
    }
  ]
}
```

### GET `/v1/aliases/{alias}`

Resolves a registered alias and returns its safe deployment metadata: `alias`, `sourceKind` (`local` or `remote`), `provider`, `model`, and optional `servedName` and `contextSize`. An unknown alias returns `404` with a `spinloop alias` repair hint; invalid names, query parameters, and resolution failures return sanitised `400` responses.

```sh
curl -fsS http://127.0.0.1:4242/v1/aliases/friendly \
  -H "Authorization: Bearer $SPINLOOP_API_TOKEN"
```

A successful response has this shape (optional fields are omitted when unknown):

```json
{
  "alias": "friendly",
  "sourceKind": "local",
  "provider": "llamacpp",
  "model": "org/model",
  "servedName": "friendly",
  "contextSize": 32768
}
```

### POST `/v1/aliases/{alias}/start`

Resolves the alias, its daemon-local Spinloop, environment, and preset in one snapshot, then starts a new instance through the same instance manager as explicit start. The body is optional; when present it must be an empty JSON object. Deploy configs, credentials, unknown fields, arrays, `null`, and trailing JSON values return `400` before alias resolution or allocation. A successful response contains the new `instanceId`, initial `state`, and optional `runner`, `model`, `servedName`, and `contextSize` fields. Alias start uses that resolved daemon-local snapshot, including any resolved engine credential; it does not use the legacy stored deploy-config/key fallback. Use `POST /v1/start` for a complete explicit deploy config.

```sh
curl -fsS -X POST http://127.0.0.1:4242/v1/aliases/friendly/start \
  -H "Authorization: Bearer $SPINLOOP_API_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{}'
```

A successful response has this shape:

```json
{
  "instanceId": "engine-1",
  "state": "running",
  "runner": "llamacpp",
  "model": "org/model",
  "servedName": "friendly",
  "contextSize": 32768
}
```

## Engine instances

Every engine has a daemon `instanceId`, independent of any EC2 instance ID. Status, metrics, and logs are always instance-scoped; the daemon never aggregates multiple instances.

### GET `/v1/engines`

Returns `{"instances": [...]}` in deterministic `instanceId` order. Each item has the status fields below, including `instanceId`.

### GET `/v1/engines/{instanceId}`

Returns one instance's state:
- `state`: `idle`, `running`, `stopped`, or `crashed`
- `instanceId`: the daemon engine instance ID
- `runner` / `model` / `servedName`: what is being served, when known
- `contextSize`: the context window, when declared
- `logPath`: the instance's log file
- `lastActiveAt` / `idleSeconds`: the instance's activity record, RFC 3339 and seconds
- `engine`: the running engine's port, path, bind, and key requirement, never its key
- `ready`: `ready` or `not-ready` when a health reading applies
- `version`: the spinloop build version

The daemon samples activity every 15 seconds. Starting an engine counts as activity; stopping leaves the record available. Both activity fields are omitted until an engine has run.

### GET `/v1/engines/{instanceId}/metrics`

Returns the selected instance's token counters, host GPU/CPU/RAM figures, generation speed, prompt progress and ETA, retained history, activity, readiness, and `instanceId`. Every figure is optional. History covers at most the last 10 minutes, survives a stop, and is cleared when that instance starts again. Metrics and status use the same activity record.

### GET `/v1/engines/{instanceId}/logs`

Returns a bounded slice of that instance's captured output. Query parameters:
- `offset`: byte position, normally the previous `nextOffset`; omitted reads the end of the log
- `limit`: maximum bytes, capped by the daemon

The reply carries `content`, `nextOffset`, and `size`. Passing `nextOffset` back returns only appended output. `missing` distinguishes no log from an empty log; `staleOffset` tells a caller to resume from the new `nextOffset` after truncation. Invalid parameters return `400`.

## POST `/v1/start`

Starts one new engine instance. The body is **required** and contains the complete deploy config plus an optional per-start `engineApiKey`:

```json
{
  "runner": "llamacpp",
  "modelId": "org/model",
  "contextSize": 16384,
  "servedModelName": "friendly",
  "serveArgs": [],
  "engineApiKey": "optional-secret"
}
```

The config is validated before an instance, log, key file, or supervisor is allocated. Empty or whitespace bodies return `400` with an actionable error. Bodies over 1 MiB and trailing JSON values are also rejected. There is no stored-config or stored-key fallback. A successful `200` reply contains the new `instanceId` and instance status. Invalid configs return `400`; a foreground serve returns `409` because it owns its engine. Keys are never returned or logged and are passed to the engine as a private per-instance file path.

Equivalent concurrent starts may be coalesced so a wake race does not create duplicate engines. Different configs create independent instances.

## POST `/v1/stop`

The body must contain **exactly one** target:

```json
{"instanceId": "engine-1"}
```

or, to stop every engine on the node explicitly:

```json
{"all": true}
```

Empty bodies, `{}`, an empty ID, requests containing both targets, bodies over 1 MiB, and trailing JSON values return `400`. Stop is never all by default. A single stop returns that instance's status; stop-all returns `all: true` and the resulting `instances` array, including an explicit `[]` when there were no instances. An empty stop-all has `state: "stopped"` and no `instanceId`. Unknown IDs return `404`; stop failures return `500`.

An explicit stop of an already-crashed instance returns `200` with that instance's state set to `stopped`, for both a named `instanceId` and `{ "all": true }`. It does not restart the engine or discard its captured log or activity history.

## Retired routes

This alpha revision does not serve `GET /v1/status`, `GET /v1/metrics`, `GET /v1/logs`, or `PUT /v1/deploy-config`. They return `404` with guidance to use `/v1/engines` and the instance routes. Global deploy-config persistence and stored-key reuse are retired.

Fleet and gateway clients remain node-centric, but when a node has multiple instances they require an explicit `instanceId` or return an ambiguity response listing the available IDs. Gateway routing considers every instance, selects one using activity preference and deterministic `instanceId` tie-break, and proxies to exactly one engine without retrying another after proxying starts. Cloud graceful shutdown sends `{ "all": true }` before stopping EC2.

## What the host logs about your requests

Every request is summarised in one line on the host's **stderr**, whether served, rejected, or failed:

```
time=2026-08-12T10:04:11.412+01:00 level=INFO msg="api request" method=GET \
  path=/v1/engines/{instanceId}/logs status=200 duration=412µs bytes=1180 \
  remote=10.0.0.7:52104
```

The path is a registered route template such as `/v1/engines/{instanceId}/logs`; query strings, concrete path values, credential-bearing paths, and unmatched raw URIs are never logged (unmatched requests use `/unmatched`). **No header and no body is logged**, including bearer tokens, deploy configs, serve args, and engine output. Severity follows status: 2xx/3xx `debug`, 4xx `warn`, 5xx `error`. Use `--log-level warn` (or `SPINLOOP_LOG_LEVEL=warn`) to silence routine polling while keeping rejections and failures visible.
