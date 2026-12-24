# Tasks

## 1. Supervisor and daemon stop paths

- [x] 1.1 Add the locked explicit-stop path that changes `crashed` to `stopped` and records the previous state without signalling a process; verify supervisor tests show ordinary `Stop()` leaves a foreground crash unchanged while the explicit path preserves the log and `Wait` error
- [x] 1.2 Route `Daemon.StopInstance` and `Daemon.StopAll` through the explicit path, add a separate shutdown stop-all path, and update signal cleanup; verify daemon lifecycle tests show explicit stops acknowledge crashes while shutdown cleanup does not

## 2. API regression coverage and documentation

- [x] 2.1 Add API tests for single-instance stop and stop-all of a crashed engine, including response state, subsequent status/list state, retained logs, and a later explicit start; verify `go test ./internal/daemon` passes
- [x] 2.2 Update `docs/http-api.md` and the stop prose in `docs/openapi.yaml` with the crashed-instance behavior; verify the OpenAPI contract test passes

## 3. Verification and release

- [x] 3.1 Run formatting, the full Go suite, vet, coverage, and strict OpenSpec validation; verify all commands pass and total coverage remains at least 80%
- [ ] 3.2 Cut the patch release from `main` with `since project release`, push the branch and tag, and verify the tag, release workflow, and Homebrew update

## Workflow follow-up

- Archive `stop-crashed-instance` after implementation and review, syncing the new requirement into `openspec/specs/daemon-api/spec.md`.
