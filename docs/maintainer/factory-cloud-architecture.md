# Cloud factory architecture

> Architecture note for the factory cloud hosting design. The behaviour
> specification is the `factory-lambda-hosting` OpenSpec change in this repository.
> This is an architecture note, not a behaviour specification.

The factory API and item execution have different lifetimes. The API is a
stateless, request-driven Lambda; each admitted item or workflow step gets its
own long-running supervisor. DynamoDB Streams and an EventBridge Pipe provide
the dispatch handoff, while the DynamoDB outbox remains the durable record for
later recovery.

```mermaid
flowchart LR
  Caller["spinloop work / HTTP caller"]

  subgraph API["Factory API Lambda"]
    Handler["Authenticate, validate<br/>and serve durable state"]
  end

  subgraph State["Durable state"]
    DB[("DynamoDB<br/>backlog, records, aborts,<br/>leases, outbox and removal fences")]
    Logs[("S3<br/>item logs")]
  end

  Secrets[("Secrets Manager<br/>API token and supervisor environment")]

  subgraph Dispatch["Event-driven dispatch"]
    Stream["DynamoDB Streams"]
    Pipe["EventBridge Pipe"]
    DLQ[("SQS DLQ<br/>failed dispatch records")]
  end

  subgraph Execution["Item execution"]
    Task["ECS Fargate<br/>container supervisor task"]
    Agent["Harness process<br/>stdout/stderr attached"]
    CW["CloudWatch<br/>supervisor logs"]
  end

  Recon["Outbox reconciler<br/>follow-up #362"]

  Caller -->|HTTP + bearer token| Handler
  Handler -->|item/state + outbox/removal transaction| DB
  Handler -->|202 Accepted| Caller
  Handler -->|list, log and control operations| DB
  Handler -->|read item log| Logs
  Handler -. "API token secret ARN" .-> Secrets

  DB -->|outbox change| Stream
  Stream -->|dispatch event| Pipe
  Pipe -->|RunTask| Task
  Pipe -. "failed records" .-> DLQ
  Task -. "supervisor environment secret ARN" .-> Secrets

  Task -->|launch and supervise| Agent
  Agent -->|stdout/stderr| Logs
  Task -->|conditional state transitions| DB
  Task -->|supervisor output| CW

  DB -. "pending outbox scan" .-> Recon
  Recon -. "re-dispatch missing work" .-> Task
```

## Design notes

- **The API is durable-state-backed.** The current foreground handler reads a
  `WorkList` in memory; the hosted API must instead read DynamoDB and S3 on each
  request. It must not be wrapped unchanged.
- **Hosted removal is durable and fenced.** A running item is refused `409`
  with the abort-first instruction, and a missing id is refused `404`. An
  accepted backlog, done or failed removal returns `202 Accepted` after the
  item/record deletes, pending outbox fencing and removal tombstone commit in
  one DynamoDB transaction. S3 output is removed afterwards without touching
  machine-local files. Supervisors check the tombstone and include its absence
  in the claim transaction, so a late stream or pipe delivery cannot start a
  harness or revive the item.
- **The outbox is the durable record; the stream is the fast path.** The API
  writes the item and its outbox record in one DynamoDB transaction. Outbox rows
  use the table's string `ns`/`k` keys with an `outbox#` sort-key prefix and
  carry item id, attempt id, operation, dispatch state and timestamps. The pipe
  passes only the attempt ID; the supervisor reads the durable row, so large
  intents never exceed ECS's override limit. A supervisor records its ECS task
  ARN before starting the harness; an abort carries the target attempt and task
  ARN. The API refuses ambiguous multi-attempt aborts before mutation, and an
  abort finishes only after ECS reports `STOPPED`. A stream event starts the
  supervisor through EventBridge Pipe, but stream retention is approximately
  24 hours, so the stream is not the sole recovery mechanism.
- **Recovery is a follow-up.** [GitHub #362](https://github.com/spinloop-ai/spinloop/issues/362)
  tracks the outbox reconciler: scan pending records, find missing or stale
  dispatches, and re-dispatch them with idempotent execution and per-item
  fencing or leases.
- **Docker and Fargate share the container contract.** The supervisor shares
  launch, recovery, workspace and log semantics behind runtime adapters. It
  mirrors the S3 workspace before the harness and syncs it back only after a
  clean attempt; the host does not perform a second, ineffective scratch sync.
  Hosted workflow attempts have distinct durable log objects, with a legacy
  latest-step view and ordered assembly for the item log. SIGTERM preserves the
  running record, session and workflow progress for interrupted-item recovery.
  The hosted backend is explicitly `dispatch: fargate`; the foreground custom
  AgentCore Runtime V2 backend remains separate and is not a hosted option.
- **Supervisors own execution.** A supervisor stays alive to collect harness
  stdout/stderr and update state. ECS Fargate avoids Lambda's invocation limit;
  Lambda is used only for the API hop.
- **Delivery is at-least-once.** Messages and stream records carry item and
  attempt IDs. Execution uses idempotent transitions and per-item fencing
  rather than relying on a single namespace-wide writer.
- **Logs do not depend on task disk.** Supervisor and harness output are shipped
  continuously to S3 or CloudWatch so a task ending does not erase the record.
- **Retained state is adopted explicitly, not recreated.** Deploy describes an
  existing table and log bucket before CDK runs. Compatible resources are
  imported with their live stream/name; incompatible shapes, inactive tables or
  incompatible streams are refused. A fresh deploy requires `--adopt-existing`
  for unrelated pre-existing resources. Destroy drains active supervisors,
  removes hosted compute and deploy-time secrets, and retains the DynamoDB
  table, S3 log bucket and workspace snapshots by default.
- **Secrets and network boundaries are explicit.** The API and supervisors read
  only their own Secrets Manager ARNs. Harness children do not inherit AWS
  task-role credential/metadata or factory secret/entrypoint variables, and
  EC2 metadata credential lookup is disabled. DynamoDB item access is
  constrained by the namespace's leading key, log/workspace object access is
  prefix-scoped, and Fargate tasks use private subnets with public IP assignment
  disabled.
