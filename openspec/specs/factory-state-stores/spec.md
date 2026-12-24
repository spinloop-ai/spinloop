# factory-state-stores Specification

## Purpose

The state is where a factory run's durable work stands: the backlog,
the per-item records, the abort asks, the single-writer lease and the
kept logs. Today they are files beside the items file and a pid lock,
which ties the run to one machine and makes the process the place the
work lives — so it can neither die safely nor be hosted somewhere
ephemeral. This capability puts that state behind one seam with two
places to stand: the same files, byte-identical, or one namespace of a
DynamoDB table with the logs mirrored to S3 — so any process, on any
machine that can reach the table, can pick the work up with the same
eyes.

## Requirements

### Requirement: The state names where the run's work stands

A factory run's durable state — backlog, records, abort asks,
single-writer lease and kept logs — SHALL live behind one state seam
resolved from the `state:` section of `factory.yaml`. The section's
absence SHALL select the file state — the items file, the state file
and log directory beside it, and the pid lock — exactly as today, so an
existing `factory.yaml` behaves byte-identically. The process is never
the place the work lives.

#### Scenario: No section, no change

- **WHEN** a run starts with a `factory.yaml` carrying no `state:`
  section
- **THEN** the backlog is the items file, the record is the state file
  beside it, the logs are the log directory beside it, the lock is the
  pid lock, and the files written are byte-identical to the ones written
  before the seam existed

#### Scenario: The run works the same list either way

- **WHEN** the same backlog and limits stand under a file state and
  under a shared state
- **THEN** admission, launch, steps, ends, notes and the work list API
  behave the same: the state is a place, not a policy

### Requirement: The section's axes are independent and validated at startup

The section SHALL read: `store` — `file` (default) or `dynamodb`;
`table` and `namespace`, both required with `dynamodb`; `logs-bucket`
and `logs-prefix` — the durable log mirror, attaching only to a shared
state; and `scratch`, the local log directory, defaulting under the
system's temporary root. An unknown store, a missing table or namespace,
or a mirror named with `store: file` SHALL each fail startup naming the
key and the fix.

#### Scenario: Dynamo without a namespace is refused

- **WHEN** `factory.yaml` names `store: dynamodb` and a table but no
  namespace
- **THEN** the command fails naming `state.namespace` and works no
  item

#### Scenario: A mirror needs a shared backlog

- **WHEN** the section names `logs-bucket` while the store is `file`
- **THEN** the command fails, naming the bucket key and explaining that
  the mirror attaches to `store: dynamodb`

### Requirement: The namespace names the work, not the machine

A shared state's `namespace` SHALL be the work's identity: every
backlog, record, abort ask and lease row SHALL stand under it, so two
runs naming it work one backlog wherever their files sit. The items-file
path SHALL be machine-local, its absence from a new host costing
nothing.

#### Scenario: A second machine opens the same backlog

- **WHEN** a run on one machine works a namespace, dies, and a run on
  another machine names the same table and namespace
- **THEN** the second run sees the backlog, the records and the kept
  logs the first left, and works the items still owed

#### Scenario: Different namespaces never meet

- **WHEN** two runs work two namespaces of one table at once
- **THEN** neither sees, writes or leases a row of the other

### Requirement: The factory creates no table and no bucket

The factory run SHALL create no table and no bucket. The table — keys `ns` and `k`, both strings — and the logs bucket SHALL be the operator's to stand up and to grant, except that `spinloop factory deploy` SHALL provision missing hosted-state resources as part of its plan. A startup whose table does not answer or cannot be read and written, or whose bucket refuses the probe, SHALL fail naming the thing and the fix. The run SHALL create nothing.

#### Scenario: An absent table says what to stand up

- **WHEN** the named table does not exist
- **THEN** the command fails naming the table and the key shape
  (`ns`/`k`, both strings), and no table is created

#### Scenario: Other faults stay themselves

- **WHEN** a table call fails for a reason other than the table being
  absent or refusing the identity
- **THEN** the failure carries that reason, and the run does not claim
  the table is missing

#### Scenario: Deploy provisions missing hosted-state resources

- **WHEN** `spinloop factory deploy` names a hosted namespace whose table
  and log bucket are absent
- **THEN** the deploy plan includes them and the deployment creates them
  with the required shape, while every factory run still creates nothing

#### Scenario: Deploy does not replace an incompatible table

- **WHEN** the named table exists with a different key shape
- **THEN** deployment fails naming the table and the required shape and
  leaves the existing table untouched

### Requirement: The backlog's rows carry the items file's grammar

Under a shared state the backlog SHALL be one row per item, carrying
everything the items grammar declares — instructions or workflow,
directory, model, tags and priority. Load SHALL return items in the
backlog's order, a rewrite SHALL replace the backlog whole, and the
grammar's validation — unique ids and all — SHALL govern the rows as it
does the file. A change check SHALL say whether the backlog moved since
it was last read, so a pass rereads only on real change.

#### Scenario: A rewritten backlog is seen in order

