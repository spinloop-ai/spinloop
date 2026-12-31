# Spec Delta

## ADDED Requirements

### Requirement: Factory bootstrap provisions infrastructure

`spinloop factory bootstrap` SHALL provision the hosted factory API, durable state, and dispatcher infrastructure and SHALL print the API Function URL without requiring a recorded custom runtime deployment. It SHALL NOT invoke the custom runtime or mark work items complete.

#### Scenario: Bootstrap precedes runtime deployment
- **WHEN** the operator runs `spinloop factory bootstrap` with an AgentCore configuration and no recorded runtime metadata
- **THEN** the infrastructure is provisioned and the Function URL is printed without invoking the custom runtime

#### Scenario: Bootstrap does not execute work
- **WHEN** bootstrap completes with an AgentCore configuration
- **THEN** no runtime invocation or item completion occurs

### Requirement: AgentCore admission and synchronous dispatch

Hosted AgentCore admission SHALL commit the complete attempt and running async outbox row before acknowledgement. The AgentCore pipe target SHALL invoke its Lambda synchronously so dispatcher failures reach retry or the encrypted DLQ.

#### Scenario: Admission precedes the pipe delivery
- **WHEN** a hosted AgentCore item is admitted
- **THEN** the complete attempt and running async row are durable before the write is acknowledged and the pipe delivers that row

#### Scenario: Dispatcher failure is not acknowledged
- **WHEN** the dispatcher cannot complete its invocation handoff
- **THEN** the synchronous Lambda failure returns to the pipe for retry or DLQ

### Requirement: AgentCore destroy fences new work

While AgentCore drain is active, a namespace drain marker SHALL conditionally refuse new hosted attempt admission and new abort requests. Drain-owned abort transitions SHALL remain allowed. A successful AgentCore `factory deploy` SHALL clear the marker; bootstrap and failed deployments SHALL NOT clear it.

#### Scenario: Admission cannot cross the drain fence
- **WHEN** a hosted attempt or workflow admission races the drain marker
- **THEN** its conditional transaction fails and no new attempt is committed

#### Scenario: New abort request is fenced
- **WHEN** an ordinary API abort races the drain marker
- **THEN** it is refused while drain-owned exact-session transitions remain allowed

#### Scenario: Residual abort controls are drained
- **WHEN** a confirmed AgentCore stop leaves an abort marker or non-done control row
- **THEN** drain finishes the matching control cleanup and requires a clean final scan

### Requirement: Hosted deployment uses one resolved runtime contract

AgentCore deploy SHALL apply explicit model, instruction and invocation-limit overrides, then resolve omitted workspace/log destinations and the recorded model from validated runtime metadata before validation, staging and CDK argument generation. Staged YAML, runtime metadata and dispatcher configuration SHALL agree. Hosted DynamoDB state SHALL use the factory stack region; cross-region runtime records SHALL be refused.

#### Scenario: Deployment flags reach the staged API
- **WHEN** the operator supplies model or invocation-limit flags during AgentCore deploy
- **THEN** the runtime deployment and staged hosted configuration use those same values

#### Scenario: Omitted destinations inherit a validated record
- **WHEN** an existing runtime record supplies an omitted workspace or log destination
- **THEN** validation, staged YAML and CDK inputs use the recorded destination instead of rejecting or substituting a different one

## MODIFIED Requirements

### Requirement: The stack provisions shared state and execution

The factory stack SHALL create the missing DynamoDB table, outbox and stream, S3 log bucket, API Lambda and Function URL, selected dispatch compute (Fargate or AgentCore), an internal AgentCore recovery Lambda, EventBridge Pipe, scoped roles and bounded-retention log groups. It SHALL NOT create EC2 instances, environments or AMI bakes, or replace incompatible existing resources.

#### Scenario: Missing state resources are created
- **WHEN** the named table and log bucket do not exist at deploy time
- **THEN** the stack creates them with the required shape and grants each component only the access it needs

