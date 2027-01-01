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

Under a shared state the backlog SHALL be one row per item carrying the
items grammar — `prompt` or workflow, directory, model, tags and priority.
Load SHALL preserve backlog order, rewrites SHALL replace it whole, and the
grammar's validation SHALL govern rows as it does files. Change checks SHALL
report real changes so passes reread only then. The old item-level
`instructions` field SHALL NOT alias `prompt`.

#### Scenario: A rewritten backlog is seen in order

- **WHEN** an item is added to a shared backlog and the run's next pass
  checks for change
- **THEN** the pass sees the change, reloads, and admits the item in the
  backlog's order among its priority's equals

#### Scenario: A removed item drops out

- **WHEN** an item is removed from a shared backlog
- **THEN** it stands in no row the next load returns, and its record
  keeps its finished end the way a dropped file item's does

#### Scenario: The old item field is not persisted

- **WHEN** a shared row carries `instructions` instead of `prompt`
- **THEN** loading fails naming the item and the old field rather than
  silently changing the item's input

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

Before admission, asynchronous dispatch SHALL record item/step, attempt ID,
session, invocation and execution states, claim/lease and dispatch state in shared
state. An active attempt SHALL fence admission even when item state is missing or
stale. Repeating the same session and work SHALL return the existing attempt;
invoking, accepted or running attempts SHALL be watched, and claimed attempts SHALL
use the single-winner invocation transition. Different work with that session SHALL
be refused.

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
- **THEN** the existing attempt and claim are returned; invoking, accepted or running attempts are watched without another invocation

#### Scenario: A claimed recovery resumes with the persisted session
- **WHEN** recovery finds a claimed attempt that has not reached invocation
- **THEN** the same session wins the atomic invocation transition once rather than minting a new attempt or invoking twice

### Requirement: Asynchronous completion is conditional

The runtime SHALL submit completion to the factory API. For a new transition,
the API SHALL update the item or step only when its attempt ID and claim still
match the active record. A new completion transition after removal, abort or
replacement of the attempt SHALL be refused without changing the authoritative
state or current snapshot pointer.

#### Scenario: A valid completion is committed
- **WHEN** the runtime completes the active attempt
- **THEN** the item or step records its result and durable evidence and the next workflow step can be admitted

#### Scenario: A stale completion is refused
- **WHEN** a new completion arrives after removal, abort or a newer attempt
- **THEN** the stale completion changes no state and cannot revive the item

### Requirement: Custom-runtime completion evidence distinguishes outcomes

A successful custom-runtime completion SHALL carry the result, exact durable log
location and immutable staged workspace location. A failed completion MAY omit
workspace or log objects when the corresponding writes failed and SHALL NOT be
treated as successful recovery evidence.

#### Scenario: A failed completion need not invent evidence
- **WHEN** a failed attempt cannot write its workspace or log object
- **THEN** the completion may record the failure without those objects and is not successful recovery evidence

### Requirement: Completion retries preserve state fences

An identical retry of an already recorded completion SHALL remain idempotent only
under the factory API's no-later-fence and no-replacement rule.

#### Scenario: A terminal completion retry is idempotent
- **WHEN** the runtime retries the identical completion after the first transition committed, with no later fence or replacement
- **THEN** the API returns the recorded success without applying another transition

#### Scenario: A terminal completion retry cannot bypass a later fence
- **WHEN** an abort, removal or replacement commits after the first completion but before its identical retry
- **THEN** the API refuses the retry and leaves the fence authoritative

### Requirement: Successful custom-runtime logs have exact locations

For a successful custom-runtime attempt, the runtime SHALL write a relative log
key beneath the configured prefix and an exact S3 location in its final
transcript, with the exact attempt ID and claim.

#### Scenario: The final transcript carries identity and location
- **WHEN** a successful custom-runtime attempt ends
- **THEN** its final transcript names the exact attempt, claim and durable S3 log location

### Requirement: Failed transcripts remain recoverable

A failed transcript SHALL remain recoverable as a failure and MAY omit objects
when their writes failed.