- **WHEN** an item is added to a shared backlog and the run's next pass
  checks for change
- **THEN** the pass sees the change, reloads, and admits the item in the
  backlog's order among its priority's equals

#### Scenario: A removed item drops out

- **WHEN** an item is removed from a shared backlog
- **THEN** it stands in no row the next load returns, and its record
  keeps its finished end the way a dropped file item's does

### Requirement: The lease is the single writer's heartbeat

A shared state's single writer SHALL be a lease, not a pid:
conditionally acquired at open and heartbeated every pass of the run's
loop, for thirty seconds at a time. The term SHALL bound its holder: a
renewal outside it is refused, and a heartbeat finding the lease taken,
gone, or its own term spent SHALL end its run naming the new holder. A
clean end SHALL release it; a lapsed lease SHALL be takable without
waiting.

#### Scenario: The second factory is refused by name

- **WHEN** a second run opens the same namespace while the first holds
  the lease
- **THEN** the second fails naming the backlog and the first's holder —
  host, pid and a random tail — and works nothing

#### Scenario: A lost heartbeat ends its run

- **WHEN** a running factory's heartbeat finds the lease held by another
- **THEN** that run stops admitting work and ends, naming the new holder,
  while the new holder works the backlog

#### Scenario: A late heartbeat never works past its term

- **WHEN** a factory's heartbeat reaches the table only after its own
  lease term has lapsed
- **THEN** the renewal is refused, the run ends naming the lapse, and
  the holder works nothing further — a late one can never race the next

#### Scenario: A lapsed lease is takable

- **WHEN** a factory dies and its lease lapses
- **THEN** the next opener takes the lease on its open call and starts,
  without waiting for anything else to notice

### Requirement: Records stand complete, and recovery is the recovery

Under a shared state each item's record SHALL stand whole in one
row — the state file's document, session id included — and opening SHALL
perform the recovery a restart owes: an interrupted plain item failed
and not re-run, naming the interruption and any session its agent may
still be working; a workflow item resumed at its interrupted step. It
SHALL be the one function the file state runs, recovering the same
way wherever work stands.

#### Scenario: An interrupted plain item recovers with its session

- **WHEN** a state is opened over a record left running under a
  session
- **THEN** the record is failed, naming the interruption and the session,
  and the item is not re-run

#### Scenario: An interrupted step runs again

- **WHEN** a state is opened over a workflow record left mid-step
- **THEN** the step is pending again, the completed steps stand done, and
  the next admission runs the interrupted step — the completed ones are
  not run twice

### Requirement: Logs stay files to the launcher and mirror durably

Launchers SHALL keep writing the paths the state hands them, under
its `scratch`. Every state save SHALL mirror to
`s3://<logs-bucket>/<logs-prefix>/` the logs whose size or mtime moved;
a read SHALL fall back to the mirror where the scratch never held the
log; an append SHALL materialise from the mirror first, continuing the
durable copy rather than overwriting unseen words; removal SHALL empty
both halves. Without a bucket, scratch is all there is.

#### Scenario: A note lands on the durable copy

- **WHEN** a shared run notes a state change and saves the state
- **THEN** the mirrored object carries the agent's own output and the
  note, in the order they were written

#### Scenario: A new host reads an old host's log

- **WHEN** a state opens on a host whose scratch has never held an
  item's log and its output is requested
- **THEN** the output comes from the mirror, and an append afterwards —
  a recovery note — stands after the agent's words it never held
  locally, never in place of them; a fresh attempt's launch then writes
  its output over, the retry contract unchanged

#### Scenario: Removal empties both halves

- **WHEN** an item of a mirrored state is removed
- **THEN** its scratch logs and its mirror objects are all gone

### Requirement: The run names where it works

The startup line the factory prints SHALL name the state it works —
the items file's path, or the table and namespace — and the log mirror
where there is one. The work list API, its token and the `spinloop work`
commands SHALL be unchanged: where the work stands is the run's own
affair.

#### Scenario: The banner says where

- **WHEN** a shared run starts
- **THEN** its first lines name the `dynamodb` backlog it works, the
  gateway, and the `s3://` mirror the logs keep

### Requirement: The hosted outbox is durable dispatch intent

Hosted factory mutations SHALL write an outbox row in the same DynamoDB table
and namespace as the item or state change, in one transaction. The row SHALL
use string `ns` and `k` keys, with `k` beginning `outbox#`, and SHALL carry the
item id, attempt id, operation, dispatch state and timestamps. The item's state
row SHALL carry the active attempt identity for fencing. The transaction SHALL
complete before the API returns `202 Accepted`.

#### Scenario: An accepted mutation commits its dispatch intent

- **WHEN** the hosted API accepts an add, remove, retry, abort or priority change
- **THEN** the item or state change and its outbox row or removal fence commit
  together and the caller receives `202 Accepted`

#### Scenario: A late dispatch cannot start after removal

- **WHEN** a dispatch event for a removed item is delivered after the removal
  transaction