#### Scenario: An incompatible existing table is refused
- **WHEN** the named table exists without the required `ns`/`k` key shape
- **THEN** deployment fails naming the table and the required shape, without replacing it

#### Scenario: AgentCore dispatch compute is provisioned
- **WHEN** the operator deploys with `dispatch: agentcore`
- **THEN** the stack provisions the AgentCore dispatcher, its scoped invoke/stop permissions and the internal recovery function without requiring a Fargate supervisor

#### Scenario: Recovery evidence remains on the factory role
- **WHEN** the AgentCore stack is synthesized
- **THEN** the dispatcher receives only the exact recovery-function invoke grant and no S3 or Secrets Manager read grant, while the recovery function shares the factory API role

### Requirement: Hosted credentials use secret references

The API token and, for Fargate, supervisor environment SHALL use namespace-scoped Secrets Manager objects; CDK SHALL receive only ARNs with exact read grants. AgentCore bootstrap SHALL NOT create an unused supervisor secret. Secret values SHALL NOT enter the staged ZIP or template. Pre-CDK failures SHALL roll back only new secrets; after CDK deploy starts, secrets SHALL be retained for diagnosis and retry.

#### Scenario: A token cannot enter the template
- **WHEN** the factory is deployed with API, gateway and provider credentials
- **THEN** the complete synthesized template contains only secret ARNs and no credential values

#### Scenario: The harness cannot inherit supervisor credentials
- **WHEN** a Fargate supervisor launches its harness with AWS task-role and factory secret environment present
- **THEN** the child receives no AWS credential/metadata or factory secret/entrypoint variables and has EC2 metadata credential lookup disabled

#### Scenario: A failed CDK deploy preserves secrets
- **WHEN** CDK deploy is attempted but fails after new secret objects are created
- **THEN** those secrets remain available for diagnosis and retry because a partial stack may reference them

### Requirement: Hosted configuration is restricted

Hosted commands SHALL require `state.store: dynamodb`, `workspace.store: s3`, and `dispatch: fargate` or `agentcore`. `factory bootstrap` SHALL provision infrastructure without runtime metadata. `factory deploy` with `agentcore` SHALL require bootstrapped infrastructure and combine runtime and hosted deployment. Unsupported configuration SHALL fail before changes.

#### Scenario: A local dispatch is refused
- **WHEN** the operator deploys with bare or docker dispatch, or a local workspace store
- **THEN** the command fails naming `dispatch` and the accepted hosted backends `fargate` and `agentcore`, and creates nothing

#### Scenario: Bootstrap does not require runtime metadata
- **WHEN** the operator runs `factory bootstrap` with `dispatch: agentcore` and no recorded custom runtime deployment
- **THEN** bootstrap provisions the infrastructure and prints the Function URL without requiring runtime metadata

#### Scenario: Bootstrap preserves an existing runtime record
- **WHEN** the operator reruns infrastructure-only bootstrap after an AgentCore runtime is deployed
- **THEN** bootstrap preserves the validated runtime metadata and dispatcher identity without invoking the runtime or silently changing its factory API endpoint

#### Scenario: AgentCore deploy uses the bootstrapped API
- **WHEN** the operator runs `factory deploy` with `dispatch: agentcore` after bootstrap and with complete project, model, gateway, state, and workspace configuration
- **THEN** deploy combines custom runtime deployment with hosted factory deployment and configures the AgentCore dispatcher

#### Scenario: Missing runtime prerequisites are refused
- **WHEN** the configured Fargate runtime has no deployable task definition or required workspace store, or the AgentCore configuration lacks its project, model, gateway, durable attempt state, workspace, bootstrapped API, or required dispatcher prerequisites
- **THEN** the command fails naming the missing prerequisite and the fix, and creates nothing

