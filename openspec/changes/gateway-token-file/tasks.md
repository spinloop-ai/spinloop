# Tasks

## 1. The gateway provider key becomes fleet's

- [x] 1.1 Move `gatewayProviderKey` and `slugify` from `cmd/spinloop/main.go`
  to `internal/fleet` beside `GatewayConfig.Label()`, exported as
  `GatewayProviderKey`; update `cmd/spinloop` call sites and verify
  `go test ./cmd/spinloop/... ./internal/fleet/...` passes, with the key
  tests moved across (slugify behaviour unchanged: `"localhost:4000"` →
  `gateway-localhost-4000`, empty label → `gateway`).

## 2. The managed token file in internal/config

- [x] 2.1 Add `GatewayTokenPath(key)`, `WriteGatewayToken(key, token)` and
  `RemoveGatewayToken(key)` to `internal/config`, under spinloop's own
  config directory (`gateway-tokens/<key>`), written `0600` with the token
  as the only contents and `RemoveGatewayToken` a no-op when no file exists;
  verify with unit tests covering the path, the `0600` mode, the contents,
  rewrite-over-existing, and removal.

## 3. The selection carries a token file to the opencode adapter

- [x] 3.1 Add the programmatic-only `APIKeyFile` field to
  `spinloop.Selection` (never parsed from a Spinloop file, like
  `DisplayName`/`DiscoveredModels`); verify the spinloop package's parse
  tests still pass and a parse never populates it.
- [x] 3.2 In the opencode adapter's `Apply`, override the built block's
  `options.apiKey` with `catalog.FileRef(sel.APIKeyFile)` when the field is
  set; verify with an `internal/harness` test that the written block's
  `apiKey` is the file reference, that an unset field keeps the `{env:}`
  rendering, and that the Pi and lucinate adapters ignore the field.

## 4. The gateway-routed apply surface writes and removes the token file

- [x] 4.1 In `cmd/spinloop/main.go`'s gateway-routed launch path, write the
  resolved token via `config.WriteGatewayToken` for
  `fleet.GatewayProviderKey(gatewayLabel)` and set `sel.APIKeyFile` before
  `applySelection`, keeping the fail-before-write order when the token is
  unresolvable; in the block-removal paths (`unapply`/`remove`), remove the
  token file for the removed provider key; verify with `cmd/spinloop` tests
  (extending `code_fleet_test.go`) that an applied gateway block references
  the file, the file exists `0600` with the token, and unapply/remove takes
  the file with the block.

## 5. The orchestrator's dispatch names by gateway and delivers the token file

- [x] 5.1 Thread the gateway label through `orchestratorGateway` and
  `runOrchestratorCommand` into `internal/orchestrator`: `gw.Label()` from
  the fleet file, `fleet.GatewayConfig{URL: addr}.Label()` for an explicit
  `--gateway`; replace `providerKey(node)` with
  `fleet.GatewayProviderKey(label)` and the display name with
  `catalog.CloudProviderLabel("Gateway", label)` in `resolvePlan` and the
  one-shot form; verify with dispatcher tests that the plan's provider key,
  display name and args name the gateway while the model stays the matched
  node's, and that no per-node key is produced.
- [x] 5.2 Give the bare `Dispatcher` the token-file path (keyed by the
  gateway provider key via `config.WriteGatewayToken`), write the token
  before `Apply` and set `plan.sel.APIKeyFile`; leave the docker launcher on
  the environment path (no `APIKeyFile`, container env carries the token);
  verify with tests that the bare backend's block carries the file reference
  with the file on disk `0600`, the docker backend's rendered config keeps
  the `{env:}` form, and the environment injection still happens for both.
- [x] 5.3 Check `examples/fleet-docker/` (the CI-run fleet integration
  test) for assertions on the dispatch provider key or block contents and
  update them to the gateway naming; verify the example's own test script
  passes.

## 6. Documentation

- [x] 6.1 Update the docs site pages that describe the dispatch provider
  block and the gateway-routed launch (naming, and the token file: where it
  lives, `0600`, its life is the block's); update `docs/maintainer/internals.md`
  with the mechanism and the opencode service-environment rationale; verify
  the docs build (`scripts/docs-serve.sh` or `mkdocs build`) and that no page
  still describes the dispatch block as per-node.

## 7. Integration verification

- [x] 7.1 Run `gofmt -w ./...`, `go vet ./...` and `go test ./... -cover`
  with total coverage still >= 80%.
- [x] 7.2 Verify against the live gateway end to end: build HEAD, run the
  repro (`/tmp/spinloop-repro` fleet + a benign one-word item) with
  `OPENAI_API_KEY=foo`, and confirm the item succeeds, the harness config
  holds one `gateway-<label>` block referencing the token file (not
  `spinloop-orchestrator-<node>`), the token file is `0600`; then remove
  the repro's provider block and token file from the local harness config.