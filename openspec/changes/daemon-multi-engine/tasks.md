# Tasks

## 1. Daemon instance manager and API

- [x] 1.1 Add instance ownership, IDs, per-instance state, validation-before-allocation, explicit start/stop, and instance routes; verify daemon API unit tests pass
- [x] 1.2 Register the foreground serve engine as one instance and enforce its start/stop exception; verify serve API tests pass
- [x] 1.3 Update `docs/openapi.yaml`, `docs/http-api.md`, and `internal/daemon/openapi_test.go`; verify route/schema drift tests pass

## 2. Fleet and gateway consumers

- [x] 2.1 Add explicit instance selection and ambiguity handling to the fleet client, node results, routing, wakes, and CLI consumers; verify fleet and CLI tests pass
- [x] 2.2 Make gateway model matching and proxy selection instance-aware with deterministic tie-break and no post-proxy retry; verify gateway tests pass
- [x] 2.3 Coalesce equivalent wakes by node, model, and config and preserve node-level no-displacement; verify concurrent-wake tests pass

## 3. Remote and cloud consumers

- [x] 3.1 Update cloud-node and Lambda gateway consumers for the instance API while keeping EC2 and engine IDs distinct; verify remote/fleet tests pass
- [x] 3.2 Send explicit daemon `all:true` before graceful EC2 shutdown and update cloud tests; verify cloud lifecycle tests pass

## 4. Verification and delivery

- [x] 4.1 Run gofmt, relevant Go tests, `go vet ./...`, coverage, and OpenSpec validation; resolve regressions
- [x] 4.2 Run the broader Go suite where feasible and inspect the final diff for unrelated changes or cloud identifiers
- [ ] 4.3 Create the conventional-commit draft PR with before/after API evidence and check CI

## Workflow follow-up

- Archive `daemon-multi-engine` after review and before merging; do not merge with the change un-archived.
