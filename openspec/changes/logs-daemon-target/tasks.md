# Tasks

## 1. Shared direct-daemon configuration

- [x] 1.1 Reuse the model commands' daemon URL and explicit token validation for `logs`, `status`, and `metrics`, preserving model behaviour and verifying the existing model authentication/URL tests pass
- [x] 1.2 Register `--daemon`, `--api-token-file`, and `--token-env` on all three commands, reject explicit positional/`--node`/`--fleet` conflicts before transport, and verify CLI tests for direct-mode selection, conflicts, ambient environment behaviour, and credential validation

## 2. Direct node through the existing observation pipelines

- [x] 2.1 Add an exported fleet constructor for a daemon node addressed by a validated logical URL, optional Unix socket, and token with the stable `daemon` label, and verify fleet unit tests for construction and authentication
- [x] 2.2 Introduce the shared fan-out seam and route direct logs, status, and metrics through their existing instance-aware calls and renderers, verifying CLI tests for sole-instance reads, explicit `--instance-id`, multi-instance ambiguity, cloud-only flag handling, limits, and existing text/table/JSON output contracts
- [x] 2.3 Verify direct log follow mode resumes from the daemon's returned offsets without duplicate lines and exits cleanly on interrupt, using the existing follow test seams
- [x] 2.4 Verify direct metrics watch refreshes correctly and `--cost` does not request or produce cloud pricing for a daemon, using the existing metrics test seams
- [x] 2.5 Verify direct logs, status, and metrics accept both `unix:` endpoint forms and legacy `--daemon-socket`, propagate the socket through `fleet.Client` without TCP fallback, and pass the platform-gated UDS integration tests

## 3. Documentation and verification

- [x] 3.1 Update `docs/commands/logs.md`, `docs/commands/status.md`, `docs/commands/metrics.md`, and the relevant environment-variable documentation with direct daemon HTTP(S)/UDS usage, legacy socket flag, and credential rules, and verify the documented commands and output-contract notes match the implemented flags
- [x] 3.2 Run `gofmt`, `go test ./...`, `go vet ./...`, and the coverage suite, verifying formatting, all tests, vet, and total coverage of at least 80%

## Workflow follow-up

- Archive the `logs-daemon-target` OpenSpec change after implementation and review, syncing its delta spec into `openspec/specs/fleet-client/spec.md`.
- Create the requested draft pull request after local verification and check its CI status.
