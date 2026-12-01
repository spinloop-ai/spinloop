# Tasks

## 1. Cloud engine key from the plane (internal/fleet)

- [x] 1.1 Add the in-memory `engineKeyCache` to `Config`, created wherever the plane inventory cache is created; verify `go build ./...` succeeds
- [x] 1.2 Add `cloudEngineKey(ctx, n, fresh)` (plane first via `cloud.Env`, cached; fallback to `engineTokenEnv`/`apiKeyEnv`; error naming node, plane failure and both places) and `RefreshCloudEngineKey`; verify with unit tests against a fake plane covering: plane key returned and cached, two nodes with different keys, fallback to fleet-wide and per-node references, named-but-unset reference, nothing named and plane failing
- [x] 1.3 Make `engineKeyFor` take a context and use `cloudEngineKey` for cloud nodes; make `choiceFor` use it for woken cloud nodes too; add `Choice.KeyFromPlane`; verify with tests that a running and a woken cloud node's `Choice` carry the plane key and `KeyFromPlane`
- [x] 1.4 Update existing `internal/fleet` tests whose expectations assumed the reference wins or a missing reference fails; verify `go test ./internal/fleet/...` passes

## 2. Gateway (internal/gateway, cmd/spinloop/gateway.go)

- [x] 2.1 Wrap the proxy's transport so a `401` on a plane-sourced key reads the key again and, if it changed, resends the buffered request once to the same node; verify with gateway tests: key changed → second attempt answered; key unchanged → `401` passed through, one attempt; second `401` → passed through, two attempts; fallback key → no refresh
- [x] 2.2 Add a gateway test with two cloud nodes holding different plane keys and an `apiKeyEnv` holding a third value; verify each node's engine receives its own key
- [x] 2.3 Change the gateway startup check so a cloud node with no named reference passes and a named-but-unset reference still fails; verify with tests in `cmd/spinloop`

## 2b. Lambda-hosted gateway (remote/, cmd/spinloop/gateway_hosting.go)

- [x] 2b.1 Export `EnvFnArn` from the control-plane stack; give the gateway stack an `envUrl` prop, `SPINLOOP_CLOUD_ENV_URL`, and the env function in both invoke statements; verify with the `remote/` stack tests (`pnpm test`)
- [x] 2b.2 Make `spinloop gateway deploy` require the `EnvFnArn` and `EnvUrl` outputs and pass `-c gatewayEnvUrl=…`; verify with `cmd/spinloop` gateway hosting tests
- [x] 2b.3 Update the gateway docs to say the hosted gateway reads keys from the plane and that an older plane needs `spinloop cloud bootstrap` first; verify by reading the page

## 3. Routing for `spinloop code --fleet`

- [x] 3.1 Verify through a `cmd/spinloop` test (or the existing routed-launch tests) that a fleet-routed launch to a cloud node places the plane key in the agent's environment, and that an exported `OPENAI_API_KEY` still wins

## 4. Docs

- [x] 4.1 Update the fleet file and gateway docs under `docs/` that describe `apiKeyEnv`/`engineTokenEnv` for cloud nodes to say the key comes from the control plane and the references are a fallback; verify `grep -rn apiKeyEnv docs` shows no page claiming it is required for cloud nodes

## 5. Integration

- [x] 5.1 Run `go vet ./...`, `go test ./...` and `go test ./... -cover` (total stays at or above 80%); verify all pass

## Workflow follow-up

- Archive the change before merging the PR.