#### Scenario: A failed transcript does not invent an object
- **WHEN** a failed attempt cannot write its log object
- **THEN** recovery retains the failure without treating a missing object as success

### Requirement: Log locations are confined

Successful status aliases SHALL require `workspaceCommitted: true`, but that flag
alone SHALL NOT prove pointer promotion. Reads SHALL prefer the exact location,
refuse locations outside the configured bucket or prefix, and SHALL NOT fall back
to arbitrary local files.

#### Scenario: The final object is read exactly
- **WHEN** an attempt record carries both an original log key and a final S3 location
- **THEN** the final object is returned and the original object is not substituted

#### Scenario: A location outside the configured prefix is refused
- **WHEN** recovery reads an exact location outside the configured bucket or prefix
- **THEN** the location is rejected rather than read

### Requirement: Successful log recovery is conditional

Recovery of a successful result SHALL submit that result/location without
invoking the agent again; identity mismatches SHALL be refused.

#### Scenario: Recovery refuses an identity mismatch
- **WHEN** the final transcript names a different attempt or claim
- **THEN** recovery refuses the result instead of invoking another agent

### Requirement: Workspace promotion is durable completion evidence

Successful custom-runtime recovery SHALL require both a post-upload final
transcript naming the exact staged object and the factory's durable conditional
workspace-pointer
commit. The factory SHALL validate the transcript and promote the pointer and
attempt outcome in one transaction; the runtime SHALL NOT perform pointer
promotion. Recovery SHALL submit that location through the same conditional
completion transition and SHALL NOT trust `workspaceCommitted: true` alone.

#### Scenario: A transcript without a pointer commit is not successful evidence
- **WHEN** a final transcript names a staged object but the attempt was aborted before promotion
- **THEN** recovery refuses successful completion and leaves the abort fence authoritative

### Requirement: Runtime completion transcripts follow upload

For a successful custom-runtime attempt, the runtime SHALL write a staged intent
before the first workspace upload. After a known successful upload, it SHALL write
a post-upload staged intent and then the final `succeeded` transcript with the
exact attempt/claim, `logLocation` and `workspaceLocation`.

#### Scenario: A staged transcript is not final evidence
- **WHEN** recovery reads a transcript written before the workspace upload
- **THEN** it does not complete the attempt as a successful result

#### Scenario: A post-upload final transcript is recovery evidence
- **WHEN** recovery reads the successful transcript written after a known successful upload
- **THEN** it can submit the recorded result and exact log location for the factory's conditional pointer promotion

### Requirement: Recovery rejects incomplete success evidence

A staged transcript, or a successful transcript without
`workspaceCommitted: true`, SHALL NOT be treated as a completed workspace/result
by recovery; the flag
alone is not proof of pointer promotion.

#### Scenario: A transcript flag without a pointer commit is not success
- **WHEN** a final transcript names a staged object but the attempt was aborted before promotion
- **THEN** recovery refuses successful completion and leaves the abort fence authoritative

### Requirement: Failed recovery evidence is not success

A failed recovery transcript SHALL remain a failure and MAY omit objects when
their writes failed; it SHALL NOT be promoted as successful evidence.

#### Scenario: A failed transcript does not invent evidence
- **WHEN** a failed attempt cannot write its workspace or log object
- **THEN** recovery retains the failure without treating missing objects as success

### Requirement: Staged intent recovery is fenced

Staged or ambiguous completion evidence SHALL NOT be promoted as successful
recovery.

#### Scenario: An ambiguous workspace upload remains fenced
- **WHEN** the runtime cannot determine whether the workspace upload succeeded
- **THEN** recovery does not retry the upload or convert the outcome into an ordinary failure or success

#### Scenario: An expired non-remote staged intent is fenced
- **WHEN** an expired claim never reached an ambiguous invocation and only a staged transcript exists
- **THEN** recovery conditionally fails that claim without promoting the staged workspace

#### Scenario: An ambiguous staged intent awaits remote-stop recovery
- **WHEN** an expired invocation may still have a live remote session and only a staged transcript exists
- **THEN** recovery does not complete it successfully or fail it before remote-stop confirmation

