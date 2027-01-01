# Cloud factory architecture

> Architecture note for the factory cloud hosting design. The behaviour
> specification is the `factory-lambda-hosting` OpenSpec change in this repository.
> This is an architecture note, not a behaviour specification.

The factory API and item execution have different lifetimes. The API is a
stateless, request-driven Lambda; each admitted item or workflow step gets its
own long-running supervisor or AgentCore dispatcher invocation. DynamoDB
Streams and an EventBridge Pipe provide the dispatch handoff, while the
DynamoDB outbox remains the durable record for later recovery. A separate
internal recovery Lambda is invoked only by the dispatcher through IAM; it
owns final-transcript evidence and factory-side completion transitions.

```mermaid
flowchart LR
  Caller["spinloop work / HTTP caller"]

  subgraph API["Factory API Lambda"]
    Handler["Authenticate, validate<br/>and serve durable state"]
    Recovery["Internal IAM-invoked<br/>attempt recovery Lambda"]
  end

  subgraph State["Durable state"]
    DB[("DynamoDB<br/>backlog, records, aborts,<br/>leases, outbox and removal fences")]
    Logs[("S3<br/>item logs")]
  end

  Secrets[("Secrets Manager<br/>API token; Fargate supervisor<br/>environment only")]

  subgraph Dispatch["Event-driven dispatch"]
    Stream["DynamoDB Streams"]
    Pipe["EventBridge Pipe"]
    DLQ[("SQS DLQ<br/>failed dispatch records")]
  end

  subgraph Execution["Item execution"]
    Task["ECS Fargate<br/>container supervisor task"]
    Dispatcher["AgentCore dispatcher<br/>Lambda"]
    Agent["Harness process /<br/>custom Runtime V2 agent"]
    CW["CloudWatch<br/>dispatcher logs"]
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
  Pipe -->|RunTask for fargate| Task
  Pipe -->|attempt id for agentcore| Dispatcher
  Pipe -. "failed records" .-> DLQ
  Task -. "supervisor environment secret ARN" .-> Secrets

  Task -->|launch and supervise| Agent
  Dispatcher -->|conditional claim + InvokeAgentRuntime| Agent
  Dispatcher -->|attempt/claim/revision only| Recovery
  Recovery -->|conditional completion + workflow admission| DB
  Recovery -. "final transcript" .-> Logs
  Recovery -. "attempt credential reference" .-> Secrets
  Agent -->|start, heartbeat and completion through factory API| Handler
  Agent -->|stdout/stderr and durable evidence| Logs
  Task -->|conditional state transitions| DB
  Dispatcher -->|conditional invocation transitions| DB
  Task -->|supervisor output| CW
  Dispatcher -->|dispatcher output| CW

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
  passes only the attempt ID; the supervisor or dispatcher reads the durable
  row, so large intents never exceed the target's payload limit. AgentCore
  admission commits the complete attempt and running async row before the pipe
  delivers it, and its Lambda target invokes synchronously so failures reach
  retry or DLQ. A supervisor records its ECS task
  ARN before starting the harness; an abort carries the target attempt and task
  ARN. The API refuses ambiguous multi-attempt aborts before mutation, and an
  abort finishes only after ECS reports `STOPPED`. A stream event starts the
  supervisor through EventBridge Pipe, but stream retention is approximately
  24 hours, so the stream is not the sole recovery mechanism.
- **Expired-attempt recovery is factory-owned.** When a claim or invocation-call
  lease expires, the dispatcher first invokes the internal recovery Lambda with
  only attempt, claim and revision identity. That Lambda reads the exact final
  S3 transcript, derives the attempt credential through the factory API role,
  conditionally commits completion and workspace promotion, and replays hosted
  workflow admission, including a missing child after a lost terminal response.
  It validates the result against fresh attempt revision and stop state. The
  dispatcher has no S3 or Secrets Manager permission; a transient recovery
  failure returns to the Pipe rather than failing or stopping a possibly live
  session.
- **Recovery is a follow-up.** [GitHub #362](https://github.com/spinloop-ai/spinloop/issues/362)
  tracks the general outbox reconciler: scan pending records, find missing or
  stale dispatches, and re-dispatch them with idempotent execution and per-item
  fencing or leases. It is separate from the initial AgentCore expiry recovery
  path above.
- **Docker and Fargate share the container contract.** The supervisor shares
  launch, recovery, workspace and log semantics behind runtime adapters. It
  mirrors the S3 workspace before the harness and syncs it back only after a
  clean attempt; the host does not perform a second, ineffective scratch sync.
  Hosted workflow attempts have distinct durable log objects, with a legacy
  latest-step view and ordered assembly for the item log. SIGTERM preserves the
  running record, session and workflow progress for interrupted-item recovery.
  Hosted `dispatch: fargate` uses that container path. Hosted `dispatch:
  agentcore` instead uses a Lambda dispatcher which reads the durable attempt,
  conditionally claims invocation and calls the recorded custom Runtime V2.
- **Execution owns durable transitions.** A Fargate supervisor stays alive to
  collect harness stdout/stderr and update state. The AgentCore dispatcher is
  bounded to the asynchronous invocation handoff; the custom runtime reports
  start, heartbeat and completion through the factory API. Neither path treats
  invocation acceptance or health as work-item completion. ECS Fargate avoids
  Lambda's invocation limit for long-running harnesses; Lambda remains the API
  and asynchronous AgentCore handoff.
- **Delivery is at-least-once.** Messages and stream records carry item and
  attempt IDs. Execution uses idempotent transitions and per-item fencing
  rather than relying on a single namespace-wide writer.
- **Logs do not depend on task disk.** Supervisor and harness output are shipped
  continuously to S3 or CloudWatch so a task ending does not erase the record.
- **Retained state is adopted explicitly, not recreated.** Deploy describes an
  existing table and log bucket before CDK runs. Compatible resources are
  imported with their live stream/name; incompatible shapes, inactive tables or
  incompatible streams are refused. A fresh deploy requires `--adopt-existing`
  for unrelated pre-existing resources. Destroy validates the live backend
  before disabling the pipe, drains every identified Fargate or AgentCore
  backend. A namespace drain fence conditionally blocks new hosted admissions
  and abort requests; drain-owned transitions remain allowed. AgentCore draining
  also cleans residual abort controls and requires clean final attempt/control
  scans. A successful AgentCore deploy clears the fence. Destroy then removes
  hosted compute and deploy-time secrets. It does not delete the shared custom runtime and retains the
  DynamoDB table, S3 log bucket and workspace snapshots by default.
- **Secrets and network boundaries are explicit.** The API and internal recovery
  Lambda read only their own Secrets Manager ARNs; the dispatcher carries
  references but never reads secret values. AgentCore bootstrap does not create
  a supervisor environment secret. Harness children do not inherit AWS
  task-role credential/metadata or factory secret/entrypoint variables, and
  EC2 metadata credential lookup is disabled. DynamoDB item access is
  constrained by the namespace's leading key, log/workspace object access is
  prefix-scoped, and Fargate tasks use private subnets with public IP assignment
  disabled.
