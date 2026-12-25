# Design

## Context

The current `agentcore` backend deploys a managed harness and consumes an `InvokeHarness` stream. The factory's `WorkList` already treats a child's `Wait` as the completion boundary for admission, workflow progress and concurrency. AgentCore provides custom Runtime V2 and async-task health tracking, but no native durable job ID/status API or background-completion hook suitable for this contract.

## Goals / Non-Goals

**Goals:**

- Replace the managed implementation with a spinloop-deployed Node.js 22 TypeScript Strands agent on AgentCore Runtime V2, while retaining the public `agentcore` backend name.
- Accept work without waiting for the agent's final response, then complete the existing factory lifecycle from durable attempt state.
- Reuse the existing DynamoDB state through the factory API, S3 workspace/log stores and work-list API, with attempt fencing and recovery.

**Non-Goals:**

- No managed-harness compatibility path or aliases.
- No new native AgentCore asynchronous-job abstraction; the runtime's async-task API is only a session-health mechanism.
- No changes to the separate outbox-reconciler (#362) or ECS supervisor-isolation (#364) follow-ups, and no change to hosted `dispatch: fargate`.

## Decisions

### 1. Replace the managed path under the existing name

Use `agentcore` for the custom Runtime V2 backend and remove the managed harness deployment, `InvokeHarness` launcher and managed configuration. Keeping the existing name avoids an unnecessary second backend name and keeps the change scoped to the custom runtime.

### 2. Deploy a custom TypeScript runtime through spinloop

Scaffold a Node.js 22 TypeScript Strands project and use the AgentCore CLI's custom-runtime deployment flow rather than `add harness`. Record the runtime ARN, region, deployment target, workspace/log destinations and secret references for dispatch. A previously deployed metadata record remains untouched until a replacement succeeds. The custom agent owns its loop and tools, and its execution role has scoped S3, factory API and gateway access; DynamoDB state access remains with the factory API. This reuses AgentCore's Runtime V2 lifecycle and health protocol without making the managed harness a dependency.

### 3. Use an acceptance response plus durable completion

Before invocation, the factory commits an attempt ID, claim/lease, revision and dispatch intent. Repeating an admission with the same runtime session and identical work reattaches to that attempt for a watch rather than creating a second claim or invocation. The factory calls `InvokeAgentRuntime` with the attempt identity for a new claim. The custom `/invocations` handler returns an acceptance response immediately and starts the agent as a background task, with an identity-checked guard only for concurrently active duplicate deliveries; it does not suppress retries after failed delivery. The Go child then waits on the durable attempt record, preserving the existing `WorkList` wait/result model while the runtime continues independently.

The runtime writes the transcript, result and exact log location to S3 and calls `POST /v1/attempts/{attemptID}/completion` with an attempt-scoped credential derived in memory from the deployment secret reference. While the agent runs it also calls `POST /v1/attempts/{attemptID}/heartbeat` with the same credential and claim to extend the lease. The factory API validates the credential, attempt ID and active claim, then commits completion to DynamoDB in a conditional transaction. The runtime never writes DynamoDB state directly. `addAsyncTask`/`completeAsyncTask` only drive `/ping` between `Healthy` and `HealthyBusy`; they are not completion signals. `after_invocation` is not used because it describes invocation completion, not background-task completion. A staged transcript is written before the workspace upload, but only the post-upload transcript with `workspaceCommitted: true` is recovery evidence for a successful result. Transient completion and secret-read failures retry the same body and idempotency key within a bounded deadline. If the runtime disappears after writing its final transcript, factory recovery can submit that result and exact location without invoking the agent again.

### 4. Fence every late or duplicate transition

The factory API checks attempt identity, claim and a persisted revision in the same conditional transactions used for state changes. Removal tombstones and abort markers participate in those conditions, so late completion cannot revive an item or overwrite a newer attempt. Expiry recovery also conditions on the observed expiry, so a heartbeat that renews a claim makes the stale failure retry. Recovery watches an ambiguous invocation until its lease expires, recovers a final transcript with exact attempt/claim identity before failing a stale claim, and never starts a duplicate while an active durable claim exists. A local stop writes an abort intent through the factory and cancels the local wait; it does not claim that the remote agent has terminated.

### 5. Keep the other dispatch contracts unchanged

Bare, Docker and Fargate launchers retain their current child and state behaviour. Hosted deployment remains restricted to Fargate. The custom runtime uses the same durable workspace and log seams, but does not alter the hosted outbox reconciler or ECS isolation work.

## Risks / Trade-offs

- **Acceptance followed by runtime failure before the background task starts** → the durable attempt remains recoverable; an ambiguous invocation is watched until its lease expires rather than assumed not to have started.
- **Completion API call fails after the agent finishes** → the runtime retries the same idempotent completion request, and factory recovery can use the final durable transcript if the runtime disappears; the factory does not execute the item again merely because the response was lost.
- **Runtime session expires while work is active** → report `HealthyBusy` and persist progress externally; durable recovery, rather than in-memory task state, is authoritative.
- **Polling adds completion latency** → use outbox/stream notification where available with a bounded durable-state poll as the recovery path.
- **Custom runtime deployment and IAM complexity** → validate configuration and workspace prerequisites before provisioning, grant least-privilege access and keep credentials out of generated files and arguments.
- **S3 upload versus abort is not one distributed transaction** → once upload starts, the runtime does not emit an ordinary failed completion that could hide a committed workspace. The factory's abort/removal fences remain authoritative, and an ambiguous workspace outcome requires recovery/reconciliation rather than a second agent invocation.

## Migration Plan

This change replaces the managed path. Remove managed harness scaffolds, configuration fields, flags and invocation code, and update the runtime and factory documentation/examples to the custom `agentcore` flow. Do not preserve managed aliases. Rollback is to the preceding revision.
