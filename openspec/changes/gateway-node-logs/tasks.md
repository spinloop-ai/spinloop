# Tasks

## 1. Reserve the node name `gateway`

- [ ] 1.1 Add `fleet.ReservedNodeName` ("gateway") and refuse it in
  `Config.validate()` with an error naming the reservation and the fix
  (rename the node); verify with new cases in `internal/fleet/config_test.go`
  (a node named `gateway` fails through `Load`; `gateway-box` still parses;
  `ForCloudNode` assembly gets the same refusal) — `go test ./internal/fleet/`
- [ ] 1.2 Document the reservation beside the gateway section in
  `docs/fleet-file.md`; verify by reading the page against the
  fleet-config delta spec

## 2. `spinloop logs --node gateway`

- [ ] 2.1 Intercept the reserved name in `runLogs` (cmd/spinloop/fleet_logs.go)
  before target resolution: resolve the fleet without a node name, require the
  `gateway` section (failing naming the missing section), and hand off to the
  gateway log reader; the positional spelling takes the same path and the
  plane is never consulted; verify with cases in the logs tests (named file,
  discovered default, no fleet file, no gateway section, `--node`/positional
  agreement) — `go test ./cmd/spinloop/ -run Logs`
- [ ] 2.2 Add `cmd/spinloop/gateway_logs.go`: probe the deployed stack with
  the existing `probeGatewayStack` seam (a non-deployed gateway fails with the
  streaming-limit line plus the probe's reason), read the group with
  `cloud.FetchGatewayLogs` over the `--since` window and `--limit`, print
  unlabelled text or `fleetLogJSON` (`node: "gateway"`), and follow with
  `followUntilInterrupted` + `cloud.FollowCursor` at `fleetLogsInterval`;
  `--source`/`--instance` are ignored; verify with tests substituting the
  `probeGatewayStack` and `fetchGatewayLogsFn` seams (one-shot tail, window,
  limit, follow resumes via the cursor, json shape, foreground-gateway
  refusal) — `go test ./cmd/spinloop/ -run GatewayLogs`
- [ ] 2.3 Update `docs/commands/logs.md` for `--node gateway` (source,
  follow, the cloud-deployed limit, the reserved name); verify by reading the
  page against the fleet-client delta spec

## 3. The `spinloop gateway logs` signpost

- [ ] 3.1 Add the `logs` signpost subcommand to `gateway` (visible in help,
  own `--fleet` flag, no I/O): it fails naming `spinloop logs --node gateway`
  and the fleet file in play — the given `--fleet` value, else the working
  directory's `fleet.yaml`; verify with tests (the error names the command and
  the file, the explicit `--fleet` is carried into the hint, the subcommand
  appears in the gateway command's help) — `go test ./cmd/spinloop/ -run Gateway`
- [ ] 3.2 Update `docs/commands/gateway.md` (and the command index if it
  lists subcommands) for the signpost; verify by reading the page against the
  fleet-gateway delta spec

## 4. Whole-suite verification

- [ ] 4.1 `gofmt -w ./...`, `go vet ./...`, `go test ./... -cover` with total
  coverage still ≥ 80%, and `openspec validate gateway-node-logs --strict`
