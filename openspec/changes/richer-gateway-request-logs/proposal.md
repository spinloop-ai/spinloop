# Proposal

## Why

The gateway's routed-request log line says only the model, the chosen node and
whether the node was woken. An operator debugging a fleet — "why was that
request slow?", "did the agent actually stream?", "how big did these prompts
get before a node chokes?" — learns nothing of the request's size, whether it
streamed, how the engine answered, or how long the gateway held it. The line
also arrives before the proxy runs, so a request whose engine fails to answer
leaves a cheerful `routed` line and a separate `route failed` line, and the
one-line-per-request the spec promises is really two.

## What Changes

- The routed-request log line is emitted **after** the request completes and
  now carries, beside model, node and woken:
  - `bytes` — the request body's length in bytes (the prompt's "length"; the
    gateway never logs the body itself, and this keeps that invariant);
  - `stream` — whether the request asked for a streamed reply;
  - `status` — the HTTP status the caller received (the engine's own, or the
    gateway's 502 when the engine failed to answer);
  - `ttfb` — time to the first byte written back to the caller, which for a
    streamed completion is the model's thinking time;
  - `duration` — how long the gateway held the request, including any wait
    behind a starting engine or a wake.
- A request whose engine fails to answer leaves **one** line with the failure
  as its outcome (level `Error`, `status=502`, `error` named), not a `routed`
  line plus a `route failed` line.
- Refused completions — oversized (413), malformed (400), naming no model
  (400), or the fleet holding nothing to serve or wake (503) — are no longer
  silent: each leaves **one** `refused` line (level `Warn`) naming the status,
  the refusal's reason, and whatever of the request was parsed before the
  refusal (model, size). The no-request-body invariant is unchanged.
- The `fleet-gateway` spec's reuse-and-logging requirement is amended so the
  richer single line is the specified behaviour, and a new requirement makes
  refused completions log their own line.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `fleet-gateway`: the requirement that each routed request SHALL be logged
  as one line is amended — the line is logged when the request completes and
  names the request's size and stream flag beside the model and node, and the
  response's status and timings as its outcome; a failed engine is that same
  line's outcome rather than a second line. A new requirement adds the
  refused-completion line. The no-request-body invariant is unchanged.

## Impact

- `internal/gateway/gateway.go` — `handleCompletion` (parse `stream`, move the
  log line after proxying, log every refusal path), `requestModel` (also
  report the stream flag), `proxy`/`ErrorHandler` (fold `route failed` into
  the one line), and a small `ResponseWriter` wrapper capturing status and
  first-write time.
- `internal/gateway/gateway_test.go` — the one-line logging test gains field
  assertions; new tests for the streamed flag, the single failed-route
  line, and the refused line.
- `docs/commands/gateway.md` — the "Reading the gateway's logs" section
  describes the routed line's fields and the refused line; `docs/commands/
  logs.md`'s gateway section says every completion leaves a line, routed or
  refused.
- No wire format, endpoint, or config change; log consumers (`spinloop logs
  --node gateway`, CloudWatch) see the same text-handler lines with more
  fields.
