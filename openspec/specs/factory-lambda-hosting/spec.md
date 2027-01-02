# factory-lambda-hosting Specification

## Purpose

Hosts the factory API on AWS Lambda and dispatches items to ECS Fargate supervisors, with durable DynamoDB state and CLI lifecycle management.

## Requirements

### Requirement: Deploying the factory to AWS

`spinloop factory deploy` SHALL stage a custom-runtime API binary, its configuration, items and workflows, and deploy the factory stack through the existing version-matched deployment path. It SHALL print the API Function URL and shared-state address on success. The gateway URL SHALL NOT contain userinfo, a query string or a fragment, so credential-bearing parameters cannot enter plans, assets or templates.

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

### Requirement: Hosted execution uses private networking and a durable dispatch DLQ

Fargate supervisors SHALL use private subnets with public IP assignment disabled. The EventBridge Pipe SHALL send failed records to an encrypted SQS DLQ, use automatic partial-batch bisection, and expire records before DynamoDB Streams retention ends.

#### Scenario: A failed dispatch is retained for diagnosis
- **WHEN** the ECS target repeatedly fails or a record exceeds the pipe age bound
- **THEN** the record is sent to the encrypted DLQ rather than silently discarded

### Requirement: Hosted credentials use secret references

The API token and, for Fargate, supervisor environment SHALL use
namespace-scoped Secrets Manager objects; CDK SHALL receive only ARNs with exact
read grants. The supervisor's gateway credential SHALL be staged and read as
`SPINLOOP_GATEWAY_API_TOKEN`, with `OPENAI_API_KEY` as the fallback when that
variable is absent. `SPINLOOP_FACTORY_GATEWAY_TOKEN` SHALL NOT be used. AgentCore
bootstrap SHALL NOT create an unused supervisor secret. Secret values SHALL NOT
enter the staged ZIP or template. Pre-CDK failures SHALL roll back only new
secrets; after CDK deploy starts, secrets SHALL be retained for diagnosis and
retry.

#### Scenario: A token cannot enter the template

- **WHEN** the factory is deployed with API, gateway and provider credentials
- **THEN** the complete synthesized template contains only secret ARNs and no credential values

#### Scenario: The harness cannot inherit supervisor credentials

- **WHEN** a Fargate supervisor launches its harness with AWS task-role, factory secret environment, and `SPINLOOP_GATEWAY_API_TOKEN` present
- **THEN** the child receives no AWS credential/metadata, factory secret/entrypoint variables, or `SPINLOOP_GATEWAY_API_TOKEN`, and has EC2 metadata credential lookup disabled

#### Scenario: The supervisor uses the gateway fallback

- **WHEN** a Fargate supervisor starts with `SPINLOOP_GATEWAY_API_TOKEN` absent and `OPENAI_API_KEY` set
- **THEN** the supervisor uses the `OPENAI_API_KEY` value as its gateway credential

#### Scenario: A failed CDK deploy preserves secrets

- **WHEN** CDK deploy is attempted but fails after new secret objects are created
- **THEN** those secrets remain available for diagnosis and retry because a partial stack may reference them

### Requirement: Retained state is adopted

Before deployment, the CLI SHALL describe existing state resources. Fresh
explicit adoption SHALL import compatible resources with live identities and
refuse incompatible shapes. Fresh deploys, including dry-runs, SHALL require
`--adopt-existing` for unrelated resources. Ordinary redeploys SHALL check live
outputs and update managed resources without import flags.

#### Scenario: Retained resources are reused
- **WHEN** a compatible table and log bucket remain after destroy
- **THEN** redeploy imports them and preserves their backlog and logs

#### Scenario: Unrelated existing resources need explicit adoption
- **WHEN** a fresh deploy finds compatible but unowned table or bucket resources
- **THEN** deployment refuses them unless `--adopt-existing` is supplied

#### Scenario: A fresh dry-run cannot bypass adoption
- **WHEN** a fresh dry-run finds pre-existing state resources without `--adopt-existing`
- **THEN** it refuses with the same adoption error and prints no import plan

#### Scenario: An ordinary redeploy updates in place
- **WHEN** the factory stack is already deployed and its table or bucket exists
- **THEN** CDK receives no fresh-adoption import flags and the plan says the managed resources will be updated in place

### Requirement: Fresh adoption validates resource security

Fresh explicit adoption SHALL refuse a log bucket with customer-managed KMS
encryption or without S3-managed AES256 encryption, all four public-access
block settings, or without a bucket-policy Deny for `aws:SecureTransport=false`
that covers the S3 object actions and object ARNs used by the hosted log store.
A DynamoDB table using a customer-managed KMS key SHALL require the operator to
supply the corresponding hosted-role grants.

