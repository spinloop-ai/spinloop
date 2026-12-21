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

### Requirement: Hosted execution uses private networking and a durable dispatch DLQ

Fargate supervisors SHALL use private subnets with public IP assignment disabled. The EventBridge Pipe SHALL send failed records to an encrypted SQS DLQ, use automatic partial-batch bisection, and expire records before DynamoDB Streams retention ends.

#### Scenario: A failed dispatch is retained for diagnosis
- **WHEN** the ECS target repeatedly fails or a record exceeds the pipe age bound
- **THEN** the record is sent to the encrypted DLQ rather than silently discarded

### Requirement: Hosted credentials use secret references

The API token and supervisor environment SHALL be stored in namespace-scoped Secrets Manager objects. CDK SHALL receive only their ARNs, and the API and supervisor execution roles SHALL have `secretsmanager:GetSecretValue` grants on exactly those objects. Secret values SHALL NOT appear in the staged ZIP or synthesized template.

#### Scenario: A token cannot enter the template
- **WHEN** the factory is deployed with API, gateway and provider credentials
- **THEN** the complete synthesized template contains only secret ARNs and no credential values

### Requirement: Retained state is adopted

Before deployment, the CLI SHALL describe an existing table and log bucket.
Compatible resources SHALL be imported with their live stream and name; an
incompatible key shape, inactive table or incompatible stream SHALL be refused
without replacing it. A fresh deploy SHALL require `--adopt-existing` for
unrelated pre-existing resources; a redeploy SHALL check identities against
the existing stack's live outputs.

#### Scenario: Retained resources are reused
- **WHEN** a compatible table and log bucket remain after destroy
- **THEN** redeploy imports them and preserves their backlog and logs

#### Scenario: Unrelated existing resources need explicit adoption
- **WHEN** a fresh deploy finds compatible but unowned table or bucket resources
- **THEN** deployment refuses them unless `--adopt-existing` is supplied

### Requirement: Fresh adoption validates resource security

Fresh explicit adoption SHALL refuse a log bucket with customer-managed KMS
encryption or without S3-managed AES256 encryption, all four public-access
block settings, or a bucket-policy Deny for `aws:SecureTransport=false`. A
DynamoDB table using a customer-managed KMS key SHALL require the operator to
supply the corresponding hosted-role grants.

#### Scenario: An insecure retained log bucket is refused
- **WHEN** a fresh adoption finds a KMS-encrypted or publicly accessible log bucket without the required encryption and SSL-deny policy
- **THEN** deployment fails with the security fix and does not import the bucket

#### Scenario: A DynamoDB customer-managed key needs operator grants
- **WHEN** fresh adoption finds a table encrypted by a customer-managed KMS key
- **THEN** deployment requires the operator to grant the hosted roles access to that key

### Requirement: Hosted configuration is restricted

Hosted deployment SHALL require `state.store: dynamodb`, `workspace.store: s3`, and `dispatch: fargate`. It SHALL refuse file state, any other dispatch value, a local workspace store, or missing runtime prerequisites before making changes.

#### Scenario: A local dispatch is refused
- **WHEN** the operator deploys with bare, docker or agentcore dispatch, or a local workspace store
- **THEN** the command fails naming `dispatch` and the accepted hosted backend `fargate`, and creates nothing

#### Scenario: Missing runtime prerequisites are refused
- **WHEN** the configured Fargate runtime has no deployable task definition or required workspace store
- **THEN** the command fails naming the missing prerequisite and the fix, and creates nothing

### Requirement: The API uses durable state

The hosted API SHALL authenticate the factory bearer token and serve work-list list, log, add, abort, retry and priority operations from DynamoDB and S3. It SHALL write each item or state change and its outbox record in one transaction, and SHALL return `202 Accepted` for an accepted dispatch without implying agent completion.

#### Scenario: An accepted add is durable before it is acknowledged
- **WHEN** a caller adds an item through the hosted API
- **THEN** the item and outbox record are committed together and the caller receives `202 Accepted`

#### Scenario: A fresh namespace imports the staged backlog once
- **WHEN** the hosted API starts over a table with no staged item rows
- **THEN** missing item and dispatch rows are committed conditionally, and a later cold start does not rewrite them

