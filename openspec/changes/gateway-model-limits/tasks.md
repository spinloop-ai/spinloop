# Tasks

## 1. CDK: carry contextSize in the control plane replies

- [x] 1.1 Add `contextSize` to `readDeployFacts` in `remote/lambda/start/index.ts` (alongside `runner`/`modelId`/`servedName`) and to the two `StatsResult` branches in `remote/lambda/stats/index.ts` (stopped + running), and to `remote/lambda/shared/stats.ts` types; run `pnpm test` and `tsc --noEmit` in `remote/` and confirm both pass
- [x] 1.2 Carry `contextSize` in the start Lambda's status reply (it already spreads `deploy`); verify the existing start/stats Lambda tests assert it and add cases where they do not

## 2. Go: carry the context size through the daemon and the cloud node

- [x] 2.1 Add `ContextSize` to `daemon.StatusResponse` and to the metrics `Stats` shape, set from the served record (set alongside `SetServed`); run `go test ./internal/daemon/... ./internal/metrics/...`
- [x] 2.2 Add `ContextSize` to `cloud.Response`/`cloud.StatsResponse` and map it in `statusFromCloud`/`statsFromCloud` in `internal/fleet/cloud_node.go`; run `go test ./internal/fleet/... ./internal/cloud/...`
- [x] 2.3 Make `cloudConfigFor` in `internal/gateway/gateway.go` build the `DeployConfig` with `ContextSize` from the stats reply; run `go test ./internal/gateway/...`

## 3. Gateway: list the context size with each model

- [x] 3.1 Change `wakeableModels` to carry `{name, contextSize}` per node and `handleModels` to write `contextSize` on each list item where the gateway knows it (running node: from its status reply; stopped wakeable node: from the config it would start with); run `go test ./internal/gateway/...`
- [x] 3.2 Add tests: a running node reports its context size; a stopped wakeable node lists the size its config declares; an unreported model is listed without one; run the full suite

## 4. Harness apply: write the limits for discovered models

- [x] 4.1 Change `spinloop.Selection.DiscoveredModels` from `[]string` to a typed slice carrying `ID` and `ContextSize`; update `fetchGatewayModels` in `cmd/spinloop/main.go` to parse the new field; run `go test ./cmd/spinloop/...`
- [x] 4.2 Write the limit in `opencodeBlock` and `piProvider`: where the gateway reports a size, each discovered model carries `limit: {context, output}` — context = the reported size, output = `contextsize.DefaultOutput(context)`; where it reports none, the model is listed unlimited; run `go test ./internal/harness/...`
- [x] 4.3 Add tests covering: a discovered model with a reported size gets both limits; an unreported one is listed unlimited; run the full suite

## 5. Docs, spec sync and archive

- [x] 5.1 Update `docs/commands/gateway.md`, `docs/guides/gateway.md` and any docs naming the models list shape to mention the context-size field; run the docs build or at least confirm the pages render
- [x] 5.2 Sync the delta specs into `openspec/specs/{fleet-gateway,daemon-api,remote-node,fleet-routing}/spec.md` and archive the change; run `openspec status --change gateway-model-limits` to confirm
- [x] 5.3 Run the full suite (`go test ./...`, `pnpm test` in `remote/`) and `go vet ./...`

## 6. Redeploy and verify

- [ ] 6.1 Apply the CDK change (the two Lambdas) and redeploy the control plane; verify the deployed gateway's `/v1/models` reports the context size
- [ ] 6.2 Launch through the deployed gateway with `spinloop code --fleet <fleet>` and confirm the harness config carries the model's context and output limits, not the schema default