#### Scenario: Existing runtime identity cannot change silently
- **WHEN** an existing recorded runtime has a different target, region, account, gateway, factory API endpoint, or workspace destination
- **THEN** deployment refuses the in-place change and names the required new runtime or migration path

### Requirement: Dispatch starts item supervisors

Outbox changes SHALL start the hosted dispatcher selected by `dispatch`: an ECS Fargate supervisor for `fargate` or an AgentCore dispatcher for `agentcore`. The pipe SHALL pass only the attempt ID and the dispatcher SHALL read the full durable row. The API Lambda SHALL NOT run the foreground loop or launch local subprocesses.

#### Scenario: One dispatch starts one supervisor
- **WHEN** an outbox record names an eligible item or step
- **THEN** the pipe starts an ECS Fargate supervisor and the API does not start a loop or local agent

#### Scenario: One AgentCore dispatch starts one dispatcher
- **WHEN** an outbox record names an eligible AgentCore attempt
- **THEN** the pipe starts one AgentCore dispatcher and the API does not start a loop or local agent

#### Scenario: A second attempt is refused by fencing
- **WHEN** another attempt holds the item's dispatch claim when a supervisor opens
- **THEN** the supervisor fails naming the holder and works no item

#### Scenario: Duplicate AgentCore delivery is fenced
- **WHEN** two dispatcher deliveries name the same AgentCore attempt
- **THEN** only the delivery that wins the conditional invocation claim calls `InvokeAgentRuntime`

#### Scenario: AgentCore abort control is dispatched
- **WHEN** a pending async abort-control row names an AgentCore attempt
- **THEN** the pipe starts the dispatcher for exact-session stop and durable confirmation

#### Scenario: A clean workflow step dispatches the next step
- **WHEN** a supervisor finishes a workflow step successfully
- **THEN** the next step's dispatch intent is committed with the step completion and runs with that step's effective input

#### Scenario: Hosted workflow logs retain every attempt
- **WHEN** a workflow step is aborted or retried and its step is pending again
- **THEN** the durable item log assembles the canonical log and all attempt-specific objects in step and attempt order, including the pending step's earlier output, with legacy fixed-key objects as fallback

#### Scenario: An interrupted supervisor preserves recovery information
- **WHEN** a supervisor is interrupted while an item is in flight
- **THEN** the durable record and outbox claim remain running with their session id and workflow step progress intact, no terminal completion is written, and the next opener applies the existing interrupted-item recovery rule

### Requirement: Destroying retains durable state

`spinloop factory destroy` SHALL quiesce the pipe, drain Fargate supervisors or invoke the AgentCore dispatcher's durable drain path, remove hosted compute, and delete deploy-time secrets only after successful or confirmed-absent cleanup. AgentCore draining SHALL use abort/control transitions without admitting a workflow successor. It SHALL NOT delete the shared custom runtime; it SHALL retain DynamoDB, S3 logs and workspace snapshots by default and name them in the plan.

#### Scenario: Destroy leaves the work behind
- **WHEN** the operator destroys a deployed factory with a populated namespace and log bucket
- **THEN** active tasks are drained, the hosted function and URL are removed, and the table, log bucket and workspace snapshots remain with their data intact

#### Scenario: An absent stack still permits cleanup retry
- **WHEN** a previous destroy left a pipe, tasks or deploy-time secrets behind and the stack is already absent
- **THEN** a later destroy retries pipe quiescence, ECS draining and secret deletion without running CDK destroy again

#### Scenario: AgentCore destroy drains through durable fencing
- **WHEN** the operator destroys a live AgentCore factory with active attempts
- **THEN** the dispatcher stops or fences those attempts through the normal abort/control path and does not admit the next workflow step before the stack is removed

#### Scenario: Work admitted during drain is retried
- **WHEN** a completion admits new AgentCore work after the drain's initial snapshot
- **THEN** the drain refuses success and requires a clean retry instead of removing the live backend with that work unquiesced
