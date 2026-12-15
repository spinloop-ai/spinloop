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

**Refusals log their own line, `msg=refused` at `Warn`, from each early
answer in `handleCompletion`.** Every refusal there is one `writeError`
followed by a `return`, so each site gains a `logRefused` call; a shared
helper would thread a closure through the handler for no clarity. `Warn`
because nothing broke — the caller sent something unusable or the fleet
cannot answer, and both deserve an operator's eye without the `Error` noise
reserved for a gateway that failed to proxy. The line carries what the
refusal knew: `status`, `duration`, `error=` always; `model=` and `bytes=`
when the refusal came after that much was parsed. The 413 has read only up
to the limit — and the body-limit requirement forbids handing an
unread-in-full body on — so its line carries no `bytes`; the reason names
the limit, which is the actionable number. Auth (`401`) and unknown-path
(`404`) refusals stay unlogged on purpose: they are not completions, carry
no request facts, and a probing client would flood the log.

**A malformed body now comes back with the parse error** from
`requestModel` — it was read in full; only its JSON failed — so a 400 line
can carry its `bytes`. The "never a body not read in full" rule still holds
exactly where it bit before: the `*http.MaxBytesError` path still returns
nothing.

**`resp_bytes` is counted, never observed.** `statusRecorder` overrides
`Write` to add up what the proxy copies out — a length as it passes, no
parsing, so the gateway stays indifferent to the reply's shape (it never
learns to read SSE today and must not start to). The routed line gains one
attr; the refusal lines do not carry it, as a refusal's reply is the
gateway's own error JSON and small by construction.

**The startup banner is the handler's own words, spoken from the serving
paths.** `Handler.LogStart(listen)` composes it from what the handler
already holds — fleet path, auth mode from the token's presence, wake
policy and prefer from the file, limit, node count, version — so foreground
and Lambda say the same thing about themselves from the same facts. The
existing stdout address lines stay untouched: the banner belongs on stderr
with every other log line, not a second voice on stdout.

**Node changes diff at the fan-out, not at a poller.** `reading()` already
takes a real fan-out at most once per `cacheTTL`, and the dashboard's
`/v1/fleet` polls keep it ticking even when no requests flow — the diff
rides that, so flips are timestamped by the same readings that drive
routing, with no second observation drifting from the first. A node's
*standing* is its reachability, state and served model as one string
(`running:org/x`, `idle`, `unreachable`); equality of that string is
silence. The first reading only seeds the map: a gateway starting against
a half-up fleet has nothing it watched change. `Info`, one line per
changed node — `was=`/`now=` — and the common flap (running→not-ready→
running) stays out of the standing: readiness churn is the wake path's
story, already told by the waiting and woke lines.

**The wake line times `Wake` itself**, not the request: the routed line's
`duration` already carries the caller's full span; `msg=woke node model
waited=` answers the narrower "how long did the cold start take", and it
appears only when the request actually started something
(`choice.Woken`) — a request that merely waited behind a node already
loading is told by the waiting line it already produced.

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
- A broken caller hammering the gateway now writes a refused line per
  request: volume, not correctness. Accepted — the flood is exactly the
  signal an operator wants (and `--verbose`-less default logging was never
  a rate limit); deduplicating refusals would hide the rate, which is the
  useful fact.
