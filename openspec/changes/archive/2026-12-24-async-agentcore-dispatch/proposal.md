# Proposal

## Why

The current AgentCore path deploys a managed harness and consumes a streaming `InvokeHarness` response, so it cannot provide custom agent-loop tools or a durable asynchronous completion contract. The feature is still alpha, so we can replace that path cleanly rather than preserve a managed compatibility layer.

## What Changes

- Remove the managed AgentCore harness deployment and `InvokeHarness` dispatch path, including managed `harness.yaml`, its credential-provider flow and managed AgentCore configuration. The `agentcore` name now selects the custom runtime; no managed compatibility path is retained.
- Replace it with a spinloop-deployed Node.js 22 TypeScript Strands agent on AgentCore Runtime V2, with custom agent-loop and tool code and runtime-role access to S3 and the factory API. DynamoDB state access remains behind the factory API.
- Use the `agentcore` dispatch backend for that custom runtime. Admission is acknowledged without waiting for the agent to finish; attempt, lease and completion state are persisted in DynamoDB through the factory API, with logs and results in S3 and conditional fencing against removal, abort and late completion.
- Add an authenticated factory API for runtime attempt completion, with scoped credentials and the same attempt, removal and abort fencing as other durable mutations.
- Preserve the bare, Docker and Fargate dispatch contracts and the hosted `dispatch: fargate` restriction. The outbox reconciler and ECS supervisor isolation remain separate follow-ups.

## Capabilities

### New Capabilities

- `factory-api`: authenticated runtime attempt completion and the factory-side conditional state transitions that keep runtime and durable state separated.

### Modified Capabilities

- `agent-dispatch`: replace the managed AgentCore backend requirements with custom Runtime V2 dispatch, asynchronous admission/completion and fencing.
- `runtime-deploy`: replace managed-harness deployment and status requirements with custom Runtime V2 deployment, configuration and diagnostics.
- `factory-state-stores`: add durable asynchronous attempt and completion records and conditional completion/removal fencing.

## Impact

Affected Go CLI and `internal/factory`/`internal/runtime` code, the factory work-list API, AgentCore control/data-plane SDK calls, a new TypeScript runtime scaffold and container, DynamoDB/S3 state and IAM, and the factory/runtime documentation and examples. The runtime calls the factory API for state transitions and does not receive direct DynamoDB state-table access. Managed-harness code and dependencies are removed where no longer used; #362 and #364 remain independent.