- **THEN** the durable removal fence prevents a harness from starting

### Requirement: The outbox stream is a fast path

DynamoDB Streams SHALL carry item and attempt ids to the dispatch pipe, but
SHALL NOT be the sole recovery record. Duplicate delivery SHALL be safe through
idempotent execution and per-item fencing or leases.

#### Scenario: A stream event is not the only recovery record

- **WHEN** a dispatch event is missing or arrives after stream retention
- **THEN** the outbox row remains available for the separate reconciler
  follow-up, and duplicate dispatch does not duplicate execution
### Requirement: Asynchronous attempts have durable identities

Before admission, an asynchronous dispatch SHALL record its item/step, attempt
ID, session, invocation state, claim/lease, dispatch state and timestamps in
shared state. The record SHALL support recovery after either process ends. An
active attempt SHALL fence later admission even if item state is missing or
names another attempt. Repeating the same session and work SHALL return the
existing active attempt for a watch; different work with that session SHALL be
refused.

#### Scenario: Admission is durable before acknowledgement
- **WHEN** the custom runtime accepts an item
- **THEN** the attempt identity and dispatch intent are committed before the factory acknowledges admission

#### Scenario: A cold start can read the attempt
- **WHEN** a factory restarts while an asynchronous attempt is active
- **THEN** it reads the durable attempt identity and recovers according to that record

#### Scenario: A missing item state cannot hide an active claim
- **WHEN** an active attempt row exists but its item state row is missing or names a newer attempt
- **THEN** admission refuses a second invocation and recovery surfaces the inconsistency

#### Scenario: An admission retry reattaches to its attempt
- **WHEN** the same session and work are admitted again while the attempt is active
- **THEN** the existing attempt and claim are returned for watching without another invocation

### Requirement: Asynchronous completion is conditional and fenced

The runtime SHALL submit completion to the factory API. The API SHALL update
the item or step only when its attempt ID and claim still match the active
record. Completion SHALL carry the result and durable log location. A completion
after removal, abort or replacement of the attempt SHALL be refused without
changing the authoritative state.

#### Scenario: A valid completion is committed
- **WHEN** the runtime completes the active attempt
- **THEN** the item or step records its result and log location and the next workflow step can be admitted

#### Scenario: A stale completion is refused
- **WHEN** completion arrives after removal, abort or a newer attempt
- **THEN** the stale completion changes no state and cannot revive the item

### Requirement: Final attempt logs have an exact durable location

The runtime SHALL write a relative log key beneath the configured prefix and an
exact S3 location in its final transcript. The transcript SHALL carry the exact
attempt ID and claim; mismatches SHALL be refused. Successful status aliases
SHALL require `workspaceCommitted: true`. Reads SHALL prefer the exact location
over a stale relative key. Recovery SHALL submit that result/location without
invoking the agent again.

#### Scenario: The final object is read exactly
- **WHEN** an attempt record carries both an original log key and a final S3 location
- **THEN** the final object is returned and the original object is not substituted

### Requirement: A successful recovery transcript follows the workspace commit

The runtime SHALL write a staged transcript before uploading the workspace and
SHALL write the final successful transcript only after that upload succeeds. A
staged transcript, or a successful transcript without `workspaceCommitted: true`,
SHALL NOT be treated as a completed workspace/result by recovery. Failed attempt
transcripts remain recoverable as failures.

#### Scenario: A staged transcript is not final evidence
- **WHEN** recovery reads a transcript written before the workspace upload
- **THEN** it does not complete the attempt as a successful result

#### Scenario: A post-commit transcript is final evidence
- **WHEN** recovery reads the successful transcript written after the workspace upload
- **THEN** it can submit the recorded result and exact log location

### Requirement: Asynchronous recovery avoids duplicate execution

Recovery SHALL resume an interrupted attempt, recover a final transcript, or
mark an expired or never-invoked claim failed according to the durable record,
and SHALL NOT start a second agent while the original attempt or its claim
remains active. Expiry failure SHALL be conditional on the observed claim expiry
and attempt revision so a concurrent heartbeat makes recovery retry. Retry and
stale-dispatch handling SHALL preserve the same attempt fencing as foreground
dispatch.

#### Scenario: An interrupted attempt is recovered once
- **WHEN** an asynchronous attempt is interrupted before completion
- **THEN** recovery resumes or fails that attempt without starting a duplicate agent

#### Scenario: A stale dispatch cannot start work twice
- **WHEN** a delayed dispatch event arrives for an attempt already running or completed
- **THEN** the active claim prevents a second agent from starting

#### Scenario: An expired claim is reconciled before failure
- **WHEN** an accepted attempt's lease expires and its final transcript exists
- **THEN** recovery completes that transcript before considering a stale-claim failure

#### Scenario: A heartbeat wins the expiry race
- **WHEN** recovery has observed an expired claim but a heartbeat renews it before the failure transaction
- **THEN** the stale failure is refused and recovery retries with the renewed record
