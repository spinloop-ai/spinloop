# Cloud factory architecture

> Architecture note for the [`factory-lambda-hosting` OpenSpec change](../../openspec/changes/factory-lambda-hosting/).
> Companion artifacts: [proposal](../../openspec/changes/factory-lambda-hosting/proposal.md),
> [design](../../openspec/changes/factory-lambda-hosting/design.md), and
> [specification delta](../../openspec/changes/factory-lambda-hosting/specs/factory-lambda-hosting/spec.md).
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
    DB[("DynamoDB<br/>backlog, records, aborts,<br/>leases and outbox")]
    Logs[("S3<br/>item logs")]
  end

  subgraph Dispatch["Event-driven dispatch"]
    Stream["DynamoDB Streams"]
    Pipe["EventBridge Pipe"]
  end

  subgraph Execution["Item execution"]
    Task["ECS Fargate<br/>container supervisor task"]
    Agent["Harness process<br/>stdout/stderr attached"]
    CW["CloudWatch<br/>supervisor logs"]
  end

  Recon["Outbox reconciler<br/>follow-up #362"]

  Caller -->|HTTP + bearer token| Handler
  Handler -->|item/state + outbox transaction| DB
  Handler -->|202 Accepted| Caller
  Handler -->|list, log, abort, retry, priority| DB
  Handler -->|read item log| Logs

  DB -->|outbox change| Stream
  Stream -->|dispatch event| Pipe
  Pipe -->|RunTask| Task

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
- **The outbox is the durable record; the stream is the fast path.** The API
  writes the item and its outbox record in one DynamoDB transaction. A stream
  event starts the supervisor through EventBridge Pipe, but stream retention is
  approximately 24 hours, so the stream is not the sole recovery mechanism.
- **Recovery is a follow-up.** [GitHub #362](https://github.com/spinloop-ai/spinloop/issues/362)
  tracks the outbox reconciler: scan pending records, find missing or stale
  dispatches, and re-dispatch them with idempotent execution and per-item
  fencing or leases.
- **Docker and Fargate share the container contract.** The supervisor shares
  launch, recovery, workspace and log semantics behind runtime adapters. Fargate
  is the hosted runtime for this change; AgentCore remains a separate backend.
- **Supervisors own execution.** A supervisor stays alive to collect harness
  stdout/stderr and update state. ECS Fargate avoids Lambda's invocation limit;
  Lambda is used only for the API hop.
- **Delivery is at-least-once.** Messages and stream records carry item and
  attempt IDs. Execution uses idempotent transitions and per-item fencing
  rather than relying on a single namespace-wide writer.
- **Logs do not depend on task disk.** Supervisor and harness output are shipped
  continuously to S3 or CloudWatch so a task ending does not erase the record.
- **Destroy retains durable state.** The hosted compute and Function URL are
  removed, while the DynamoDB table and S3 log bucket remain by default.