#### Scenario: An insecure retained log bucket is refused
- **WHEN** a fresh adoption finds a KMS-encrypted or publicly accessible log bucket without the required encryption and SSL-deny policy
- **THEN** deployment fails with the security fix and does not import the bucket

#### Scenario: An unrelated SSL-deny action is refused
- **WHEN** fresh adoption finds a Deny for `aws:SecureTransport=false` with an unrelated S3 action or only the bucket ARN
- **THEN** deployment refuses it because object reads and writes remain unprotected

#### Scenario: A DynamoDB customer-managed key needs operator grants
- **WHEN** fresh adoption finds a table encrypted by a customer-managed KMS key
- **THEN** deployment requires the operator to grant the hosted roles access to that key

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

### Requirement: The API uses durable state

The hosted API SHALL authenticate the factory bearer token and serve work-list list, log, add, remove, abort, retry and priority operations from DynamoDB and S3. It SHALL write each item or state change and its outbox record or removal fence in one transaction, and SHALL return `202 Accepted` for an accepted mutation without implying agent completion.

#### Scenario: An accepted add is durable before it is acknowledged
- **WHEN** a caller adds an item through the hosted API
- **THEN** the item and outbox record are committed together and the caller receives `202 Accepted`

#### Scenario: A hosted removal is durable and fenced
- **WHEN** a caller removes a backlog, done or failed item through the hosted API
- **THEN** the item leaves the durable work list, its record and kept output follow the foreground removal contract, a durable removal fence is committed, and the caller receives `202 Accepted`

#### Scenario: A running item cannot be removed
- **WHEN** a caller removes an item whose hosted attempt is running
- **THEN** the API refuses `409` naming the abort that goes first and changes no state

#### Scenario: A missing hosted item cannot be removed
- **WHEN** a caller removes an id absent from the durable work list
- **THEN** the API refuses `404` naming the id and changes no state

#### Scenario: A late dispatch cannot revive a removed item
- **WHEN** a stream or pipe event for an attempt is delivered after its item was removed
- **THEN** the supervisor does not start a harness and the removal fence remains authoritative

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

DynamoDB outbox changes SHALL flow through DynamoDB Streams and an EventBridge Pipe to start the selected ECS Fargate or AgentCore dispatcher. The pipe SHALL pass only the attempt ID; each dispatcher SHALL read the full durable row. Fargate supervisors SHALL own the step's agent or shell output, workspace mirror-in/sync-back and conditional state updates. The API Lambda SHALL NOT run the foreground loop or launch local subprocesses.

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

#### Scenario: A shell workflow step runs in its supervisor
- **WHEN** an outbox record names a workflow step carrying multiline `run`
- **THEN** the Fargate supervisor executes the commands with the S3 workspace contract and keeps their output

#### Scenario: An agent launch cannot hide a shell behind an exec wrapper
- **WHEN** a durable agent launch uses `env`, another exec wrapper, or a busybox applet to reach a shell interpreter
- **THEN** the supervisor refuses the ambiguous command instead of selecting the credential-bearing harness environment

#### Scenario: Hosted workflow logs retain every attempt
- **WHEN** a workflow step is aborted or retried and its step is pending again
- **THEN** the durable item log assembles the canonical log and all attempt-specific objects in step and attempt order, including the pending step's earlier output, with legacy fixed-key objects as fallback

#### Scenario: An interrupted supervisor preserves recovery information
- **WHEN** a supervisor is interrupted while an item is in flight
- **THEN** the durable record and outbox claim remain running with their session id and workflow step progress intact, no terminal completion is written, and the next opener applies the existing interrupted-item recovery rule

### Requirement: Hosted supervisors fence attempts

A hosted supervisor SHALL record its ECS task ARN in the dispatch intent before
starting the harness or shell command. An abort intent SHALL carry the target attempt and task
ARN. The item record SHALL carry the active attempt identity. State claim and
completion SHALL be conditional on both that identity and the attempt's outbox
claim, so a duplicate delivery, a distinct concurrent attempt or a late
completion cannot start or overwrite work twice.

#### Scenario: Duplicate delivery does not run the harness twice
- **WHEN** two supervisors receive the same pending dispatch intent
- **THEN** only the attempt that wins the conditional claim executes the agent or shell step

#### Scenario: A duplicate shell delivery does not repeat commands
- **WHEN** two supervisors receive the same pending `run` step intent
- **THEN** only the winning attempt executes the commands, and the other performs no workspace or command side effects

#### Scenario: An abort fences the original attempt
- **WHEN** an abort stops the target ECS task and `DescribeTasks` observes `STOPPED` before its dispatch is marked aborted
- **THEN** a late completion cannot overwrite the item's backlog state

