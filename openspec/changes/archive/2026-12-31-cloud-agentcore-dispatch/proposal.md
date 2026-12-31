# Proposal

## Why

The hosted factory can currently dispatch work only to ECS Fargate supervisors running local harnesses. The custom AgentCore Runtime V2 backend exists for foreground factory runs, but there is no hosted, datastore-triggered path that invokes it while preserving durable attempt fencing and recovery.

## What Changes

- Add `spinloop factory init <project-name>` for named AgentCore project and configuration scaffolding, preserving PR #384's `--overwrite` behaviour, and `spinloop factory bootstrap` for infrastructure provisioning: the hosted API, durable state, and dispatcher prerequisites. Bootstrap prints the public Function URL without requiring runtime metadata.
- Make `spinloop factory deploy` combine custom runtime deployment with hosted factory deployment. For `agentcore`, it uses the bootstrapped Function URL, deploys the custom runtime, and configures the dispatcher; the existing Fargate deployment path remains intact.
- Combine runtime status into `factory status` and remove the top-level `runtime` command family without compatibility aliases.
- Add a hosted AgentCore dispatcher driven by DynamoDB outbox changes through DynamoDB Streams and EventBridge Pipe.
- Read the full attempt row, conditionally claim the invocation, and call `InvokeAgentRuntime` with the recorded runtime identity and secret references.
- Keep the factory API as the only runtime state-transition boundary, with S3 transcript/workspace evidence and conditional completion and workspace-pointer commits.
- Preserve the existing Fargate dispatch path and foreground factory behavior; do not add managed-harness aliases or direct runtime DynamoDB access.
- Leave general outbox reconciliation follow-up work in issue #362 rather than making it a prerequisite for initial dispatch.

## Capabilities

### New Capabilities

- `agentcore-cloud-dispatch`: datastore-triggered invocation of the custom AgentCore Runtime V2 with durable attempt ownership, secret-reference credentials, asynchronous completion, and recovery.

### Modified Capabilities

- `factory-lambda-hosting`: hosted deployment and dispatch support an AgentCore dispatcher in addition to the existing Fargate supervisor path, while retaining the public factory API, durable state, secret handling, and lifecycle contracts.
- `runtime-deploy`: the factory command family owns custom-runtime initialization, bootstrap, deployment, status, and lifecycle. The top-level `runtime` command family is removed without compatibility aliases.

## Impact

Affected areas are `cmd/spinloop/factory.go`, `cmd/spinloop/factory_hosting.go`, a new `cmd/spinloop/factory_bootstrap.go`, the removal or consolidation of `cmd/spinloop/runtime.go` and `cmd/spinloop/runtime_status.go`, the factory attempt/outbox and AgentCore launcher packages, `remote/lib/factory-stack.ts` and its tests, deployment documentation, and the OpenSpec specifications. The AWS deployment will involve Lambda or other dispatcher compute, DynamoDB Streams and EventBridge Pipe, S3, Secrets Manager, scoped IAM, and Bedrock AgentCore Runtime V2 invoke/stop permissions. No credential values may enter staged files, templates, arguments, logs, or invocation payloads.
