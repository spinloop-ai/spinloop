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

## MODIFIED Requirements

### Requirement: The stack provisions shared state and execution

The factory stack SHALL create a missing DynamoDB table with string `ns` and `k` keys, its outbox and stream, a missing S3 log bucket, an API Lambda and Function URL, the dispatch compute selected by the configured backend (an ECS Fargate supervisor runtime for `fargate` or an AgentCore dispatcher for `agentcore`), an EventBridge Pipe, scoped execution roles and bounded-retention log groups. It SHALL NOT create EC2 instances, environments or AMI bakes, or replace incompatible existing resources.

#### Scenario: Missing state resources are created
- **WHEN** the named table and log bucket do not exist at deploy time
- **THEN** the stack creates them with the required shape and grants each component only the access it needs

#### Scenario: An incompatible existing table is refused
- **WHEN** the named table exists without the required `ns`/`k` key shape
- **THEN** deployment fails naming the table and the required shape, without replacing it

#### Scenario: AgentCore dispatch compute is provisioned
- **WHEN** the operator deploys with `dispatch: agentcore`
- **THEN** the stack provisions the AgentCore dispatcher and its scoped invoke/stop permissions without requiring a Fargate supervisor

### Requirement: Hosted configuration is restricted

Hosted commands SHALL require `state.store: dynamodb`, `workspace.store: s3`, and `dispatch: fargate` or `agentcore`. `factory bootstrap` SHALL provision infrastructure without runtime metadata. `factory deploy` with `agentcore` SHALL require bootstrapped infrastructure and combine runtime and hosted deployment. Unsupported configuration SHALL fail before changes.

#### Scenario: A local dispatch is refused
- **WHEN** the operator deploys with bare or docker dispatch, or a local workspace store
- **THEN** the command fails naming `dispatch` and the accepted hosted backends `fargate` and `agentcore`, and creates nothing

#### Scenario: Bootstrap does not require runtime metadata
- **WHEN** the operator runs `factory bootstrap` with `dispatch: agentcore` and no recorded custom runtime deployment
- **THEN** bootstrap provisions the infrastructure and prints the Function URL without requiring runtime metadata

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

#### Scenario: A clean workflow step dispatches the next step
- **WHEN** a supervisor finishes a workflow step successfully
- **THEN** the next step's dispatch intent is committed with the step completion and runs with that step's effective input

#### Scenario: Hosted workflow logs retain every attempt
- **WHEN** a workflow step is aborted or retried and its step is pending again
- **THEN** the durable item log assembles the canonical log and all attempt-specific objects in step and attempt order, including the pending step's earlier output, with legacy fixed-key objects as fallback

#### Scenario: An interrupted supervisor preserves recovery information
- **WHEN** a supervisor is interrupted while an item is in flight
- **THEN** the durable record and outbox claim remain running with their session id and workflow step progress intact, no terminal completion is written, and the next opener applies the existing interrupted-item recovery rule