#### Scenario: An ambiguous abort is refused without losing recovery
- **WHEN** another non-terminal dispatch exists for the item
- **THEN** the API refuses a new abort before changing its record, marker or outbox, and the supervisor does not stop a task, consume the marker or create a replacement behind the other attempt

#### Scenario: A legacy ambiguous abort remains retryable
- **WHEN** an already-written abort finds another running dispatch
- **THEN** the target is fenced and the control intent and marker remain pending for later recovery, without stopping or requeueing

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

### Requirement: Hosted deployment stages context configuration and assets
`spinloop factory deploy` SHALL stage `context.yaml` and the context assets required by hosted workflows under sanitized configuration or an immutable shared artifact store, and SHALL make them available to the hosted API, Fargate supervisors and AgentCore dispatcher. Hosted execution SHALL NOT rely on the operator's machine-local Git cache.

#### Scenario: Context configuration is staged
- **WHEN** hosted deployment uses a workflow with selected context
- **THEN** context.yaml and the required context assets are staged for the API and supervisors

#### Scenario: A missing context source stops deployment
- **WHEN** a required context asset cannot be staged or fetched
- **THEN** deployment fails before runtime deployment, workspace/log probes, secret creation or CDK changes, naming the context ID and source

#### Scenario: A staging input or binary is invalid
- **WHEN** an input is a dangling or non-regular link, an existing runtime metadata record is invalid, or the bootstrap binary cannot be prepared
- **THEN** deployment fails before runtime deployment, probes, secret creation or CDK changes

#### Scenario: A cold hosted start needs no local Git cache
- **WHEN** a hosted supervisor starts on a fresh host without the operator's Git cache
- **THEN** it uses the staged or immutable remote context source

### Requirement: Hosted deployment stages resolved qualified workflows
`spinloop factory deploy` SHALL stage a sanitized resolved-workflow sidecar for each qualified item or default workflow reachable from the authored backlog. Hosted loading SHALL overlay it on the authored local workflows and use a staged resolver that never falls back to Git. A qualified reference missing from the sidecar SHALL fail closed with redeployment guidance.

#### Scenario: A qualified workflow is staged without authored local YAML
- **WHEN** a hosted item or default names a qualified repository workflow and no local workflows file exists
- **THEN** the resolved definition is staged and available to the hosted API, supervisors and dispatcher

#### Scenario: An unused qualified-looking YAML entry is present
- **WHEN** a workflows file contains a qualified-looking entry that no item or default references
- **THEN** that entry is not staged in the resolved-workflow sidecar

#### Scenario: A late qualified reference is absent from the sidecar
- **WHEN** durable state later encounters a qualified workflow not present in the staged sidecar
- **THEN** admission fails rather than creating a machine-local Git cache or fetching the repository

#### Scenario: A deploy plan is dry-run or declined
- **WHEN** a plan contains a qualified repository workflow
- **THEN** planning and declining do not resolve it or write a machine-local Git cache

### Requirement: Hosted workflow resolution never trusts authored qualified entries
Hosted loading SHALL exclude authored qualified keys from the local definition map and SHALL consult the staged resolver for every qualified reference, including defaults and late durable references. Equivalent aliases SHALL carry identical definitions; conflicting aliases SHALL fail closed.

#### Scenario: An unused authored qualified key is present
- **WHEN** a later durable item names a qualified key omitted from the sidecar
- **THEN** the authored definition is not used and admission fails with redeployment guidance

#### Scenario: A qualified default has an authored key
- **WHEN** the default names a qualified repository workflow
- **THEN** the resolver supplies the definition rather than trusting the authored key

#### Scenario: A qualified default and item use different repositories
- **WHEN** an item workflow is resolved before a distinct qualified default workflow
- **THEN** the item definition remains in the effective map and staged sidecar

#### Scenario: Equivalent staged aliases disagree
- **WHEN** short, host-qualified, HTTPS, or SSH forms name the same workflow with different definitions
- **THEN** staged resolution fails closed

#### Scenario: Aliases use different hosts or host casing
- **WHEN** non-GitHub hosts or differently cased GitHub hosts are accepted as aliases
- **THEN** their canonical repository identities are preserved or normalized without rewriting one host to another

### Requirement: Hosted AgentCore dispatch uses staged context without probing

The hosted AgentCore dispatcher SHALL reattach process-local staged assets to the recorded effective launch before creating an attempt context bundle. It SHALL NOT fall back to Git or open the log-mirror probe. Its only workspace S3 permission for this delivery SHALL be `s3:PutObject` on `<workspace-prefix>/attempts/*/context.tar.gz`.

