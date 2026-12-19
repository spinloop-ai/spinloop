# Design: durable factory workload

## Context

The factory's durable state is files beside the items file; its
single-writer contract is a pid lock. Phase 2 of #303 hosts the loop on
Lambda, where the process dies by design. This change moves the state out
of the process and makes the machine optional; the hosting itself is the
follow-up.

## Decisions

### 1. One `workload:` section, independent axes

`store: file|dynamodb` moves backlog, records, abort asks and lease;
`logs-bucket`/`logs-prefix` attach the durable log mirror; `scratch`
names the local launcher-log root; `namespace` is required with
`dynamodb`. Rejected: one `workload: s3|dynamo|file` axis (forces
log/persistence couplings the operator doesn't want), and per-surface
sections (`backlog:`, `state:`, `logs:` separately addressable — three
failure modes where a run half-runs on two machines). Absent section =
byte-identical file behaviour: zero migration for every existing
`factory.yaml`.

### 2. One table, namespaced; the operator stands it up

Keys `ns` (string) and `k` (string); sort keys `item#<id>`,
`state#<id>`, `abort#<id>`, `lease`. One table serves every fleet and
project by namespace; per-fleet tables multiply the IAM story for
nothing. The factory creates nothing — an absent table or refusing
identity is a startup refusal naming the shape and the fix, the way the
workspace bucket's probe already works. Records are whole JSON documents
in one attribute: the state file's document travels unchanged, so recovery
needs no table-shaped code.

### 3. The lease is a conditional-update heartbeat

Acquire condition: `attribute_not_exists(holder) OR holder = self OR
expiresAt < now`; renew condition: `holder = self AND expiresAt >= now`
— the term bounds its holder, so a heartbeat that arrives after the lapse
is a loss, and a stalled holder can never keep rewriting the backlog
under the next one's feet. Thirty seconds (`LeaseSeconds`), renewed once
per pass of the run loop; loss ends the run with an error naming the new
holder — or naming the lapse where the lost lease was still nominally the
runner's own — because two live writers can both be right only until the
first save. Self-reacquire means a crash-restart on the same machine is
not locked out by its own ghost. Renewal rides the loop's tick rather
than a goroutine: the pass is where a stalled process shows, and a
process too stuck to pass is too stuck to hold the lease. `Close()`
deletes the lease conditionally so a waiting factory needs no lapse.
Both writes send only the expression parts their own expressions name:
DynamoDB faults an unused `ExpressionAttributeValues` key or
`ExpressionAttributeNames` alias, so the epoch bump rides the acquisition
alone.

### 4. No agent re-adoption

Verified against the AgentCore SDK: there is no stream-resume or
session-status API on a harness session — only invoke. So "resume" cannot
mean "watch the old agent again". The contract shipped: nothing is lost
(records and logs are durable), the truth is restored (recovery is the
same function for both backends), and work resumes at its durable
boundaries — workflow steps. For that the record carries the session id
from the launch moment, and an interrupted plain item's recovery reason
names it ("its agent may still be working session …") so the operator can
judge whether to retry or leave the session to finish unwatched.

### 5. Backlog rewrites stay whole-view

`PutAll` rewrites the item rows whole — the same shape as today's atomic
items-file rewrite — behind the lease. Per-row conditionals for
concurrent writers were rejected: the lease already makes one writer, and
the whole-view rewrite keeps add/remove/reorder semantics identical to the
file without a second concurrency story. `Changed()` is per backend:
mtime/size for the file, an `updatedAt` row-fingerprint for the table;
`PutAll` refreshes the fingerprint so the run's pass never re-reads its
own write.

### 6. Logs: scratch plus mirror, reads fall back, appends materialise

Launchers are handed a file path and stay ignorant. Every `saveLocked`
mirrors logs whose size@mtime moved (unchanged logs cost a stat);
`ReadLog`/`ReadStepLog` fall back to the mirror where scratch misses;
`AppendLog` materialises from the mirror before appending, so a new host
continues the durable copy instead of clobbering words it never saw;
`DeleteLogs` empties both halves. Sync walks scratch, but the mirror is
key-per-relative-path under the prefix, and the probe key lands beside the
logs and is gone again. A cold-start note overwriting artifacts was the
feared failure; materialise-before-append is what forecloses it without
conditional S3 writes.

## Consequences

- The `Backlog` + extended `Store` seams are the one place "where the work
  stands" is spoken; `WorkList` holds neither a path nor a lock.
- DynamoDB/S3 clients ride fakeable constructor seams (`newDynamoTable`,
  `newLogObjects`) the way the workspace's S3 store does; the lease's
  conditional verbs, not raw expressions, are the fake's contract.
- The lease's 30s lapse is the window a dead writer can hold work; the
  heartbeat-each-pass bound means the real gap is one pass plus slack.
- Phase 2 (Lambda hosting, CDK stack, `factory deploy/show/destroy`)
  builds on this unchanged: the open already refuses double writers, and
  the mirror already survives the host.
