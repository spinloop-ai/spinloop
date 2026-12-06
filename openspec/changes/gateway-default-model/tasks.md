# Tasks

## 1. The fleet file and the launch's gateway choice (internal/fleet, cmd/spinloop/route.go)

- [ ] 1.1 Add `DefaultModel string` (`yaml:"defaultModel"`) to `GatewayConfig` with a doc comment in the file's voice; verify with `internal/fleet/config_test.go` cases beside `TestGatewaySection`: a section naming `defaultModel` parses it, one naming none leaves it empty, and a file without a `gateway` section is unchanged.
- [ ] 1.2 Add `GatewayDefaultModel string` to `fleet.Choice` and carry `gw.DefaultModel` into it in `routeThroughFleet` beside `GatewayTokenEnv` and `Label`; verify with a `cmd/spinloop/route_test.go` case beside the existing gateway-choice test asserting the choice carries the section's default model.

## 2. The gateway handler (internal/gateway)

- [ ] 2.1 Add `DefaultModel` to `gateway.Options`, hold it on the `Handler`, and in `handleCompletion` apply it when `requestModel` returns an empty model: no default keeps the existing `400`, a default routes `want.Model` to it and marks the request defaulted; verify with `internal/gateway/gateway_test.go` cases beside `TestRequestNamesNoModel` — a model-less request is routed to the node serving the default (body's `model` field filled), and with no default the refusal is unchanged.
- [ ] 2.2 Add the `fillModelField` helper: an empty body becomes `{"model": "<default>"}`, a JSON object gets its `model` key set, a null body a fresh map, and a request naming a model is forwarded untouched; verify with unit tests over each body shape — empty, object without `model`, object with an empty `model`, object naming a model, `null` — asserting the forwarded bytes and that a named model's body is byte-identical.
- [ ] 2.3 Mark the routed log line: add a `defaulted` field beside model, node and outcome when the default applied; verify with a test capturing the gateway's log lines for a defaulted request and a named one.
- [ ] 2.4 Verify the defaulted request behaves as a named one end to end in the handler's own tests: a cold default wakes a node whose source describes it and the request is answered once the engine answers, and a default nothing can serve fails naming the nodes; verify both in `internal/gateway/gateway_test.go` reusing the existing wake fixtures.

## 3. The command (cmd/spinloop/gateway.go)

- [ ] 3.1 Add `--default-model` to `spinloop gateway` (lowercase imperative help in the file's voice) and resolve it in `buildGatewayHandler` — the flag when given and non-empty, else the served file's `gateway` section's `defaultModel`, else none — passing one resolved value into `gateway.Options`; thread the same resolution through `runGatewayLambda`; verify with `cmd/spinloop/gateway_test.go` cases: flag wins over the file, the file's section serves when no flag is given, and neither gives none.
- [ ] 3.2 Name the default in the startup banner when one is in force; verify with the banner test beside the existing "Name %s in the fleet file's gateway section" assertion, and check the Lambda host's startup path still builds (`runGatewayLambda` with a defaulted file).

## 4. The launch path (internal/spinloop, cmd/spinloop, internal/harness)

- [ ] 4.1 Add `DefaultModel string` to `spinloop.Selection` as an apply-time field beside `DiscoveredModels` — set at apply, never parsed from a Spinloop; verify with an `internal/spinloop` test that parsing a Spinloop never sets it.
- [ ] 4.2 In `applyRoutedSpinloop`'s gateway branch, set `sel.DefaultModel` from `choice.GatewayDefaultModel` when the fetched model list contains it, and warn naming the model and what the gateway reports when it does not (no default set, launch proceeds); verify with `cmd/spinloop/code_fleet_test.go` cases beside the existing gateway-launch tests: the default becomes the harness's, an unreported default warns and leaves none, and a Spinloop naming its own model keeps it.
- [ ] 4.3 Consume `sel.DefaultModel` in the adapters where `modelKey(sel)` is empty: opencode's `opencodeBlock` writes `provider/model` as the default when the model is in the merged list, Pi's `piProvider` does the same so its existing note names it, and lucinate's `Apply` passes it to `BuildLucinateConnection`; verify with adapter tests — the opencode config's `model` key, the Pi note, and the lucinate connection's `defaultModel` — each set only when the selection carries one and the model is configured.
- [ ] 4.4 Verify the full launch story against a live test gateway: `spinloop code --fleet` with a section naming a reported default configures the harness with the model list and the default, and the harness launches against the gateway; verify end to end in `cmd/spinloop/code_fleet_test.go` reusing `newModelsGateway`.

## 5. Docs

- [ ] 5.1 Document the section's `defaultModel` in `docs/fleet-file.md` (both gateway-section listings) and the flag plus the model-less-request behaviour in `docs/commands/gateway.md` and `docs/guides/gateway.md`; verify by reading the pages against the fleet-gateway and fleet-config deltas — every scenario's behaviour is stated somewhere a user would look.

## 6. Whole-change verification

- [ ] 6.1 `go test ./... -cover` passes with total coverage still at or above 80%, `go vet ./...` clean, `gofmt -l .` empty; verify by running all three and reading the output.
- [ ] 6.2 `openspec validate gateway-default-model --strict` passes; verify by running it.