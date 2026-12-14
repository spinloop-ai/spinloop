# Tasks

## 1. Completion core

- [x] 1.1 In `cmd/spinloop/complete.go`, give the shared `--node` completion
  a `withGateway` core: resolve the fleet in force as today; when set and
  the loaded config names a `gateway` section, add `fleet.ReservedNodeName`
  after the fleet's node names and before the plane's. `compNodeNames`
  keeps its current signature and offers no gateway name.
- [x] 1.2 Add `compLogNodes` (flag-completion signature, appending the
  parsed `--fleet` value like `compNodes`) calling the core with the
  gateway name on, and register it for `--node` on the `logs` command in
  `cmd/spinloop/logs.go`.

## 2. Tests

- [x] 2.1 In `cmd/spinloop/complete_test.go`, add a test driving
  `complete(t, "logs", "--node", "")` beside a temp `fleet.yaml` with a
  `gateway` section: `gpu-box` and `gateway` offered, gateway before plane
  names, directive `:4`; and the same with no `gateway` section: no
  `gateway` offered.
- [x] 2.2 Assert the negative on another surface: `complete(t, "fleet",
  "status", "--node", "")` beside the gateway-bearing fleet does not offer
  `gateway`.
- [x] 2.3 Keep the gateway signpost suite honest: confirm
  `gateway_logs_test.go` and the completion guard (`TestCompletionCoversTree`)
  still pass unchanged.

## 3. Verify

- [x] 3.1 `gofmt -w`, `go vet ./...`, `go test ./...` green locally.
