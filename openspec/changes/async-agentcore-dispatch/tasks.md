# Tasks

## 1. Remove the managed AgentCore path

- [ ] 1.1 Remove the managed harness deployment, `InvokeHarness` launcher and managed AgentCore configuration from the active command and factory paths; verify `go test ./internal/factory ./cmd/spinloop` passes and no active path invokes `add harness` or `InvokeHarness`
- [ ] 1.2 Update factory/runtime configuration and documentation for the custom `agentcore` backend; verify command tests and documented examples use only the custom runtime settings

## 2. Scaffold and deploy the custom Runtime V2 agent

- [ ] 2.1 Add the Node.js 22 TypeScript Strands runtime scaffold and custom Runtime V2 deployment flow; verify the scaffold contains the custom agent, runtime endpoints and deployment metadata and the runtime command tests pass
- [ ] 2.2 Implement custom runtime ARN, region and target resolution plus `runtime status`; verify runtime tests cover deployed, missing and unreadable live states
- [ ] 2.3 Add scoped runtime IAM for S3, the factory API and gateway access, plus S3 workspace validation and secret handling; verify tests show no direct DynamoDB state-table permission, no credentials in generated files or output, and workspace failures occur before provisioning
- [ ] 2.4 Update the `runtime-deploy` and `agent-dispatch` specification purposes and user documentation for the custom Runtime V2 flow; verify the spec-purpose check and strict documentation build pass

## 3. Implement asynchronous dispatch and completion

- [ ] 3.1 Add durable attempt identity, claim and dispatch-intent writes before `InvokeAgentRuntime` acceptance; verify unit tests prove admission is durable before acknowledgement and the runtime is invoked with the attempt identity
- [ ] 3.2 Add the authenticated factory completion API with attempt-scoped credentials and conditional state transactions; verify API tests cover valid, stale, unknown, duplicate and unauthenticated completion requests without direct runtime DynamoDB access
- [ ] 3.3 Implement the custom runtime acceptance handler, background agent execution and completion API client; verify TypeScript tests cover acceptance, health tracking, S3 log writes and idempotent completion API retries without a DynamoDB client
- [ ] 3.4 Connect the Go child to durable completion so the existing `WorkList` wait, workflow and log contracts continue to work; verify factory tests cover admission, completion, workflow advancement and log reads

## 4. Add fencing, recovery and stop semantics

- [ ] 4.1 Add factory-API-enforced conditional completion, abort and removal fences plus interrupted-attempt recovery; verify race and late-delivery tests show stale completions cannot revive or overwrite work and recovery does not duplicate an agent
- [ ] 4.2 Implement local stop and stale-dispatch behaviour without assuming remote termination; verify tests cover abort fencing, duplicate delivery and confirmation of the resulting durable state

## 5. Integration verification

- [ ] 5.1 Run the full Go race/coverage suite and vet; verify all tests pass and total coverage remains at least 80%
- [ ] 5.2 Run remote TypeScript tests/build, strict OpenSpec validation, spec-purpose and cloud-identifier checks, and strict MkDocs; verify every check passes

## Workflow follow-up

- Archive and sync this change before merging, following the repository's before-merge OpenSpec policy.
- Keep the outbox reconciler (#362) and ECS supervisor isolation (#364) as separate follow-ups.
