## 1. The fleet file's `affinity` setting

- [ ] 1.1 In `internal/fleet/config.go`, add `Affinity` (`session` | `off`), `ParseAffinity`, the `affinity` field on `Config`, validation in `validate()`, and a `Config.Affinity()` accessor that resolves an empty value to `session`. Verify with table tests in `config_test.go`: both values parse, an empty value resolves to `session`, and `affinity: sticky` fails with an error naming `session` and `off`.
- [ ] 1.2 Document `affinity` in `docs/fleet-file.md` next to `prefer` and `wake`: what it does, the default, that it affects the gateway only, and when to choose `off` (for example, consolidation under `prefer: active`). Verify that `scripts/docs-serve.sh` (or a local `mkdocs build`) renders the page without warnings.

## 2. Ordering candidates by session in the selector

- [ ] 2.1 In `internal/fleet/select.go`, add `Want.Affinity []byte` and a pure `rendezvous(cands, digest)` that orders candidates by FNV-1a 64 of the digest followed by the node name, highest first, with ties broken by name. In `choose`, use it in place of `rank` when `Affinity` is non-empty. Verify with unit tests: the order is the same however the fleet file is ordered; removing the winning node promotes the runner-up; adding a node moves sessions only to that node (checked over a few thousand random digests); an empty `Affinity` leaves the current `rank` behaviour unchanged.
- [ ] 2.2 Verify in `select_test.go` that affinity never adds a candidate: with a digest whose top-scoring node is not ready, is serving another model, or has failed to answer, `choose` picks the next valid node, and it still returns `ErrNoneServing` when no node is valid.

## 3. Deriving a session in the gateway

- [ ] 3.1 In `internal/gateway/gateway.go`, widen `requestModel` to return the session digest and its source (`header` | `conversation` | `none`) from the single decode it already does. Use the `X-Spinloop-Session` header first, then the canonical `{model, tools, messages[..first user]}` for `/v1/chat/completions`, with the domain-separated SHA-256 described in design.md. Verify with table tests: a longer later turn gives the same digest; whitespace and key order make no difference; a different first user message gives a different digest; the `user` field is ignored; `/v1/completions` without the header gives `none`; messages with no user message give `none`; a `messages` or `tools` field of the wrong shape gives `none` with no error, and the request still routes; and the header takes precedence over the body.
- [ ] 3.2 In `handleCompletion`, set `want.Affinity` when `h.cfg.Affinity()` is `session`, and add `slog.String("session", source)` to the `routed` log line. Verify with `gateway_test.go` fixtures that use two fake nodes serving one model: successive turns of one conversation reach the same node whatever their idle times; `affinity: off` falls back to ranking by idleness; and the log line carries the source but neither the header value nor any body text (extend `TestRoutedRequestLeavesOneLogLine`).
- [ ] 3.3 Verify the guards hold end to end through the handler: when the session's node becomes not ready or loopback-bound, the request goes to the other node; and with nothing serving the model, a request that has a session still wakes a node and is held for it, exactly as one without a session is.
- [ ] 3.4 Add `Affinity` (`json:"affinity,omitempty"`) to `Topology`, filled only when the file declares it. Verify that the `/v1/fleet` tests show it absent when undeclared and `off` when declared.
- [ ] 3.5 Add a benchmark for session derivation on a 64 MiB chat body, and verify that it stays within the same order of magnitude as the existing `json.Unmarshal` of the body. Record the result in the PR description.
- [ ] 3.6 Update the "Routing a request" section of `docs/commands/gateway.md` to cover session affinity, the `X-Spinloop-Session` header, what the derived session covers, why `user` is not used, and the `session=` log field. Verify that the docs build renders it.

## 4. Integration

- [ ] 4.1 Run `go test ./... -cover` and `go vet ./...`, and verify that total coverage stays at or above 80%.
- [ ] 4.2 Verify that `openspec validate gateway-session-affinity --strict` passes.
