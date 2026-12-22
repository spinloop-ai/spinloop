# Factory cloud hosting

## Why

Issue #303 asks for the factory to be hosted on AWS, but the factory API and item execution have different lifetimes. The durable-state change has removed the machine-local state prerequisite; the remaining need is a repeatable CLI deployment that provisions shared state and runs a stateless API and long-running item supervisors without hand-rolling AWS lifecycle operations.

## What Changes

- Add `spinloop factory deploy`, `status` and `destroy`, following the gateway's deployment shape: a plan and confirmation, a version-matched `remote/` CDK deployment, a staged custom-runtime ZIP, and live stack diagnostics. The ZIP carries the factory configuration, items/workflows, binary and any sanitized runtime metadata needed by the selected backend, never secret values.
- The factory CDK stack provisions the DynamoDB table (`ns`/`k` keys) with its outbox and stream, the S3 log bucket, the API Lambda and Function URL, the ECS Fargate supervisor runtime, the EventBridge Pipe, scoped execution roles and bounded-retention log groups. The factory run itself still creates nothing; provisioning belongs to `deploy`.
- The API Lambda is stateless and durable-state-backed. It serves the same work-list operations as the foreground API, including durable removal, from DynamoDB and S3. Each accepted mutation writes its item or state change and the associated outbox/fencing record in one transaction before returning `202 Accepted`.
- DynamoDB Streams and an EventBridge Pipe dispatch each item or workflow step to an ECS Fargate supervisor. The explicit `dispatch: fargate` backend shares the container launch, state and log contract with the Docker backend; AgentCore remains a separate managed-harness backend. Long-running agents are not bounded by Lambda's invocation limit.
- The DynamoDB outbox remains the durable recovery record because stream retention is approximately 24 hours. [GitHub #362](https://github.com/spinloop-ai/spinloop/issues/362) tracks the outbox reconciler that finds missing or stale dispatches and re-dispatches them with idempotent execution and per-item fencing.
- `status` reads the deployed stack and function. `destroy` removes the hosted compute and Function URL but retains the durable table and log bucket by default, so teardown cannot silently erase the backlog or kept logs.
- Hosted mode requires DynamoDB state, an S3 workspace store and `dispatch: fargate`. Invalid combinations fail before deployment. The existing foreground command and its in-memory work-list API remain unchanged.

## Capabilities

### New Capabilities

- `factory-lambda-hosting`: CLI deployment, API hosting, event-driven dispatch and Fargate supervisor lifecycle for the factory, including deploy-time provisioning of its shared state resources.

### Modified Capabilities

- `factory-state-stores`: distinguish deploy-time provisioning from the runtime's no-create rule, while preserving the existing table shape, lease, recovery and log-mirror contracts.
- `agent-dispatch`: add `fargate` as a container backend value, sharing the container supervisor contract with Docker while keeping AgentCore separate.

## Impact

- `cmd/spinloop/factory.go` gains the hosting subcommands and API Lambda entrypoint; `internal/factory` gains the durable API and shared container supervisor; `internal/cloud` gains stack/resource read helpers where needed.
- `remote/` gains a factory stack, app registration, package scripts and stack tests, reusing the existing CDK/pnpm and version-matched source machinery.
- AWS access uses the existing Go SDK and Lambda adapter patterns. No new cloud control plane, EC2 resource or AMI bake is introduced.
- The [cloud factory architecture note](../../../docs/maintainer/factory-cloud-architecture.md) is the companion design document. Documentation and an integration example cover deploy/status/destroy and the hosted dispatch path against emulated AWS where practical.
