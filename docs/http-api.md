# HTTP Control API

When running `spinloop daemon` (always) or `spinloop serve --api` (opt-in), a control API is exposed on `:4242` (or the address specified by `--api-addr`; on the daemon, `--loopback` binds `127.0.0.1:4242` instead) that allows management of the engine via JSON requests.

> **The machine-readable contract is [`openapi.yaml`](openapi.yaml)** — every route, its
> auth, its request body and the schemas of its replies. Point a client generator
> at that rather than at this page, and use this page for the behaviour a schema
> cannot express. It is also attached to each [GitHub
> release](https://github.com/spinloop-ai/spinloop/releases), so a consumer can pin
> the contract to the spinloop version it talks to.
>
> It cannot silently fall behind: `internal/daemon/openapi_test.go` compares it
> against the routes the handler registers and the JSON fields of the structs it
> serialises, and fails the build when they disagree. Change a route or a
> response field and the spec has to change with it.

All requests must include a bearer token in the `Authorization` header:
`Authorization: Bearer $SPINLOOP_API_TOKEN`

Under `spinloop daemon` the token comes from `--api-token`, `--api-token-file`, or `SPINLOOP_API_TOKEN` — the daemon reads no Spinloop and so has no adjacent `.env` to fall back to; giving two sources at once is an error. Under `serve --api` it is read from the environment, including the `.env` beside the Spinloop being served. A non-loopback listen with no token refuses to start; a loopback listen may go tokenless.

Under `spinloop daemon`, nothing runs until a start request asks, and stopping the engine never ends the daemon — the API keeps answering. Under `serve --api` the engine is foreground-managed: start always fails as already-running, and stopping the engine ends serve itself.

## Endpoints

### GET `/v1/status`
Returns the current state of the engine:
- `state`: `idle`, `running`, `stopped`, or `crashed`
- `runner` / `model`: what is being served, when known
- `contextSize`: the context window the engine was started with, in tokens (omitted when the Spinloop or deploy config states no CONTEXT)
- `logPath`: the path to the engine's log file (when running under the daemon)
- `lastActiveAt`: when the engine last did any work, RFC 3339
- `idleSeconds`: how long it has been since then

While an engine runs, the daemon reads its token counters every 15 seconds on
its own, whether or not anything is calling this API. A reading counts as
activity when it shows requests in flight or when the cumulative counter has
moved since the last one — so a request that starts and finishes between two
readings still counts. Starting an engine counts as activity too, and stopping
one leaves the record alone, so a stopped engine still reports when work last
happened. Both fields are omitted until an engine has run.

This is the daemon answering "is this engine busy?" once, on the box, rather
than each caller re-deriving it from raw counters at whatever rate it polls.
The cloud deployment's idle check reads exactly these two fields.

### POST `/v1/start`
Starts the engine. The request body may carry a deploy config (same JSON as `PUT /v1/deploy-config`) naming what to run, plus an optional `engineApiKey` gating it — both validated and persisted like a push, then started. With no body, the stored deploy config is served; with neither a body nor a stored config, the start fails, since the daemon reads no Spinloop of its own to fall back to. The key is never returned by this or any other endpoint, and reaches the engine as a file path argument rather than a literal one, so it never appears in the node's process list.
- Returns `200 OK` on success.
- Returns `409 Conflict` if an engine is already running — a carried config is **not** stored.
- Returns `400 Bad Request` if the config is invalid or the engine fails to start.

### POST `/v1/stop`
Stops the engine.
- Returns `200 OK` on success.
- Returns `500 Internal Server Error` if the engine fails to stop.

### GET `/v1/metrics`
Returns the current metrics:
- Token usage counters (from the engine's Prometheus `/metrics` endpoint)
- Host system metrics (GPU, CPU, RAM). On macOS a GPU carries utilisation and name only; its `memoryUsed`, `memoryTotal` and `temperature` are `0`, meaning the host reports none
- `speed`, the engine's own generation rate in tokens per second, parsed from the timing lines it prints into its captured output (llama.cpp's `print_timing` figure today — its three-second `tg_3s` rate where the line carries a usable one, its whole-task `tg` average otherwise). Present only while the engine runs and has printed a figure within the last sampler interval — a stopped or quiet engine omits it rather than reporting zero, and so does an engine that prints no rate
- `promptProgress`, how far through a prompt the engine is, as a percent, parsed from the progress lines it prints into its captured output (llama.cpp's `print_timing` `prompt processing` figure today). Present only while the engine runs and has printed a figure within the last sampler interval — an engine between prompts omits it rather than reporting zero, and so does an engine that prints no progress
- `promptEtaSeconds`, the estimated time remaining to complete the prompt, in seconds, from how fast the progress fraction has been advancing. Present only alongside `promptProgress` and once two observations have established a rate of advance
- `history`, the daemon's retained system readings — one per sampler tick while an engine ran, each a 0–100% figure per series (`t` time, `c` CPU, `m` memory, `g` per-GPU utilisation and memory) plus an optional `s` speed point for a tick whose interval saw the engine print a generation rate and an optional `p` progress point for a tick whose interval saw a prompt-processing figure, covering at most the last 10 minutes
- `contextSize`, the same window `/v1/status` reports
- `lastActiveAt` and `idleSeconds`, the same pair `/v1/status` reports

The history survives a stop — the readings up to the stop say what the engine
was doing until it stopped — and clears when the next engine starts, so one
engine's readings are never reported against another. It is omitted where no
reading has been taken. The field names are one letter each on purpose. The readings used to ride
the cloud relay over SSM, whose command output truncated at 4KB, and the
window's samples had to fit that budget alongside the current reading; the
relay now speaks direct HTTP with no truncation, but the shape is the relay's
wire contract and stays as-is.

The activity pair comes from the same record `/v1/status` reads, so the two
endpoints cannot disagree. Unlike the counters and system figures, it is
reported whatever the engine's state: a stopped engine returns no tokens and
no GPU readings but still says when it last did work. Both fields are omitted
until an engine has run, and `idleSeconds` is omitted at zero as well — so
gate on `lastActiveAt`, never on `idleSeconds`, or you will hide the engine
that is busy right now.

A scrape made to serve this endpoint feeds the shared record exactly as the
background sampler's does. Reading it is not itself activity, so polling in a
loop does not keep an idle engine looking busy.

### GET `/v1/logs`
Returns a slice of the supervised engine's captured output — the file
`/v1/status` reports as `logPath`. Read-only: it never touches the engine, so
it answers whether the engine is running, stopped or crashed, the last of which
is when it is wanted most.

Query parameters, both optional:
- `offset` — byte position to read from, normally the `nextOffset` of a previous
  reply. Omitted, the **end** of the log is returned, since the recent end is
  what diagnosis wants.
- `limit` — maximum bytes to return, capped by the daemon regardless of what is
  asked for.

The reply carries `content`, the `nextOffset` immediately after it, and the
log's current `size`. Passing `nextOffset` back returns only what has been
appended since, which makes following exact — no overlap window and no
de-duplication, because a byte offset means what it says.

Reads are always bounded and a full read is never offered: nothing rotates this
file, so it grows for the daemon's lifetime.

Two states are reported distinctly rather than as an empty log:
- `missing` — there is no log file at all: no engine has ever run, or the
  daemon forwards engine output to its own stdio. Not the same as a log that
  exists and is empty.
- `staleOffset` — the requested `offset` is past the end, so the file was
  truncated or replaced. Resume from the `nextOffset` in the reply rather than
  waiting for a position that will never arrive.

Returns `400 Bad Request` if `offset` or `limit` is not a whole number, or if
`offset` is negative.

### PUT `/v1/deploy-config`
Updates the configuration for the *next* engine start.
- Request body: `inference.DeployConfig` JSON
- Returns `200 OK` with a message indicating if the change is active now or will take effect on the next start.
- Returns `400 Bad Request` if the configuration is invalid or fails to push.

## The CLI daemon-client boundary

[`spinloop daemon-client`](commands/daemon-client.md) is a client-side boundary
for daemons implementing the instance-scoped contract: `GET /v1/engines`, an
instance's `/metrics` route, and a stop request carrying one `instanceId`. It
uses `POST /v1/start` with a complete start request and returns only the
daemon's response DTO. It does not change the singular routes documented above;
the instance routes belong to the separate instance-scoped daemon contract and
are not part of this branch's singular OpenAPI document. Before stop, the client
requires a valid instance envelope containing the requested target; it never
falls back to the singular stop route, stop-all, or status guessing. Metrics and
stop require a non-empty response identifying exactly that instance, and list
requires a valid envelope. Redirects are not followed. Read operations require
an explicitly selected credential rather than ambient `SPINLOOP_API_TOKEN`.
The daemon token remains an `Authorization`-only value inside the CLI.

## What the host logs about your requests

Every request is summarised in one line on the host's **stderr**, whether it was
served, rejected or failed:

```
time=2026-08-12T10:04:11.412+01:00 level=INFO msg="api request" method=GET \
  path=/v1/logs?offset=4096&limit=8192 status=200 duration=412µs bytes=1180 \
  remote=10.0.0.7:52104
```

The path includes the query string, which only ever carries a cursor or a
bound. **No header and no body is logged**, ever: that keeps the bearer token
out of the log — including the wrong one an unauthorised caller offered — and
keeps a pushed deploy config's serve args and the engine output returned by
`/v1/logs` out of it too. Engine output can contain prompts and model text, and
stderr on a service-managed host usually means a shared journal.

Severity follows the status, so the level control silences routine traffic
before it silences problems:

| Status | Level |
| ------ | ----- |
| 2xx, 3xx | `debug` |
| 4xx (bad token, bad cursor) | `warn` |
| 5xx | `error` |

A node that a fleet polls is quiet at the default level; the successful polls are
`debug`. Run it with `--log-level warn` (or `SPINLOOP_LOG_LEVEL=warn`) and the
polling stays quiet while rejections and failures still show up. Nothing rotates
this output — it goes to stderr, and where that lands is your service manager's
business. See [what gets logged](commands/serve.md#what-gets-logged).
