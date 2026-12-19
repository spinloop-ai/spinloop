# Durable factory workload

## Why

The factory keeps everything it knows about its backlog in files beside the
items file, and its single-writer contract in a pid lock on that directory.
Both assume the process and the files live together: a factory that dies
mid-run can be restarted, but only on the same machine, and a second
factory is refused because the lock says so — not because anyone decided
which one owns the work. Issue #303 (Lambda hosting of the orchestrator)
needs the stronger thing: the run's knowledge standing somewhere other than
the process, so the process can end at any point and the next one —
possibly on another machine entirely — picks the work up with the same
eyes. Hosting the loop on Lambda is Phase 2; nothing there works without
this, because an invocation is a process that dies by design.

## What Changes

- A `workload:` section in `factory.yaml` says where a run's work stands,
  on independent axes: `store: file | dynamodb` for the backlog, the
  records, the abort asks and the lease; `logs-bucket`/`logs-prefix` to
  keep the logs durably mirrored; `scratch` for the local paths launchers
  write; `namespace` as the machine-portable name of the work. Absent —
  as every existing `factory.yaml` has it — the behaviour is byte-for-byte
  what it is today: the files beside the items file and the pid lock.
- With `store: dynamodb`, the backlog, the per-item records, the abort
  asks and the single-writer lease stand in one namespace of one
  DynamoDB table the operator owns; the factory creates nothing and an
  unreachable table is a startup refusal naming its shape and the fix.
  The lease replaces the pid lock for shared workloads: a conditional
  heartbeat every pass, a second opener refused naming its holder, a lost
  heartbeat ending the run naming the new holder, and a lapsed lease
  acquirable without waiting.
- The kept logs stay files for the launchers — in `scratch` — but every
  state save mirrors what changed to `s3://logs-bucket/logs-prefix/`,
  reads fall back to the mirror where the scratch has never held the log,
  and appends materialise from it first, so a workload opened on a new
  host still answers any item's output and never writes over words it
  never saw.
- A launched agent's session id goes into the durable record with the
  launch, not only into the log; the recovery of an interrupted plain
  item names the session its agent may still be working. There is no
  agent re-adoption: the resume contract is that nothing is lost, the
  truth is restored, and the work resumes at its durable boundaries —
  the workflow steps.
- The `spinloop work` commands are API clients and are untouched; the
  banner prints where the work stands.

## Capabilities

### New Capabilities

- `factory-workload-stores`: where a factory run's work stands — the
  backlog, the records, the abort asks, the lease and the logs — as
  files beside the items file (the default, unchanged) or as one
  namespace of a DynamoDB table with an S3 log mirror.

### Modified Capabilities

- `fleet-factory`: the command's startup, the backlog's grammar, where
  the output is kept and its session, the state and its recovery, the
  abort ask, and the state-change notes all speak of the workload rather
  than the items file wherever the file had stood in for "where the work
  is".

## Impact

- `internal/factory`: new `workload.go` (the `Backlog`/workload seams and
  the file implementations) and `workload_dynamodb.go` /
  `workload_logs_s3.go` (the table and mirror behind a fakeable client
  seam); `factoryconfig.go` gains the section; `state.go`, `worklist.go`,
  `workfile.go` and `run.go` speak through the seams.
- `cmd/spinloop/factory.go`: startup opens the workload where the section
  says, last among the startup questions; the banner names it.
- Dependencies: `aws-sdk-go-v2/service/dynamodb` (the S3 client is
  already in).
- Operations: the table (keys `ns`/`k`, both strings) and the bucket are
  the operator's to stand up; grant the run's identity read-write on
  both. Not in scope here, and deferred deliberately to the follow-up
  change: the Lambda hosting itself (`factory deploy/destroy/show`, the
  CDK stack, the Function URL).
