# Design: factory cloud hosting

## Context

The foreground factory owns an infinite run loop, local child processes and an in-memory work-list API. The durable-state change provides the backlog/store seams, namespace lease and S3 log mirror, but does not provide a stateless hosted API, an event-driven dispatch path or a deployment stack. The gateway already has the required packaging and CLI deployment pattern. The [cloud factory architecture note](../../../docs/maintainer/factory-cloud-architecture.md) is the companion diagram and design summary for this change.

## Goals / Non-Goals

**Goals:**

- Deploy, status and destroy a hosted factory through the CLI, reusing the version-matched `remote/` CDK sources and staged-ZIP pattern.
- Provision the DynamoDB table, outbox and stream, S3 log bucket, API Lambda, EventBridge Pipe and ECS Fargate supervisor runtime at deploy time.
- Serve the factory API from durable state and dispatch each item or workflow step to a long-running Fargate supervisor.
- Share the container launch, state and log contract between Docker and Fargate runtime adapters.
- Preserve the foreground command, its work-list API and existing file-state behaviour.

**Non-Goals:**

- Running the foreground loop, bare subprocesses or an in-memory work-list view inside Lambda.
- Direct AgentCore/EventBridge integration or Lambda MicroVMs; AgentCore remains a separate managed-harness backend.
- Creating an AgentCore project, a workspace bucket or a new cloud control plane.
- Implementing the outbox reconciler in this change; [GitHub #362](https://github.com/spinloop-ai/spinloop/issues/362) tracks that follow-up.
- Scheduled invocation; the initial dispatch path is driven by DynamoDB Streams and EventBridge Pipe.

## Decisions

### 1. A stateless API Lambda over durable state

The API Lambda authenticates callers and serves list, log, add, remove, abort, retry and priority operations from DynamoDB and S3 on each request. Hosted removal refuses a running item with an abort-first conflict and a missing id with `404`; an accepted removal returns `202 Accepted` after its durable transaction commits. Removal writes a removal fence/tombstone with the item/state changes so a late DynamoDB Streams or EventBridge Pipe delivery cannot start a harness for the removed item. It does not reuse the foreground handler's in-memory `WorkList` view or delete machine-local files. An add or state-changing operation writes the item/state and its outbox record in one DynamoDB transaction, then returns `202 Accepted`; it never implies that an agent has started or finished. On startup it idempotently seeds only missing staged backlog/outbox rows, without taking the foreground lease or rewriting retained state. Outbox rows use the table's string `ns`/`k` keys with an `outbox#` sort-key prefix and carry item id, attempt id, operation, dispatch state and timestamps, so the later reconciler can identify and safely re-dispatch work. A supervisor records its ECS task ARN before starting the harness; an abort carries the target attempt and task ARN, and completion is conditional on both the attempt's outbox claim and the item record's attempt identity. The API refuses an abort with multiple non-terminal dispatch rows before changing any state. A legacy ambiguous abort is fenced but left pending with its marker, never stopped or requeued behind another harness. Abort completion waits for an actual ECS `STOPPED` observation, not merely a `StopTask` response.

### 2. DynamoDB Streams and EventBridge Pipe provide the fast dispatch path

The outbox change is read through DynamoDB Streams and delivered by an EventBridge Pipe to ECS `RunTask`. The pipe passes only the attempt ID; the supervisor reads the full row from DynamoDB rather than inlining a potentially oversized document. The stream starts at `TRIM_HORIZON` so idempotent replay can recover records present when the pipe is created. The stream is the fast path, not the durable record: DynamoDB Streams retains events for approximately 24 hours, so pipe downtime or retention expiry can miss a dispatch. The outbox remains available for the reconciler follow-up in #362, which scans pending or stale records and re-dispatches missing work with idempotent execution and per-item fencing or leases.

### 3. Fargate supervisors share the container architecture with Docker

The hosted execution model uses `dispatch: fargate` and ECS Fargate one-shot supervisor tasks rather than Lambda for agents. The supervisor owns the harness process, its stdout/stderr, workspace and conditional state transitions. Before claiming an intent it verifies remote workspace and log access; an access failure leaves the outbox intent pending for a later delivery or the reconciler rather than recording a false attempt. It mirrors the S3 workspace before launch and syncs it back only after a clean attempt; the host does not perform a second scratch sync. Hosted workflow attempts use distinct `<item>/<step>/<attempt>.log` objects, with the legacy `<item>/<step>.log` latest-attempt view; the API assembles canonical and attempt output in step and attempt order, including pending steps and legacy fallback objects. SIGTERM or a cancelled harness context leaves the running record, session and workflow progress for the existing interrupted-item recovery rather than recording a terminal failure. Docker and Fargate are runtime adapters behind the same container launch, recovery and log contract; the foreground Docker backend keeps its local daemon semantics. AgentCore remains a separate managed-harness backend and is not required for hosted deployment.

### 4. CDK owns the stack; the Go SDK owns runtime access

A CDK stack is the deployment owner for the API Lambda, Function URL, IAM roles, log groups, DynamoDB table/outbox/stream, S3 bucket, ECS task runtime and EventBridge Pipe. This gives one coherent deploy/update/destroy operation and reuses the gateway's source and asset machinery. Direct SDK provisioning is sufficient for a table or bucket alone, but would duplicate CloudFormation lifecycle, IAM and rollback work for the whole stack. The Go SDK remains the runtime client for state, logs and live `status` reads; it does not become a second deployment owner.

### 5. Stage configuration and sanitized metadata only

The ZIP carries the API binary, `factory.yaml`, items/workflows and only the sanitized runtime metadata needed by the selected backend under `/var/task/config/`. It does not copy credential files, token values or a whole AgentCore project. After confirmation, deploy stores the API token and supervisor environment in namespace-scoped Secrets Manager objects; CDK receives only their ARNs, and the API and task execution roles have `GetSecretValue` grants on exactly those objects. The harness child is scrubbed of AWS task-role credential/metadata variables, factory secret ARN and supervisor entrypoint variables, with EC2 metadata credential lookup disabled; it uses only the rendered gateway provider configuration. Staging and synthesis tests inspect the assets and complete template so a secret cannot ride along with either. Failures before CDK deploy is attempted roll back only newly created secret objects, preserving credentials rotated for an existing deployment. Once CDK deploy is attempted, secrets are retained for diagnosis and retry because a partial stack may already reference them.

### 6. Provision missing state and retain it on destroy

The stack creates missing table, outbox, stream and bucket resources. Before deploying, the CLI describes an existing table and log bucket; compatible resources are imported with their live stream/name only for a fresh explicit adoption, while an incompatible `ns`/`k` shape, inactive table or incompatible stream is refused. A fresh deploy, including a dry-run, must pass `--adopt-existing` to adopt unrelated pre-existing resources; an ordinary redeploy of the same stack is checked against its live outputs and updates managed resources in place without import flags. It does not replace incompatible resources. The table and bucket use retain-on-delete semantics, so `factory destroy` stops the dispatch pipe and waits for it to stop before draining active supervisors, removes the hosted compute and Function URL, and leaves the backlog, records, abort asks, workspace snapshots and kept logs available for a later redeploy or another factory. Fresh explicit adoption refuses customer-managed KMS encryption on the log bucket and other insecure log-bucket shapes rather than silently adopting resources the hosted roles cannot use safely; the SSL-deny policy must cover the S3 object actions and object ARNs, and DynamoDB customer-managed KMS grants remain an operator-supplied adoption prerequisite. Deploy-time secrets are removed only after a successful stack destroy or an already-absent stack's confirmed cleanup; absent-stack and failed-secret-deletion retries remain possible. The destroy plan names those retained resources explicitly.

### 7. A small authenticated HTTP surface

The Function URL has `authType: NONE` and uses response streaming; the factory bearer token is the only caller gate. The API serves health and the durable work-list operations, including removal, with token refusal and a `404` that names the served paths. Durable-state construction and backlog seeding are lazy and occur only after bearer authentication, so an unauthenticated cold start cannot open or mutate state. There is no long-lived in-memory work-list view in Lambda.

## Risks / Trade-offs

- **Stream retention or pipe downtime can miss a dispatch** → retain the outbox and implement the reconciler in #362; use item and attempt IDs with idempotent transitions and per-item fencing.
- **ECS `RunTask` success does not mean the agent finished** → drive retries and recovery from ECS task state and durable records, not from the pipe response alone.
- **At-least-once delivery can duplicate work** → use item/attempt IDs and conditional state transitions or per-item leases rather than a single namespace-wide writer.
- **Fargate task storage is ephemeral** → ship supervisor and harness output continuously to S3 or CloudWatch; do not rely on task-local scratch.
- **Secrets can enter staged configuration or a synthesized template** → use namespace-scoped Secrets Manager objects and ARN-only CDK references, and test both the ZIP and complete template for token and credential absence.
- **Pipe failures need a recovery path** → use an encrypted SQS DLQ, automatic partial-batch bisection and a record-age bound below stream retention; #362 still owns reconciliation of stale durable rows.
- **Limited emulator coverage of Lambda, EventBridge and ECS** → cover the API, dispatch, staging and stack with unit/fake tests, and use the existing ministack example for DynamoDB/S3 wire behaviour; real AWS deployment remains an operator validation step.

## Migration Plan

Existing foreground `factory.yaml` files need no migration: absent `state:` remains file state, and the foreground command is unchanged. A hosted deployment starts with an explicit DynamoDB state configuration, an S3 workspace store and `dispatch: fargate` with its runtime prerequisites. Rollback is `spinloop factory destroy`, which removes the hosted compute while retaining durable state; redeployment uses the same stack and namespace. The outbox reconciler is delivered separately in #362.