#### Scenario: A hosted AgentCore attempt receives immutable context

- **WHEN** a durable launch records context but omits process-local asset paths
- **THEN** the dispatcher reattaches the staged assets and uploads the bundle without reading, enumerating or probing workspace objects

#### Scenario: A staged asset is missing

- **WHEN** the staged asset required by the recorded manifest is absent
- **THEN** dispatch fails rather than cloning the source or invoking without context

### Requirement: Hosted supervisors materialise context after workspace mirror-in
Each hosted supervisor SHALL materialise the attempt's selected context after S3 workspace mirror-in and before startup or harness execution, and SHALL exclude context from workspace sync-back.

#### Scenario: A Fargate harness receives context
- **WHEN** a hosted workflow attempt launches with selected context
- **THEN** the harness sees the context in its attempt workspace before startup

#### Scenario: A hosted retry receives context
- **WHEN** a hosted attempt is retried after workspace mirror-in
- **THEN** the selected context is materialised again before the harness starts

#### Scenario: Hosted context is not saved as user work
- **WHEN** a hosted attempt finishes successfully
- **THEN** the synced workspace snapshot does not acquire factory-owned context files

### Requirement: Hosted context staging excludes secrets
Hosted context staging SHALL NOT include factory or gateway tokens, AWS credentials, operator credential files, or credential-bearing source coordinates. Synthesized templates and staged packages SHALL contain only non-secret references.

#### Scenario: Environment tokens do not enter context assets
- **WHEN** hosted deployment stages context while factory and gateway tokens are supplied through the environment
- **THEN** neither token value appears in the ZIP, context assets, or synthesized template

#### Scenario: Structured content uses escapes or multiple documents
- **WHEN** a staged JSON or YAML value represents a known secret using JSON escapes, YAML escapes, aliases, duplicate keys, malformed comments, or a later document
- **THEN** decoded secret scanning refuses the artifact or rejects the ambiguous structured input

#### Scenario: Sensitive YAML uses nested values or comments
- **WHEN** a sensitive YAML key contains a sequence, mapping, alias, mapping key, whitespace variant, malformed flow fragment, or comment assignment
- **THEN** its nested values are collected for redaction and comments are not staged

#### Scenario: Structured input is malformed or ambiguous
- **WHEN** staged JSON or YAML is malformed, has duplicate keys (including aliased or numeric/string key collisions), uses normalized identity aliases, or an authored file contains multiple YAML documents
- **THEN** staging or loading refuses the input instead of selecting a last value or dropping content

#### Scenario: YAML aliases expand excessively
- **WHEN** nested aliases would exceed the staging node, alias, or byte budget
- **THEN** staging fails with a bounded-expansion error

#### Scenario: AgentCore gateway settings are staged
- **WHEN** `dispatch-agentcore-gateway-token-env` names a variable and related gateway, region, or target fields are present
- **THEN** the variable name is preserved and known secrets in executable fields are refused rather than rewritten

#### Scenario: Authored identity contains a known secret
- **WHEN** an item ID, workflow or step name, tag, context ID, directory, source coordinate, or other executable identity contains a known secret
- **THEN** staging refuses it instead of rewriting the identity through redaction

#### Scenario: YAML aliases cross a sensitive or filtered node
- **WHEN** an anchored value is redacted or a qualified workflow is removed while another node aliases it
- **THEN** staging expands or rejects the alias so no dangling anchor or malformed YAML is emitted

#### Scenario: A credential-bearing context source is refused
- **WHEN** a context source embeds a credential
- **THEN** deployment fails before staging or provisioning, naming the context ID and source

#### Scenario: A workflow reference contains URL credentials or query data
- **WHEN** a qualified workflow reference embeds credentials, a query, or a fragment
- **THEN** deployment refuses it before the reference can be copied into a staged artifact

#### Scenario: A credential-bearing reference is rejected
- **WHEN** validation, durable resolution, staged resolution, API validation, or outbox validation rejects a credential-bearing reference, including a local-looking query reference or malformed SCP/file coordinate
- **THEN** the error does not echo the credential or query value

### Requirement: Supervisor launch references have object-scoped read access
The supervisor task role SHALL be granted `s3:GetObject` only on `<workspace-prefix>/attempts/*/launch.json` for staged foreground launch documents. It SHALL NOT receive bucket-wide `s3:ListBucket` or launch-object write permission; the foreground host's upload identity needs the corresponding object-scoped `s3:PutObject` grant.

#### Scenario: A supervisor can fetch only an attempt launch object
- **WHEN** a supervisor fetches a referenced foreground launch
- **THEN** its IAM grant is limited to the configured workspace's attempt launch objects and does not enumerate the bucket
