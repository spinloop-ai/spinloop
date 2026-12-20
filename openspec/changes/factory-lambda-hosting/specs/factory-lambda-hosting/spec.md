# Spec Delta

## Purpose

Hosts the factory API on AWS Lambda and dispatches items to ECS Fargate supervisors, with durable DynamoDB state and CLI lifecycle management.

## ADDED Requirements

### Requirement: Deploying the factory to AWS

`spinloop factory deploy` SHALL stage a custom-runtime API binary, its configuration, items and workflows, and deploy the factory stack through the existing version-matched deployment path. It SHALL print the API Function URL and shared-state address on success.

#### Scenario: A successful deploy yields a hosted factory
- **WHEN** the operator runs `spinloop factory deploy` with a valid hosted configuration and confirms the plan
- **THEN** the API is deployed with the configuration staged and the output names its Function URL and DynamoDB namespace

#### Scenario: A missing hosted configuration fails before deployment
- **WHEN** the operator runs deploy without a readable factory configuration or with no items file
- **THEN** the command fails naming the missing input and creates no resources

### Requirement: The deploy plan precedes changes

Before building or deploying, the command SHALL print the target account and region, the resources to be created or updated, and a qualitative cost caveat. `--dry-run` SHALL print the plan without changing anything; `--yes` SHALL satisfy confirmation non-interactively.

#### Scenario: Dry run changes nothing
- **WHEN** the operator runs `spinloop factory deploy --dry-run`
- **THEN** the plan is printed and no build, deployment or AWS-mutating command runs

#### Scenario: Declining stops the deploy
- **WHEN** the plan is shown and the operator does not explicitly confirm
- **THEN** the command exits without creating or updating resources

### Requirement: The function ZIP carries configuration, never secrets

The ZIP SHALL contain the API binary, factory configuration, items and workflows, and any sanitized runtime metadata needed by the selected backend under `/var/task/config/`. It SHALL NOT contain factory or gateway tokens, AWS credentials or other secret values.

#### Scenario: The ZIP carries configuration but no token
- **WHEN** the operator deploys with tokens supplied through the environment
- **THEN** the ZIP carries the configuration files and binary, and neither token value appears in it

### Requirement: The stack provisions shared state and execution

The factory stack SHALL create a missing DynamoDB table with string `ns` and `k` keys, its outbox and stream, a missing S3 log bucket, an API Lambda and Function URL, an ECS Fargate supervisor runtime, an EventBridge Pipe, scoped execution roles and bounded-retention log groups. It SHALL NOT create EC2 instances, environments or AMI bakes, or replace incompatible existing resources.

#### Scenario: Missing state resources are created
- **WHEN** the named table and log bucket do not exist at deploy time
- **THEN** the stack creates them with the required shape and grants each component only the access it needs

#### Scenario: An incompatible existing table is refused
- **WHEN** the named table exists without the required `ns`/`k` key shape
- **THEN** deployment fails naming the table and the required shape, without replacing it

### Requirement: Hosted configuration is restricted

Hosted deployment SHALL require `state.store: dynamodb`, `workspace.store: s3`, and a container dispatch/runtime configuration. It SHALL refuse file state, bare dispatch, a local workspace store, or missing runtime prerequisites before making changes. It SHALL NOT require AgentCore.

#### Scenario: A local dispatch is refused
- **WHEN** the operator deploys with bare dispatch or a local workspace store
- **THEN** the command fails naming the field and the hosted requirement, and creates nothing

#### Scenario: Missing runtime prerequisites are refused
- **WHEN** the configured container runtime has no deployable task definition or required workspace store
- **THEN** the command fails naming the missing prerequisite and the fix, and creates nothing

### Requirement: The API uses durable state

The hosted API SHALL authenticate the factory bearer token and serve work-list list, log, add, abort, retry and priority operations from DynamoDB and S3. It SHALL write each item or state change and its outbox record in one transaction, and SHALL return `202 Accepted` for an accepted dispatch without implying agent completion.

#### Scenario: An accepted add is durable before it is acknowledged
- **WHEN** a caller adds an item through the hosted API
- **THEN** the item and outbox record are committed together and the caller receives `202 Accepted`

#### Scenario: A request without the factory token is refused
- **WHEN** a caller requests a work-list operation without the factory bearer token
- **THEN** the request is refused `401` and no state is opened or changed

### Requirement: Dispatch starts item supervisors

DynamoDB outbox changes SHALL flow through DynamoDB Streams and an EventBridge Pipe to start an ECS Fargate supervisor for the item or workflow step. Each supervisor SHALL own harness stdout/stderr and conditional state updates. The API Lambda SHALL NOT run the foreground loop or launch local subprocesses.

#### Scenario: One dispatch starts one supervisor
- **WHEN** an outbox record names an eligible item or step
- **THEN** the pipe starts an ECS Fargate supervisor and the API does not start a loop or local agent

#### Scenario: A second writer is refused by the lease
- **WHEN** another factory holds the namespace lease when a supervisor opens
- **THEN** the supervisor fails naming the holder and works no item

#### Scenario: An interrupted supervisor preserves recovery information
- **WHEN** a supervisor is interrupted while an item is in flight
- **THEN** the durable record retains its session id and the next opener applies the existing interrupted-item recovery rule

### Requirement: The Function URL authenticates callers

The Function URL SHALL use no Function URL authorisation of its own; the factory bearer token SHALL be the only caller gate. It SHALL serve health and the durable work-list operations, and SHALL answer an unknown path with `404` naming the served paths.

#### Scenario: An unknown path is named
- **WHEN** a caller requests an unserved path with a valid token
- **THEN** the response is `404` naming the health and work-list paths

### Requirement: Status reads the deployment live

`spinloop factory status` SHALL print the deployed Function URL, stack state, function and log-group diagnostics, and the configured table, namespace and log bucket. It SHALL NOT print any token or secret value.

#### Scenario: A deployed factory is reported
- **WHEN** the operator runs `spinloop factory status` after a successful deploy
- **THEN** the output names the live URL and diagnostics and the shared-state location, with no token value

### Requirement: Destroying retains durable state

`spinloop factory destroy` SHALL remove the hosted function, Function URL and other compute resources, but SHALL retain the DynamoDB table and S3 log bucket by default. Its plan SHALL name the resources retained so teardown cannot silently erase the backlog, records, abort asks or kept logs.

#### Scenario: Destroy leaves the work behind
- **WHEN** the operator destroys a deployed factory with a populated namespace and log bucket
- **THEN** the hosted function and URL are removed, and the table and bucket remain with their data intact
