# Tasks

## 1. Capturing the response

- [x] 1.1 Add the `statusRecorder` `http.ResponseWriter` wrapper in
  `internal/gateway/gateway.go` (first `WriteHeader` code, default 200,
  first-write timestamp, recorded proxy error; `Flush()` delegation and
  `Unwrap()`) and verify with a unit test that a handler which writes 201
  explicitly, one that never calls `WriteHeader`, and a flush-per-write
  stream each land the expected status and first-write behaviour.
- [x] 1.2 Parse the `stream` flag in `requestModel` and verify table tests:
  `"stream":true`, absent, and non-JSON/empty bodies map to
  true/false/false without changing the 400 behaviour for malformed bodies.

## 2. The one line

- [x] 2.1 Rewire `handleCompletion`/`proxy`: start the clock on entry, wrap
  the `ResponseWriter` through `proxy`, and emit the single completion line
  after the response ends — `model`, `node`, `woken`, `bytes`, `stream`,
  `status`, `ttfb`, `duration` at `Info` — verifying the existing
  `TestRoutedRequestLeavesOneLogLine` still sees exactly one line and its
  assertions extend to `bytes` matching the sent body, `stream=false`, and
  `status=200`, with no part of the body present.
- [x] 2.2 Fold the engine-failure outcome into that line: `ErrorHandler`
  records the error on the recorder instead of logging `route failed`, and
  the completion line carries it at `Error` with `status=502`; verify with a
  test that a routed request to an engine whose port is closed leaves
  exactly one log line containing the error and no `routed`/`route failed`
  pair.

- [x] 2.3 Document the routed-request line's fields in the "Reading the
  gateway's logs" section of `docs/commands/gateway.md` and verify a sample
  line pasted from a test run matches the documented field names.

## 3. Streaming and integration

- [x] 3.1 Verify the existing streamed-request test still passes through the
  recorder with the stream intact, and add an assertion that its completion
  line reads `stream=true` with a non-zero `ttfb`.

## 4. Refused completions

- [x] 4.1 Return the fully-read body from `requestModel`'s malformed-JSON
  path (keeping the MaxBytes path bodyless) and extend its table test to pin
  that; verify the table test passes.
- [x] 4.2 Add `logRefused` (one `Warn` line, `msg=refused`, `status`,
  `duration`, `error=` always, `model=`/`bytes=` when parsed) and call it
  from every refusal in `handleCompletion` — 413, malformed 400, no-model
  400, preference 400, routing 502, nothing-serving 503; replace
  `TestRefusedRequestsLeaveNoLine` with tests that each refusal leaves
  exactly one line with its status and reason, that the 413 line names the
  limit and carries no `bytes`, and that a no-model line carries its `bytes`
  — verify with the logging tests green.
- [x] 4.3 Document the refused line in `docs/commands/gateway.md` beside the
  routed one and amend the `docs/commands/logs.md` gateway sentence to say
  every completion leaves a line, routed or refused; verify a real refused
  sample line matches what is documented.

## 5. Life beyond the request line

- [ ] 5.1 Count reply bytes on the recorder (`Write` override) and add
  `resp_bytes` to the routed line; extend the routed and streamed tests to
  assert the reply size matches the engine's body exactly, and add the field
  to the `docs/commands/gateway.md` table and sample; verify with the
  logging tests green and a recaptured real line matching the docs.
- [ ] 5.2 Add `Handler.LogStart(listen)` and call it from the foreground
  serve and the Lambda path, so startup logs one `starting` line naming
  fleet, listen, auth, wake, prefer, max-request-bytes, nodes and version;
  verify with a unit test on the fields and a docker-suite assertion that a
  booted gateway logged `msg=starting`.
- [ ] 5.3 Time the wake in `wakeFor` and log one `woke` line (node, model,
  waited) when a request started a node; extend the cold-wake unit test to
  assert `msg=woke` with a positive `waited`, and the docker wake assertion
  to expect it; verify both.
- [ ] 5.4 Diff node standings at each real fan-out in `reading()` and log
  one `topology` line per changed node (`was=`/`now=`), seeding silently on
  the first reading; verify with tests for running→idle, a node going
  unreachable, the silent first reading, and a stable fleet logging
  nothing; document the line in `docs/commands/gateway.md`.

## Workflow follow-up

- Run `go test ./... -cover` (keep total >= 80%), `go vet ./...`, gofmt.
- Archive this change (`openspec-archive-change`) before merging, per the
  repo workflow.