### Requirement: Asynchronous recovery avoids duplicate execution

Recovery SHALL resume an interrupted or claimed-but-never-invoked attempt with
its persisted session and atomic invocation transition, recover a final transcript,
or fail an expired claim. It SHALL NOT start a second agent while the original
attempt or claim remains active. Expiry failure SHALL be conditional on the observed
claim expiry and revision so a concurrent heartbeat makes recovery retry. Retry and
stale-dispatch handling SHALL preserve foreground attempt fencing.

#### Scenario: An interrupted attempt is recovered once
- **WHEN** an asynchronous attempt is interrupted before completion
- **THEN** recovery resumes or fails that attempt without starting a duplicate agent

#### Scenario: A stale dispatch cannot start work twice
- **WHEN** a delayed dispatch event arrives for an attempt already running or completed
- **THEN** the active claim prevents a second agent from starting

#### Scenario: An expired claim is reconciled before failure
- **WHEN** an accepted attempt's lease expires and a valid post-upload final transcript with exact log and staged locations exists
- **THEN** recovery submits it through conditional completion and commits success only if the current claim, fence and pointer promotion allow; otherwise it remains fenced

#### Scenario: A heartbeat wins the expiry race
- **WHEN** recovery has observed an expired claim but a heartbeat renews it before the failure transaction
- **THEN** the stale failure is refused and recovery retries with the renewed record

#### Scenario: A legacy document lease is expiry-fenced
- **WHEN** an older attempt row has its lease only in the record document and no top-level expiry attribute
- **THEN** expiry recovery can fence that observed lease while still refusing a newer heartbeat attribute

### Requirement: Pending remote stops survive item transitions

An aborted attempt with a pending remote-stop confirmation SHALL remain visible to
recovery even after its item state returns to backlog, becomes terminal or is
deleted. A terminal row SHALL NOT bypass a pending stop. A claimed-but-never-invoked
attempt needs no remote stop.

#### Scenario: A terminal row does not clear a pending stop
- **WHEN** an attempt row is terminal while its remote-stop confirmation is still pending
- **THEN** recovery retains the fence and completes the recorded stop instead of returning early

### Requirement: Remote stop confirmation retains the fence

Recovery SHALL retain the abort marker and admission fence until a successful
`StopRuntimeSession` response for the recorded session and the conditional durable
confirmation commit.

#### Scenario: A pending remote stop survives recovery
- **WHEN** a factory restarts after writing abort intent but before stop confirmation
- **THEN** recovery reattaches the recorded session, retains the abort marker and admission fence, and does not invoke a replacement agent

### Requirement: Expiry requests remote-stop confirmation

A live watcher SHALL act on an expired ambiguous invocation by requesting
remote-stop confirmation rather than polling forever.

#### Scenario: Expiry does not prove remote termination
- **WHEN** an ambiguous runtime session outlives its claim lease
- **THEN** the running factory requests `StopRuntimeSession` and retains the fence until a successful response and durable confirmation instead of polling forever or admitting work behind it

### Requirement: Durable workflow launches carry their input

A durable dispatch intent SHALL carry the resolved workflow step's `prompt`
or multiline `run`, together with its step identity, so recovery and hosted
supervisors execute the same input.

#### Scenario: An agent step's prompt survives recovery

- **WHEN** a workflow agent step is dispatched and later recovered
- **THEN** the durable launch carries the same prompt and step identity

#### Scenario: A shell step's commands survive recovery

- **WHEN** a workflow step with multiline `run` is dispatched and later recovered
- **THEN** the durable launch carries the complete command text and step identity

#### Scenario: An authored model removal is fenced

- **WHEN** an authored item's model is removed or changed after its intent was written
- **THEN** the stale intent is refused even when the effective model or an empty value would otherwise inherit a default

#### Scenario: A workflow launch cannot omit resolved metadata

- **WHEN** a workflow launch contains only authored item fields and no resolved step identity, input fingerprint, or definition snapshot
- **THEN** durable decoding refuses it with migration guidance instead of admitting an empty step
