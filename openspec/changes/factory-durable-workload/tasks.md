# Tasks: durable factory workload

## Configuration

- [x] Add `WorkloadConfig` (`store`, `table`, `namespace`, `logs-bucket`,
  `logs-prefix`, `scratch`) to `factoryconfig.go` with `StoreName()` and
  `LogPrefix()` defaults resolved
- [x] Validate the section at load: unknown store, dynamodb without
  table or namespace, logs without a shared store — each naming the key
  and the fix
- [x] Wire validation into `LoadFactoryConfig`

## Workload seams

- [x] Define `Backlog` (Load/Changed/PutAll/PendingAborts/AskAbort/
  TakeAbort) and `OpenedWorkload` (Backlog/Store/Addr/LogsMirror) in
  `workload.go`
- [x] Implement `fileBacklog` over the items file, reusing the existing
  atomic rewrite and abort-marker primitives
- [x] `OpenWorkload` resolving the backend from the section; absent
  section opens the file workload
- [x] Extend `Store` with ReadLog/ReadStepLog/AppendLog/DeleteLogs/Sync/
  Renew; file store implements them (Sync/Renew no-ops)

## Shared workload: DynamoDB

- [x] `dynamoTable` seam with lease verbs (acquire/renew/release) beside
  the plain row verbs; AWS implementation building the expressions
- [x] `errUnreachable` naming the table, its key shape, and the fix for
  absent/denied faults; other faults stay themselves
- [x] `dynamoBacklog`: rows in `pos` order, whole-view `PutAll`,
  fingerprint `Changed`, abort rows for the asks
- [x] `dynamoStore`: records as whole-document rows, scratch log paths,
  mirror fallback reads and materialising appends, lease heartbeat
  `Renew` with loss naming the holder, best-effort release on `Close`
- [x] Lease acquisition at open refusing a held backlog by holder name;
  lapsed and self-held leases acquirable
- [x] Scratch defaulting to a namespace-sanitised directory under the
  temporary root

## Shared workload: S3 log mirror

- [x] `logObjectStore` seam (fetch/put/deletePrefix) with `newLogObjects`
  resolving the real one behind a startup verify
- [x] `s3LogStore`: key-per-log under the prefix, size@mtime-synced
  pushes, mirror fallback reads, prefix deletes on removal

## Run and loop

- [x] `WorkList` speaks `Backlog` + `Store`: re-reads via `Changed`,
  writes via `PutAll`, aborts via the ask seam, logs via the store
- [x] Persist the launch's session id into the record before the next
  thing that can fail; clear it at step end and backlog return
- [x] `store.Renew()` each pass; a lost lease ends the run naming the
  new holder
- [x] `saveLocked` mirrors the logs it touched
- [x] Recovery through the store: notes ride `AppendLog`; an interrupted
  plain item's reason names its session (`interruptedWhyFor`)
- [x] `views`/workfile carry the record's session

## Command

- [x] `factory run` opens the workload last, after every local check and
  the workspace probe; workflow validation against the loaded backlog
- [x] Banner names the workload address and the log mirror
- [x] Items entered through the backlog, not a pre-read file

## Tests

- [x] Update the test fakes for the extended `Store` and `Backlog`
- [x] Lease tests: refuse by name, lapse takable, renew loss ends with
  the holder named
- [x] Backlog round-trip, order, add/remove via whole-view rewrite,
  abort ask/take
- [x] Records recovery parity on open: interrupted plain names session,
  workflow resumes at step
- [x] Mirror tests: sync pushes, new host reads, append materialises,
  removal empties both halves; no-bucket workload reads scratch alone
- [x] Section validation and file-backlog change tests
- [x] Full suite green with coverage held at or above 80%

## Docs

- [x] Factory configuration reference: the `workload:` section, keys,
  defaults, and the operator's standing-up duties (table shape, bucket,
  grants)
- [x] `docs/maintainer/internals.md`: the workload seams, the lease's
  heartbeat, and the materialise-before-append rule
- [x] `AGENTS.md`: layout line for `internal/factory` naming the
  workload stores

## End to end (second increment: the wire's rehearsal)

- [x] `examples/factory-durable/`: ministack stands DynamoDB and S3, a
  stub gateway and stub agents; seven scenes — absent-table refusal,
  backlog through rows, stranger refused by name, crash, lapse, take;
  cold-host recovery and its appended note, a new attempt's write, the
  lease given back
- [x] `provision` helper: the operator's stand-up and read verbs, and
  the rows and objects an earlier host leaves
- [x] CI `durable-integration` job — the same script, run by hand or by
  CI, never a path that drifts
- [x] Fix what the wire exposed: unused expression parts in the lease
  writes (a 400 at the first heartbeat), renewals bounded to their term,
  and the `httptest` gate that sees both
