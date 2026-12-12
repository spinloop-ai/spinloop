# Tasks

## 1. The store

- [ ] 1.1 Create `internal/workspace`: a `Store` interface — `MirrorIn(ctx, item, scratch)` and `SyncBack(ctx, item, scratch)`, each returning bytes moved — plus path/lock helpers. Exactness is contractual: mirror-in wipes the scratch first; sync-back replaces (deletions propagate). Verify: shared contract suite run against every implementation.
- [ ] 1.2 `LocalStore`: `workspace-store` subdirectory of the item dir, host `cp`-round-trip. Verify: contract suite; interrupted-mid-copy leaves the store whole.
- [ ] 1.3 `S3Store`: `<prefix>/items/<item-id>.tar.gz` via the S3 API (factory-side), streamed tar both ways with the excludes set, plus `PresignGet/PresignPut` (five-minute TTL) for session-side transfers. Verify: contract suite against an in-memory S3 double; presign shape and TTL; URL-masking helper erases signature and URL from text.

## 2. Config

- [ ] 2.1 Parse the `workspace` section in `internal/factory/factoryconfig.go`: `store: local|s3` (default `local`), `s3` requires `bucket`, optional `prefix` (default `workspaces`) and `excludes` (defaults per the docs). Verify: table tests — absent, local default, s3 full/minimal, missing-bucket and bad-store refusals.
- [ ] 2.2 Startup validation: `dispatch: agentcore` with a local (defaulted) store fails the command before any item, naming `workspace.store` and the fix. Verify: command tests for both the explicit-local and the defaulted-local clash.

## 3. The attempt bracket

- [ ] 3.1 In the worklist's launch path, bracket every attempt: for brand-new items (never admitted) relocate any pre-existing `workspace`/`workspace-store` content to `<dir>/relocated-<stamp>/` and note it; then mirror-in before `Launch`, sync-back only after a clean end. Failed/stopped attempts sync nothing. Verify: `-race` tests — clean start relocates, retry wipes silently and mirrors the store, success propagates a delete, push failure fails the step naming the sync, pull failure fails the step before launch.
- [ ] 3.2 Log notices per attempt: mirror (size), sync-back (size), or nothing-synced reason, via the existing note writer; URLs masked wherever they could echo. Verify: log-content assertions.

## 4. Backends

- [ ] 4.1 bare: the launch already runs in `<dir>/workspace` — confirm it is now the scratch (bracket lives in the worklist path, process unchanged); startup scripts still run there after mirror-in. Verify: command-level tests that scripts see the mirror, not the store.
- [ ] 4.2 docker: host-side bracket; the container mounts the scratch exactly as today. Verify: the mount assertion survives, a container-written file reaches the store only after a clean end, and no store path is mounted.
- [ ] 4.3 agentcore: session-exec seam (`InvokeAgentRuntimeCommand` → stdout/exit, double-recorded); in `runItem` bracket the invoke — presigned pull exec → invoke with the step's prompt naming `/workspace/<item>` → clean turn end → presigned push exec. Aborted/failed turns push nothing. Verify: recorded command sequences for success, failure, abort; prompt names the path; a resumed-invoke failure re-pulls.

## 5. Deploy

- [ ] 5.1 `internal/runtime`: append the workspace contract to the system prompt where factory.yaml's store is `s3`; untouched otherwise. Verify: golden prompt tests both branches.

## 6. Docs

- [ ] 6.1 `docs/commands/factory.md`: the `workspace` section and the two axes; migration notes — items start clean, old pre-seeded dirs relocate, clone in instructions; agentcore requires `store: s3`; the failure matrix. Verify: links build.
- [ ] 6.2 `docs/guides/work-items.md`: items are self-contained jobs; how an item that needs a repo gets one. Verify: reviewed.
- [ ] 6.3 `docs/guides/workflows.md`: the handoff is contractual everywhere; per-backend mechanics (host copy, container mount, bucket). Verify: reviewed against the specs' scenarios.
- [ ] 6.4 `docs/commands/runtime.md`: the prompt contract and the redeploy note. Verify: reviewed.

## 7. Gates

- [ ] 7.1 `gofmt -l .`, `go vet ./...`, `go test -race ./... -cover` (total ≥80%), `openspec validate --all --strict`.
