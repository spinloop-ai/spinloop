# Design

## Context

See `proposal.md` — Why. Today `handleCompletion` logs `routed` (model, node,
woken) *before* `proxy` runs, so the line can carry no outcome; the only
outcome line is the separate `route failed` the proxy's `ErrorHandler` logs
when the engine cannot be reached. `requestModel` already buffers the body
(to route on its `model` field), so size and `stream` are on hand at no
extra cost. `proxy` sets `FlushInterval: -1`, so whatever wraps the
`ResponseWriter` must keep streaming working.

## Goals / Non-Goals

**Goals:**

- One completion line per routed request, written when the response ends,
  carrying size, stream flag, status and timings beside model and node.
- The failure of an unreachable engine rides that same line at `Error`
  level; no `routed`-then-`route failed` pair.
- Streaming reaches the caller byte-for-byte and flush-as-produced, exactly
  as today.

**Non-Goals:**

- Per-request logging of the other endpoints (`/v1/models`, `/v1/fleet`,
  `/health`) — only completions carry a prompt worth describing.
- Token counts: the gateway is not a tokenizer; `bytes` is the honest
  length proxy. (The engine's usage numbers, if it sends any, belong to
  daemon metrics, not this line.)
- Structured (JSON) log output — the `commandLogger` text handler stays.

## Decisions

**Where the line is written: at the end of `handleCompletion`, not in
`proxy`.** The completion handler owns the whole span — read, route, wait,
wake, proxy — and the line's duration should be that span. Logging inside
`proxy` would miss the time a cold request spent waiting for a node; a
`defer` in `ServeHTTP` would also catch unrouted requests (413s, 401s) that
have no node or outcome to name. A `start` clock taken on entry to
`handleCompletion` feeds both `ttfb` and `duration`.

**A `statusRecorder http.ResponseWriter` wrapper passed into `proxy`.** It
captures the first `WriteHeader` code (defaulting to 200 when none is
written, which is Go's own semantics), stamps `firstWrite` once, and records
the `ErrorHandler`'s error. It implements `Flush()` by delegating to the
underlying writer and exposes `Unwrap()` for `http.ResponseController`, so
the ReverseProxy's `-1` flush interval keeps streaming as it does today —
the existing stream test is the guard. Alternative: a `httputier`-style
per-write inspection middleware — rejected as more machinery for the same
three facts.

**`requestModel` also parses `stream`.** One JSON pass over an already
buffered body; returns `(model string, stream bool, body []byte, err error)`
rather than a struct — three siblings stay more readable than a named tuple
at the single call site. A body that is not JSON or carries no `stream`
key logs `stream=false`, the same non-event as a caller omitting it.

**`bytes` is the buffered body's length** — what the gateway read, after
transport decoding. It is a request-size signal for capacity and 413
forensics, not a token count.

**Levels: `Info` for an answered request, `Error` when the gateway could not
proxy it** (`ErrorHandler` fired). An engine's own 4xx/5xx rides an `Info`
line with its status — the gateway served the exchange; the engine's error
is the engine's to log. `route failed`'s log goes away with the fold;
`ErrorHandler` still writes the 502 body the caller sees, and the one line
carries `error=`.

**Field names follow the daemon's existing slog house style** (lowercase
keys): `model`, `node`, `woken`, `bytes`, `stream`, `status`, `ttfb`,
`duration` — durations via `slog.Duration`, as the supervisor logs `grace`.

## Risks / Trade-offs

- The wrapper swallows an interface the proxy needs → implement `Flush` and
  `Unwrap`, lean on the existing streamed-request test; a client-cancelled
  mid-stream case simply ends the line early with the status already sent,
  which is the honest record.
- The line arrives after the response instead of before the proxy: an
  operator watching `-f` sees cold requests' lines land seconds (or
  minutes) after the request, not at arrival. Accepted: a line whose
  outcome was guessable was worth less than its truth; the
  `waiting for a starting engine` and wake-progress lines still mark
  arrival.
- Busier single line (eight attrs): text-handler lines get longer. Accepted
  — these lines are read one at a time while debugging, and the fleet's log
  reader already streams whatever text arrives.
