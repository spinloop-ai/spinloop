# Tasks

## 1. Work items name a model

- [ ] 1.1 Add the required `model` field to `Item`/`fileItem` in `internal/orchestrator/items.go` — parsed, validated with the item's other required fields (an item with no model is an error naming the item), and rendered in the file form — with `workfile_test.go`/`ParseItems` tests covering: a minimal item with a model parses; a missing model fails naming the item; tags keep their `key=value` validation as pacing labels.
- [ ] 1.2 Update the work list API's add path and `cmd/spinloop/work.go`'s `work add` to carry the model (a `--model` flag the command requires; the API's POST body carries it), with `cmd/spinloop/work_test.go` covering the flag reaching the API and a missing model being refused by the API.

## 2. The run's own concurrency limits

- [ ] 2.1 Add the `concurrency` section (`total`, `tags` map) to harness.yaml parsing and validation in `internal/orchestrator/harnessconfig.go` — a total and each per-tag limit a positive whole number, tag keys `key=value` pairs, refused before the command works an item naming the entry — with `harnessconfig_test.go` covering parsing, each refusal, and no section meaning no limits.
- [ ] 2.2 Add the `--concurrency` flag to `spinloop orchestrator` in `cmd/spinloop/orchestrator.go`, resolving flag-over-harness.yaml for the total the way `--harness`/`--dispatch` resolve, registering its completion, and passing the resolved limits into `orchestrator.Config` — with a `cmd/spinloop` test covering the flag winning and the file's total standing where the flag is absent.

## 3. The run knows the fleet's topology not at all

- [ ] 3.1 Replace `Topologist`/`GatewayTopologist`/`Topology`/`Node` in `internal/orchestrator` with a gateway health reader (bearer-authenticated `GET /health`, the run's tick), delete the matching (`Match`, `carriesAll`, `rankBy`) and the topology types, and rework the loop in `run.go`/`worklist.go`: health before the first pass (failure ends the command naming the gateway), health per pass, and a mid-run health failure ending the run with the clean end — agents stopped, items back in the backlog — with reworked `orchestrator_test.go`, `gateway_test.go` and `integration_test.go` covering: startup failure names the gateway; a mid-run gateway stop requeues its items; an interrupt arriving with the check failing is not reported as the gateway stopped.
- [ ] 3.2 Rework `pass` in `worklist.go` to admit every backlog item under the resolved limits — no matching, no ranking, launch in priority order — and log `item launched` with the item's model and no node, `item ended`/`item aborted` without a node — with `orchestrator_test.go` covering: priority order under the limits, a tag limit bounding its own items, no limits admitting without a declared bound, and the log lines carrying the model and no node.

## 4. Dispatch without a node

- [ ] 4.1 Change `Launcher.Launch` to `Launch(item, logPath)` in both backends (`dispatch.go`, `dispatch_docker.go`), taking the provider block's model from `item.Model`, with the dispatcher and docker tests covering the block carrying the item's model and an item failing on a missing directory as before.

## 5. Records, views and surfaces show the model

- [ ] 5.1 Drop `Node` from `ItemState` in `internal/orchestrator/state.go` and gain `Model` on `ItemView` (joined from the item in `Join`), with `api_test.go` covering the API list carrying the model and a state file written before this change (carrying a `node` key) loading unchanged.
- [ ] 5.2 Update the work list surfaces — the startup and `work list` tables in `cmd/spinloop/work.go` (the node column becomes model) and the work board in `cmd/spinloop/work_board*.go` (a running card shows the model it runs against; the add form carries the model field, six fields with four marked required) — with `work_test.go`/`work_board_test.go` covering the columns, the card and the form.

## 6. The fleet file no longer declares concurrency

- [ ] 6.1 Remove the `concurrency` section from `internal/fleet/config.go` — the field, its validation, and its limit helpers — and refuse a fleet file that declares a `concurrency` key, values or none, naming the section and harness.yaml as its new home, with `config_test.go` covering the refusal and the section's absence parsing as before.
- [ ] 6.2 Drop the concurrency field from the gateway's topology reply in `internal/gateway/gateway.go`, with `gateway_test.go` covering the topology carrying wake, ranking and the nodes and no concurrency — and the fleet dashboard and `gateway show` compiling and testing unchanged against the reply.

## 7. Specs, docs and examples move with the change

- [ ] 7.1 Edit `openspec/specs/fleet-orchestrator/spec.md`'s Purpose directly — the command knows the fleet only as the gateway it dispatches to — and verify `openspec validate --all` passes on the main specs.
- [ ] 7.2 Update the docs site: `docs/commands/orchestrator.md` (the item's model, harness.yaml's `concurrency`, `--concurrency`, the gateway as the run's only fleet contact), `docs/fleet-file.md` (the concurrency section removed, node tags as description), `docs/guides/work-items.md`, and the gateway/fleet pages mentioning the limits — verifying each documented command and file shape runs as written.
- [ ] 7.3 Update the examples: `examples/orchestrator/work.yaml` (its item gains a model) and its README, `examples/gateway-docker/gateway/fleet.yaml` (the `concurrency` section removed, its comment reworded), and `examples/gateway-docker/run-tests.sh`'s orchestrator tests (items name the model, the pace comes from `--concurrency`/harness.yaml, the node assertion becomes a model assertion) — verifying `examples/gateway-docker/run-tests.sh` passes end to end.

## 8. Integration

- [ ] 8.1 Run `go test ./... -cover` (total coverage >= 80%), `go vet ./...`, `gofmt -l ./...`, and `examples/fleet-docker/run-tests.sh`, and fix anything they surface.