#### Scenario: A request without the factory token is refused
- **WHEN** a caller requests a work-list operation without the factory bearer token
- **THEN** the request is refused `401` and no state is opened or changed

#### Scenario: An unauthenticated cold start cannot initialise state
- **WHEN** the first invocation has no valid bearer token
- **THEN** no DynamoDB or S3 call, probe, backlog seed or supervisor launch occurs

### Requirement: Dispatch starts item supervisors

DynamoDB outbox changes SHALL flow through DynamoDB Streams and an EventBridge Pipe to start an ECS Fargate supervisor for the item or workflow step. The pipe SHALL pass only the attempt ID and the supervisor SHALL read the full durable row from DynamoDB. Each supervisor SHALL own harness stdout/stderr, S3 workspace mirror-in/sync-back and conditional state updates. The API Lambda SHALL NOT run the foreground loop or launch local subprocesses.

#### Scenario: One dispatch starts one supervisor
- **WHEN** an outbox record names an eligible item or step
- **THEN** the pipe starts an ECS Fargate supervisor and the API does not start a loop or local agent

#### Scenario: A second attempt is refused by fencing
- **WHEN** another attempt holds the item's dispatch claim when a supervisor opens
- **THEN** the supervisor fails naming the holder and works no item

#### Scenario: A clean workflow step dispatches the next step
- **WHEN** a supervisor finishes a workflow step successfully
- **THEN** the next step's dispatch intent is committed with the step completion and runs with that step's effective input

#### Scenario: An interrupted supervisor preserves recovery information
- **WHEN** a supervisor is interrupted while an item is in flight
- **THEN** the durable record retains its session id and the next opener applies the existing interrupted-item recovery rule

### Requirement: Hosted supervisors fence attempts

A hosted supervisor SHALL record its ECS task ARN in the dispatch intent before
starting the harness. An abort intent SHALL carry the target attempt and task
ARN. The item record SHALL carry the active attempt identity. State claim and
completion SHALL be conditional on both that identity and the attempt's outbox
claim, so a duplicate delivery, a distinct concurrent attempt or a late
completion cannot start or overwrite work twice.

#### Scenario: Duplicate delivery does not run the harness twice
- **WHEN** two supervisors receive the same pending dispatch intent
- **THEN** only the attempt that wins the conditional claim executes the harness

#### Scenario: An abort fences the original attempt
- **WHEN** an abort stops the target ECS task and marks its dispatch aborted
- **THEN** a late completion cannot overwrite the item's backlog state

### Requirement: The Function URL authenticates callers

The Function URL SHALL use no Function URL authorisation of its own and SHALL use response streaming; the factory bearer token SHALL be the only caller gate. It SHALL serve health and the durable work-list operations, and SHALL answer an unknown path with `404` naming the served paths. Durable-state initialisation SHALL occur only after bearer authentication.

#### Scenario: An unknown path is named
- **WHEN** a caller requests an unserved path with a valid token
- **THEN** the response is `404` naming the health and work-list paths

### Requirement: Status reads the deployment live

`spinloop factory status` SHALL print the deployed Function URL, stack state, function and log-group diagnostics, and the configured table, namespace and log bucket. It SHALL NOT print any token or secret value.

#### Scenario: A deployed factory is reported
- **WHEN** the operator runs `spinloop factory status` after a successful deploy
- **THEN** the output names the live URL and diagnostics and the shared-state location, with no token value

### Requirement: Destroying retains durable state

`spinloop factory destroy` SHALL stop the dispatch pipe and wait for it to stop before draining active Fargate supervisors, remove the hosted function, Function URL and other compute resources, and remove deploy-time secrets only after a successful stack destroy. It SHALL retain the DynamoDB table, S3 log bucket and workspace snapshots by default. Its plan SHALL name the resources retained so teardown cannot silently erase the backlog, records, abort asks, workspaces or kept logs.

#### Scenario: Destroy leaves the work behind
- **WHEN** the operator destroys a deployed factory with a populated namespace and log bucket
- **THEN** active tasks are drained, the hosted function and URL are removed, and the table, log bucket and workspace snapshots remain with their data intact
