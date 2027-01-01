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

`factory bootstrap` provisions the hosted API, DynamoDB table/outbox/stream, S3 log bucket, dispatcher compute, networking, and scoped roles. It prints the Function URL and does not require `agentcore/spinloop-runtime.json` or invoke an agent. When an existing runtime record is present, bootstrap preserves and validates it so an infrastructure-only redeploy does not remove dispatcher permissions or change the runtime's factory API endpoint. This breaks the API URL/runtime metadata cycle.

`factory deploy` with `agentcore` requires that bootstrap phase, uses the printed Function URL as `--factory-api-url`, runs the existing custom Runtime V2 deployment flow, stages the resulting non-secret metadata, and configures the dispatcher. Fargate retains its existing deployment path. Keeping runtime deployment as a separate internal phase preserves its validation, metadata, and credential behavior instead of duplicating it.

### 2. Use a Lambda AgentCore dispatcher

Hosted admission materialises the complete attempt, claim, session, credential reference and running outbox row in one durable transaction before acknowledging the write. The EventBridge Pipe targets a Lambda entrypoint in the factory binary and admits that running async row. The dispatcher receives only the attempt ID, opens the durable attempt store, reads the full row, conditionally claims the invocation, and calls the existing AgentCore invocation path with the recorded ARN, region, target, and secret references. The API Lambda remains responsible for work-list and attempt API routes, not foreground execution. Dispatcher failures are returned synchronously to the Pipe so retry and encrypted-DLQ behaviour remain effective.

The invocation-claim and runtime-call portion of `agentcoreLauncher` is an outcome-aware reusable service shared by the foreground worklist and hosted dispatcher. This avoids maintaining two different fencing implementations while preserving the foreground watch behaviour and allowing hosted failures to propagate. Lambda fits the asynchronous `202` invocation model; its timeout covers the bounded invocation and lease-renewal window. Hosted workflow chaining and exact-session abort use the same durable attempt transitions rather than Fargate task ownership.

Expiry recovery is a separate internal Lambda invoked synchronously by the dispatcher with only attempt, claim and revision identity. It shares the factory API role, reads the exact final S3 transcript, derives the attempt credential, conditionally commits completion/workspace promotion and replays hosted workflow admission. The dispatcher has no S3 or Secrets Manager read permission. A recovery failure is returned to the Pipe; it is not converted into an expiry failure or a remote stop. The same recovery boundary finishes a missing deterministic workflow child after a lost terminal response, and every response is checked against a fresh attempt revision and stop state before acknowledgement.

### 3. Stage metadata, not projects or credentials

AgentCore deployment stages the sanitized, resolved `factory.yaml`, items, workflows, and `agentcore/spinloop-runtime.json` metadata under `/var/task/config/`. Explicit runtime flags and recorded destination/model fallbacks are applied before validation and staging, while unknown YAML fields are retained and credentials are redacted. The staged configuration therefore matches the runtime deployment and CDK inputs. The deployment does not stage the AgentCore project directory, AWS credentials, gateway tokens, factory tokens, or secret values. The dispatcher receives only secret ARNs, the public factory API URL and the exact internal recovery-function ARN through its runtime environment.

### 4. Consolidate the command family

`factory init <project-name>` uses the existing named-project creation and configuration scaffold, including PR #384's `--overwrite` behaviour and protection of deployed AWS resources. `factory bootstrap` owns infrastructure provisioning. `factory deploy` owns combined runtime and hosted-factory deployment. `factory status` combines hosted factory diagnostics with the existing runtime status report. `factory destroy` validates the live backend before disabling the pipe, then drains every identified backend: Fargate tasks through the existing drain, or AgentCore attempts through the dispatcher's durable abort/control path. AgentCore draining writes a namespace fence, guards hosted admissions and new abort requests with conditional absence checks, re-reads each abort, drains residual abort controls, and performs final attempt/control scans. Drain-owned transitions use a private context; a successful AgentCore deploy clears the fence, while bootstrap and failed deploys leave it in place. It retains durable-state retention behavior and does not silently delete a shared custom runtime.

The top-level `runtime` command registration and its init/deploy/status entrypoints are removed. There are no compatibility aliases. Existing implementation functions are reused or moved behind the factory commands rather than rewritten.

## Risks / Trade-offs

- **Deployment ordering → bootstrap phase:** bootstrap provisions the API URL before runtime deployment, while deploy consumes it and stages runtime metadata.
- **Duplicate invocation → conditional claim:** the dispatcher and foreground path share the same atomic invocation transition; duplicate pipe deliveries cannot invoke twice.
- **Credential exposure → secret references only:** staged files, CDK templates, subprocess arguments, logs, and invocation payloads are checked for raw credentials.
- **Lambda duration → bounded operations and compute fallback:** dispatcher AWS calls have explicit deadlines and a timeout covering invocation-call renewal; a Fargate dispatcher can be selected later without changing durable state semantics.
- **Runtime endpoint immutability → explicit migration:** an existing runtime with a different factory API endpoint or other immutable identity is refused rather than silently redeployed in place.
- **Recovery scope → #362 remains follow-up:** initial dispatch retains failed records in the DLQ and preserves durable attempt state for the later reconciler.

## Migration Plan

1. Run `spinloop factory init myproject` to create the named AgentCore project and factory configuration.
2. Run `spinloop factory bootstrap` with a reviewed plan; record the printed Function URL.
3. Run `spinloop factory deploy` with `dispatch: agentcore`; it deploys the custom runtime using that URL and configures the dispatcher.
4. Use `spinloop factory status` for combined hosted factory and runtime diagnostics.

If runtime deployment fails, bootstrap infrastructure remains available for diagnosis and retry, and the last good runtime metadata is preserved. If a later deployment needs a different immutable runtime identity, use a new runtime name or project rather than changing it in place. Existing durable DynamoDB and S3 state is retained by `factory destroy`.
