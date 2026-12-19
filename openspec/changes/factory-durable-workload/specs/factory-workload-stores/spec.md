# Spec Delta

## Purpose

The workload is where a factory run's durable work stands: the backlog,
the per-item records, the abort asks, the single-writer lease and the
kept logs. Today they are files beside the items file and a pid lock,
which ties the run to one machine and makes the process the place the
work lives — so it can neither die safely nor be hosted somewhere
ephemeral. This capability puts that state behind one seam with two
places to stand: the same files, byte-identical, or one namespace of a
DynamoDB table with the logs mirrored to S3 — so any process, on any
machine that can reach the table, can pick the work up with the same
eyes.

## ADDED Requirements

### Requirement: The workload names where the run's work stands

A factory run's durable state — backlog, records, abort asks,
single-writer lease and kept logs — SHALL live behind one workload seam
resolved from the `workload:` section of `factory.yaml`. The section's
absence SHALL select the file workload — the items file, the state file
and log directory beside it, and the pid lock — exactly as today, so an
existing `factory.yaml` behaves byte-identically. The process is never
the place the work lives.

#### Scenario: No section, no change

- **WHEN** a run starts with a `factory.yaml` carrying no `workload:`
  section
- **THEN** the backlog is the items file, the record is the state file
  beside it, the logs are the log directory beside it, the lock is the
  pid lock, and the files written are byte-identical to the ones written
  before the seam existed

#### Scenario: The run works the same list either way

- **WHEN** the same backlog and limits stand under a file workload and
  under a shared workload
- **THEN** admission, launch, steps, ends, notes and the work list API
  behave the same: the workload is a place, not a policy

### Requirement: The section's axes are independent and validated at startup

The section SHALL read: `store` — `file` (default) or `dynamodb`;
`table` and `namespace`, both required with `dynamodb`; `logs-bucket`
and `logs-prefix` — the durable log mirror, attaching only to a shared
workload; and `scratch`, the local log directory, defaulting under the
system's temporary root. An unknown store, a missing table or namespace,
or a mirror named with `store: file` SHALL each fail startup naming the
key and the fix.

#### Scenario: Dynamo without a namespace is refused

- **WHEN** `factory.yaml` names `store: dynamodb` and a table but no
  namespace
- **THEN** the command fails naming `workload.namespace` and works no
  item

#### Scenario: A mirror needs a shared backlog

- **WHEN** the section names `logs-bucket` while the store is `file`
- **THEN** the command fails, naming the bucket key and explaining that
  the mirror attaches to `store: dynamodb`

### Requirement: The namespace names the work, not the machine

A shared workload's `namespace` SHALL be the work's identity: every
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

The table — keys `ns` and `k`, both strings — and the logs bucket SHALL
be the operator's to stand up and to grant. A startup whose table does
not answer or cannot be read and written, or whose bucket refuses the
probe, SHALL fail naming the thing and the fix. The factory SHALL create
nothing.

#### Scenario: An absent table says what to stand up

- **WHEN** the named table does not exist
- **THEN** the command fails naming the table and the key shape
  (`ns`/`k`, both strings), and no table is created

#### Scenario: Other faults stay themselves

- **WHEN** a table call fails for a reason other than the table being
  absent or refusing the identity
- **THEN** the failure carries that reason, and the run does not claim
  the table is missing

### Requirement: The backlog's rows carry the items file's grammar

Under a shared workload the backlog SHALL be one row per item, carrying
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

A shared workload's single writer SHALL be a lease, not a pid:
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

Under a shared workload each item's record SHALL stand whole in one
row — the state file's document, session id included — and opening SHALL
perform the recovery a restart owes: an interrupted plain item failed
and not re-run, naming the interruption and any session its agent may
still be working; a workflow item resumed at its interrupted step. It
SHALL be the one function the file workload runs, recovering the same
way wherever work stands.

#### Scenario: An interrupted plain item recovers with its session

- **WHEN** a workload is opened over a record left running under a
  session
- **THEN** the record is failed, naming the interruption and the session,
  and the item is not re-run

#### Scenario: An interrupted step runs again

- **WHEN** a workload is opened over a workflow record left mid-step
- **THEN** the step is pending again, the completed steps stand done, and
  the next admission runs the interrupted step — the completed ones are
  not run twice

### Requirement: Logs stay files to the launcher and mirror durably

Launchers SHALL keep writing the paths the workload hands them, under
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

- **WHEN** a workload opens on a host whose scratch has never held an
  item's log and its output is requested
- **THEN** the output comes from the mirror, and an append afterwards —
  a recovery note — stands after the agent's words it never held
  locally, never in place of them; a fresh attempt's launch then writes
  its output over, the retry contract unchanged

#### Scenario: Removal empties both halves

- **WHEN** an item of a mirrored workload is removed
- **THEN** its scratch logs and its mirror objects are all gone

### Requirement: The run names where it works

The startup line the factory prints SHALL name the workload it works —
the items file's path, or the table and namespace — and the log mirror
where there is one. The work list API, its token and the `spinloop work`
commands SHALL be unchanged: where the work stands is the run's own
affair.

#### Scenario: The banner says where

- **WHEN** a shared run starts
- **THEN** its first lines name the `dynamodb` backlog it works, the
  gateway, and the `s3://` mirror the logs keep
