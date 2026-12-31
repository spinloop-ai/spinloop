# Design

## Context

The hosted factory currently has an API Lambda, DynamoDB outbox, Streams, EventBridge Pipe, and ECS Fargate supervisors. The custom AgentCore runtime already has durable invocation, completion, fencing, and recovery logic for foreground factory runs. The deployment-order constraint is that runtime deployment needs the factory API URL, while an AgentCore hosted deployment needs runtime metadata. See `proposal.md` for motivation and the delta specs for the behavior contract.

## Goals / Non-Goals

**Goals:**

- Provide a one-command `factory deploy` path for AgentCore while retaining a separate infrastructure `factory bootstrap` phase.
- Trigger AgentCore invocation from durable outbox writes without running the foreground worklist in the API Lambda.
- Reuse the existing attempt store, AgentCore invocation, factory API, S3 evidence, and conditional completion behavior.
- Move the factory-owned runtime commands into the factory command family and remove the top-level `runtime` family.

**Non-Goals:**

- No managed-harness compatibility path or direct DynamoDB access from the custom runtime.
- No change to bare, Docker, or Fargate foreground dispatch behavior.
- No implementation of the general outbox reconciler tracked in issue #362; initial dispatch includes DLQ and recovery hooks only.
- No silent in-place change to an existing runtime's target, region, account, gateway, factory API endpoint, or workspace destinations.

## Decisions

### 1. Bootstrap infrastructure before deploying the runtime

`factory bootstrap` provisions the hosted API, DynamoDB table/outbox/stream, S3 log bucket, dispatcher compute, networking, and scoped roles. It prints the Function URL and does not require `agentcore/spinloop-runtime.json` or invoke an agent. This breaks the API URL/runtime metadata cycle.

`factory deploy` with `agentcore` requires that bootstrap phase, uses the printed Function URL as `--factory-api-url`, runs the existing custom Runtime V2 deployment flow, stages the resulting non-secret metadata, and configures the dispatcher. Fargate retains its existing deployment path. Keeping runtime deployment as a separate internal phase preserves its validation, metadata, and credential behavior instead of duplicating it.

### 2. Use a Lambda AgentCore dispatcher

The EventBridge Pipe targets a Lambda entrypoint in the factory binary. The dispatcher receives only the attempt ID, opens the durable attempt store, reads the full row, conditionally claims the invocation, and calls the existing AgentCore invocation path with the recorded ARN, region, target, and secret references. The API Lambda remains responsible for work-list and attempt API routes, not foreground execution.

The invocation-claim and runtime-call portion of `agentcoreLauncher` will be extracted into a reusable service shared by the foreground worklist and hosted dispatcher. This avoids maintaining two different fencing implementations. Lambda fits the asynchronous `202` invocation model; if a bounded invocation or watch operation exceeds Lambda limits, the dispatcher can move to Fargate without changing the durable contract.

### 3. Stage metadata, not projects or credentials

AgentCore deployment stages the sanitized `factory.yaml`, items, workflows, and `agentcore/spinloop-runtime.json` metadata under `/var/task/config/`. It does not stage the AgentCore project directory, AWS credentials, gateway tokens, factory tokens, or secret values. The dispatcher receives only secret ARNs and the public factory API URL through its runtime environment.

### 4. Consolidate the command family

`factory init` uses the existing configuration scaffold. `factory bootstrap` owns infrastructure provisioning. `factory deploy` owns combined runtime and hosted-factory deployment. `factory status` combines hosted factory diagnostics with the existing runtime status report. `factory destroy` retains its durable-state retention behavior; this change does not add silent deletion of a shared custom runtime.

The top-level `runtime` command registration and its init/deploy/status entrypoints are removed. There are no compatibility aliases. Existing implementation functions are reused or moved behind the factory commands rather than rewritten.

## Risks / Trade-offs

- **Deployment ordering → bootstrap phase:** bootstrap provisions the API URL before runtime deployment, while deploy consumes it and stages runtime metadata.
- **Duplicate invocation → conditional claim:** the dispatcher and foreground path share the same atomic invocation transition; duplicate pipe deliveries cannot invoke twice.
- **Credential exposure → secret references only:** staged files, CDK templates, subprocess arguments, logs, and invocation payloads are checked for raw credentials.
- **Lambda duration → bounded operations and compute fallback:** dispatcher AWS calls have explicit deadlines; a Fargate dispatcher can be selected later without changing durable state semantics.
- **Runtime endpoint immutability → explicit migration:** an existing runtime with a different factory API endpoint or other immutable identity is refused rather than silently redeployed in place.
- **Recovery scope → #362 remains follow-up:** initial dispatch retains failed records in the DLQ and preserves durable attempt state for the later reconciler.

## Migration Plan

1. Run `spinloop factory init` to create or update the factory configuration.
2. Run `spinloop factory bootstrap` with a reviewed plan; record the printed Function URL.
3. Run `spinloop factory deploy` with `dispatch: agentcore`; it deploys the custom runtime using that URL and configures the dispatcher.
4. Use `spinloop factory status` for combined hosted factory and runtime diagnostics.

If runtime deployment fails, bootstrap infrastructure remains available for diagnosis and retry, and the last good runtime metadata is preserved. If a later deployment needs a different immutable runtime identity, use a new runtime name or project rather than changing it in place. Existing durable DynamoDB and S3 state is retained by `factory destroy`.
