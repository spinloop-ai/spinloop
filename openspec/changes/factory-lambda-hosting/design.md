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

The API Lambda authenticates callers and serves list, log, add, abort, retry and priority operations from DynamoDB and S3 on each request. It does not reuse the foreground handler's in-memory `WorkList` view. An add or state-changing operation writes the item/state and its outbox record in one DynamoDB transaction, then returns `202 Accepted`; it never implies that an agent has started or finished.

### 2. DynamoDB Streams and EventBridge Pipe provide the fast dispatch path

The outbox change is read through DynamoDB Streams and delivered by an EventBridge Pipe to ECS `RunTask`. The stream is the fast path, not the durable record: DynamoDB Streams retains events for approximately 24 hours, so pipe downtime or retention expiry can miss a dispatch. The outbox remains available for the reconciler follow-up in #362, which scans pending or stale records and re-dispatches missing work with idempotent execution and per-item fencing or leases.

### 3. Fargate supervisors share the container architecture with Docker

The hosted execution model uses `dispatch: fargate` and ECS Fargate one-shot supervisor tasks rather than Lambda for agents. The supervisor owns the harness process, its stdout/stderr, workspace and conditional state transitions. Docker and Fargate are runtime adapters behind the same container launch, recovery and log contract; the foreground Docker backend keeps its local daemon semantics. AgentCore remains a separate managed-harness backend and is not required for hosted deployment.

### 4. CDK owns the stack; the Go SDK owns runtime access

A CDK stack is the deployment owner for the API Lambda, Function URL, IAM roles, log groups, DynamoDB table/outbox/stream, S3 bucket, ECS task runtime and EventBridge Pipe. This gives one coherent deploy/update/destroy operation and reuses the gateway's source and asset machinery. Direct SDK provisioning is sufficient for a table or bucket alone, but would duplicate CloudFormation lifecycle, IAM and rollback work for the whole stack. The Go SDK remains the runtime client for state, logs and live `status` reads; it does not become a second deployment owner.

### 5. Stage configuration and sanitized metadata only

The ZIP carries the API binary, `factory.yaml`, items/workflows and only the sanitized runtime metadata needed by the selected backend under `/var/task/config/`. It does not copy credential files, token values or a whole AgentCore project. Tokens are supplied as function environment variables at deploy time. Staging tests inspect the ZIP contents so a secret cannot ride along with the configuration.

### 6. Provision missing state and retain it on destroy

The stack creates missing table, outbox, stream and bucket resources and verifies an existing table's `ns`/`k` shape before deploying. It does not replace incompatible resources. The table and bucket use retain-on-delete semantics, so `factory destroy` removes the hosted compute and Function URL but leaves the backlog, records, abort asks and kept logs available for a later redeploy or another factory. The destroy plan names those retained resources explicitly.

### 7. A small authenticated HTTP surface

The Function URL has `authType: NONE`; the factory bearer token is the only caller gate. The API serves health and the durable work-list operations, with token refusal and a `404` that names the served paths. There is no long-lived in-memory work-list view in Lambda.

## Risks / Trade-offs

- **Stream retention or pipe downtime can miss a dispatch** → retain the outbox and implement the reconciler in #362; use item and attempt IDs with idempotent transitions and per-item fencing.
- **ECS `RunTask` success does not mean the agent finished** → drive retries and recovery from ECS task state and durable records, not from the pipe response alone.
- **At-least-once delivery can duplicate work** → use item/attempt IDs and conditional state transitions or per-item leases rather than a single namespace-wide writer.
- **Fargate task storage is ephemeral** → ship supervisor and harness output continuously to S3 or CloudWatch; do not rely on task-local scratch.
- **Secrets can enter staged configuration** → stage only sanitized metadata and test the ZIP for token and credential absence.
- **Limited emulator coverage of Lambda, EventBridge and ECS** → cover the API, dispatch, staging and stack with unit/fake tests, and use the existing ministack example for DynamoDB/S3 wire behaviour; real AWS deployment remains an operator validation step.

## Migration Plan

Existing foreground `factory.yaml` files need no migration: absent `state:` remains file state, and the foreground command is unchanged. A hosted deployment starts with an explicit DynamoDB state configuration, an S3 workspace store and `dispatch: fargate` with its runtime prerequisites. Rollback is `spinloop factory destroy`, which removes the hosted compute while retaining durable state; redeployment uses the same stack and namespace. The outbox reconciler is delivered separately in #362.
