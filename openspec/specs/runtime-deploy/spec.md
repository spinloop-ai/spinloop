# runtime-deploy Specification

## Purpose

Deploy and operate a spinloop-managed Node.js 22 TypeScript Strands agent as a custom AgentCore Runtime V2, with non-secret deployment metadata and scoped credentials.

## Requirements

### Requirement: Custom Runtime V2 deployment

`spinloop factory bootstrap` SHALL provision the infrastructure before `spinloop factory deploy` with `dispatch: agentcore`. `spinloop factory deploy` SHALL build and deploy the Node.js 22 TypeScript Strands agent as AgentCore Runtime V2 using the bootstrapped factory API Function URL and record its runtime ARN, region and deployment target for `agentcore` dispatch. It SHALL NOT create a managed harness, `harness.yaml` or managed credential provider.

#### Scenario: The custom runtime is deployed
- **WHEN** the operator bootstraps the factory and deploys a valid custom runtime project
- **THEN** a Runtime V2 runtime is deployed and its ARN, region and target are recorded

#### Scenario: No managed harness is created
- **WHEN** the custom runtime is deployed through `factory deploy`
- **THEN** no managed harness, `harness.yaml` or managed credential provider is created

#### Scenario: AgentCore deploy requires bootstrap
- **WHEN** the operator runs `factory deploy` with `dispatch: agentcore` before `factory bootstrap`
- **THEN** the command names the missing infrastructure and creates no runtime resources

### Requirement: The generated application uses npm

The generated application SHALL install dependencies with npm using
`--ignore-scripts --workspaces=false --prefix .`, so no dependency lifecycle
scripts execute and ancestor workspaces cannot redirect the install. npm
subprocesses SHALL NOT inherit AWS settings or the deployment credential chain.

#### Scenario: npm install is isolated
- **WHEN** the generated app is installed beneath an ancestor workspace
- **THEN** dependencies stay in the generated app with lifecycle scripts disabled and no AWS settings inherited

### Requirement: npm redeployment migrates pnpm artifacts safely

Redeployment SHALL move aside pnpm-owned dependency artifacts, restore them if
installation fails, and remove them only after a successful npm install. It SHALL
remove an obsolete spinloop-generated pnpm workspace file without deleting
hand-written or locally modified files.

#### Scenario: A pnpm artifact migration fails
- **WHEN** npm installation fails while previous pnpm artifacts are present
- **THEN** the previous artifacts are restored

### Requirement: Legacy scaffold migration preserves local changes

Current and legacy scaffold targets SHALL be preflighted before writes. Pristine
flat generated modules SHALL be migrated to `src/`; hand-written or locally
modified modules SHALL be refused without changing the application.

#### Scenario: An npm scaffold is regenerated
- **WHEN** a legacy generated scaffold is redeployed
- **THEN** its npm metadata and entrypoint are refreshed and pristine flat generated modules are migrated

#### Scenario: Unsafe legacy content is refused
- **WHEN** a current or legacy target has hand-written or locally modified content
- **THEN** the redeploy is refused before changing the application

### Requirement: Deployment preflights the local package manager

`spinloop factory deploy` SHALL verify that npm, included with Node.js 22, is
available and runnable on `PATH` before STS, workspace, secret, or runtime
provisioning. A missing or unusable npm SHALL fail with installation and `PATH`
guidance without creating resources.

#### Scenario: Missing npm stops before provisioning
- **WHEN** deployment starts without a runnable npm on `PATH`
- **THEN** it fails before AWS or runtime resource access and names the fix

### Requirement: Deployment metadata preserves the last good deployment

A redeploy SHALL leave an existing deployed `agentcore/spinloop-runtime.json`
record untouched until the replacement deployment succeeds. A failed redeploy
SHALL NOT replace the last good ARN, target, workspace, log destination or factory
API secret reference with a partial deployment record.

#### Scenario: A failed redeploy preserves the recorded deployment
- **WHEN** a previously deployed custom runtime fails its replacement deployment
- **THEN** the recorded deployed metadata remains available for dispatch and status

### Requirement: Runtime destinations resolve before state opens

The factory SHALL apply missing workspace and log destinations from the custom
runtime deployment before opening its state and attempt log stores. An omitted
workspace or log prefix SHALL inherit the recorded canonical prefix. A
completion's exact S3 location SHALL take precedence over the original relative
log key.

#### Scenario: Matching explicit destinations are accepted
- **WHEN** factory.yaml and deployment metadata name the same destinations
- **THEN** the explicit factory.yaml values are used

#### Scenario: An omitted prefix inherits the recorded destination
- **WHEN** factory.yaml omits a workspace or log prefix but deployment metadata records one
- **THEN** the factory and runtime payload use the recorded canonical prefix

### Requirement: Runtime destination conflicts are refused

Only explicitly authored `factory.yaml` destinations SHALL be compared with the
recorded deployment. A conflicting authored destination SHALL be refused before
resource access rather than silently overriding either side.

#### Scenario: A conflicting explicit destination is refused
- **WHEN** factory.yaml and deployment metadata name different authored destinations
- **THEN** factory startup fails before workspace, state or secret access

### Requirement: Runtime destinations use canonical prefixes

Workspace and log prefixes SHALL be normalized once, and the same canonical
values SHALL be used in deployment metadata, runtime environment, object keys and
IAM policies.

#### Scenario: Prefixes are canonical everywhere
- **WHEN** a prefix contains deployment-only leading or trailing slashes
- **THEN** metadata, environment, object keys and IAM use the same normalized prefix

### Requirement: Separate logs destinations require shared state

A separate deployment logs bucket SHALL be used by both the runtime and the
factory only with an existing DynamoDB state section containing table and
namespace; otherwise factory startup SHALL refuse rather than silently falling
back to the workspace bucket.

#### Scenario: Deployment supplies a separate logs destination
- **WHEN** factory.yaml omits the logs destination, deployment metadata names one,
  and the DynamoDB state section contains table and namespace
- **THEN** the runtime writes there and the factory reads the same durable object

#### Scenario: A separate logs bucket without shared state is refused
- **WHEN** deployment metadata names a separate logs bucket but factory.yaml has
  no DynamoDB state section with table and namespace
- **THEN** factory startup fails naming the state requirement instead of using the
  workspace bucket

### Requirement: Custom runtime configuration resolution

Deployment SHALL resolve the custom runtime project, runtime name, model and
gateway endpoint, `prompt`, workspace and invocation limits from `--prompt`
and `factory.yaml`’s `prompt`, with an explicit flag winning field by field.
Missing required configuration SHALL fail before resources are changed. The
old `instructions` field and `--instructions` flag SHALL NOT be accepted as
aliases for `prompt`.

#### Scenario: Configuration is resolved field by field
- **WHEN** flags and factory.yaml both provide custom runtime settings
- **THEN** each explicit flag wins and the remaining values come from the file

#### Scenario: The old flag is refused
- **WHEN** the operator supplies `runtime deploy --instructions` instead of `--prompt`
- **THEN** the command fails naming the old flag and creates no resources

#### Scenario: Missing configuration fails before deployment
- **WHEN** the custom runtime project or required model configuration is missing
- **THEN** the command names the missing setting and creates no resources

### Requirement: Custom runtime tools use the execution role

The custom agent SHALL be able to wrap its agent loop and tools with code that
accesses S3 and the fleet gateway through its runtime execution role and calls
the factory API for state transitions. Deployment SHALL grant only the required
actions.

#### Scenario: Tools use the execution role
- **WHEN** the custom agent wraps its loop and tools
- **THEN** S3, gateway and factory API access comes through the execution role

### Requirement: Runtime execution role has scoped S3 and secret access

The runtime execution role SHALL receive workspace reads, attempt staging and log
writes, prefix-conditioned `ListBucket`, and reads of the two secret ARNs only; it
SHALL NOT receive canonical snapshot writes, direct DynamoDB state-table access,
or a broad AgentCore invoke grant.

#### Scenario: The runtime role has scoped access
- **WHEN** the custom runtime needs S3, factory API or gateway access
- **THEN** its execution role receives only those permissions and no direct DynamoDB state-table permission or broad AgentCore invoke permission

### Requirement: Factory host has scoped AgentCore permissions

The factory host identity SHALL separately receive scoped `InvokeAgentRuntime`
and `StopRuntimeSession` permissions for the recorded runtime ARN and qualifier.

#### Scenario: The factory host can invoke and stop the recorded runtime
- **WHEN** the factory dispatches or stops an attempt
- **THEN** its identity has only the scoped permissions for that runtime ARN and qualifier

### Requirement: Deployment does not persist credentials

Deployment SHALL NOT write credentials into the project, deployment package,
arguments or output.

#### Scenario: Credentials are not persisted
- **WHEN** the custom runtime is deployed
- **THEN** no token or credential value appears in generated files, arguments or command output

### Requirement: Invocation credentials use secret references

Invocation payloads SHALL carry secret references, not credential values. The
factory SHALL persist the attempt credential's hash and the deployment secret
reference. The runtime SHALL read the referenced secret and derive the raw
attempt-scoped credential in memory for `/start`, `/heartbeat` and `/completion`;
it SHALL NOT persist that raw value in generated files, deployment packages,
durable attempt rows or logs.

#### Scenario: The invocation carries only a reference
- **WHEN** the factory invokes the custom runtime
- **THEN** the payload names the factory API secret ARN and no credential value

### Requirement: Deployment validates workspace before provisioning

Deployment SHALL validate the configured S3 workspace before creating runtime
resources and SHALL apply bucket creation permission only when explicitly
configured. A bucket known to be missing follows that creation permission. A
`HeadBucket` 403 SHALL NOT be treated as proof of absence or sufficient workspace
validation; deployment SHALL perform object-level access validation and fail
before runtime or secret resources if the workspace cannot be used.

#### Scenario: Workspace validation precedes provisioning
- **WHEN** the configured workspace bucket is missing and creation is not permitted
- **THEN** deployment fails before creating runtime resources and names both fixes

#### Scenario: A bucket inspection refusal is not workspace proof
- **WHEN** `HeadBucket` returns 403
- **THEN** deployment requires object-level access validation and does not provision runtime or secret resources if that validation fails

### Requirement: Runtime status reports live and local facts

`spinloop factory status` SHALL combine hosted factory diagnostics with the custom runtime project, name, target, region, live state, ARN, model and endpoint. When live status is unavailable it SHALL note the reason and still print local facts. A successful live reply for a different requested runtime SHALL be refused rather than treated as an unavailable-status fallback.

#### Scenario: Status reports the custom runtime
- **WHEN** the custom runtime is deployed
- **THEN** status reports its live state, ARN, target, region, model and endpoint together with the hosted factory diagnostics

#### Scenario: Live status failure preserves local diagnostics
- **WHEN** live runtime status cannot be read
- **THEN** the reason is noted and the project's local runtime facts are still printed

#### Scenario: A different live runtime is not a status outage
- **WHEN** a successful live reply names a different requested runtime
- **THEN** status fails instead of falling back to local facts

### Requirement: Verbose status omits credentials

Verbose status SHALL include invocation limits and deployed resources without
printing credentials.

#### Scenario: Verbose status excludes credentials
- **WHEN** the operator requests verbose status
- **THEN** limits and resources are shown without tokens, secret values or credential-provider details

### Requirement: Deployment target and region are coherent

Deployment SHALL resolve one AgentCore target, region and optional account and
pass that selection to `add runtime`, `build`, `deploy` and `status` where supported.
A named target's region SHALL be authoritative; conflicting explicit regions and
ambiguous targets SHALL be refused. Workspace operations SHALL use the selected
region, and live status target, region and runtime ARN SHALL be validated before
metadata is replaced.

#### Scenario: A named non-default target is used everywhere
- **WHEN** deployment selects a recorded non-default target and region
- **THEN** deploy and status name that target and the workspace uses the same region

### Requirement: Deployment verifies caller and recorded identity

Deployment SHALL verify the AWS caller account before bucket or secret mutation
and SHALL refuse a named target in another account. Where a recorded deployment
exists, its identity SHALL be validated before subsequent AWS calls.

#### Scenario: A target in another account causes no provisioning
- **WHEN** the selected target and ambient AWS caller name different accounts
- **THEN** deployment fails before any bucket or secret operation

### Requirement: Deployment AWS calls are bounded

Every AWS call SHALL carry an explicit bounded deadline, including STS, secret,
workspace and deployment/status operations.

#### Scenario: An AWS call cannot outlive its bound
- **WHEN** an STS, secret, workspace or deployment call exceeds its explicit deadline
- **THEN** the operation fails with that deadline and performs no unbounded follow-up

### Requirement: Deployment identities are validated

Live and recorded runtime ARNs SHALL be parsed as base Bedrock AgentCore Runtime
V2 resources, never endpoint, managed-harness, wrong-service or wrong-runtime
identities. Secret references SHALL name the selected region, account, runtime
and gateway or factory-api kind.

#### Scenario: An incompatible identity is refused
- **WHEN** a runtime ARN or secret reference names another service, runtime, region or account
- **THEN** deployment fails before replacing the last good deployment

### Requirement: Status uses the resolved fleet and validates live identity

Deploy and status SHALL resolve `--fleet`, `SPINLOOP_FLEET` and the working
directory fleet in that precedence order. Status SHALL pass the selected target
and region to the CLI, resolve a sole project target when metadata is absent,
and SHALL refuse live target, region, runtime or ARN mismatches rather than mix
records from different deployments. A successful reply for a different requested
runtime SHALL be an error; local facts SHALL be used only when live status cannot
be obtained.

#### Scenario: Status refuses a different live runtime identity
- **WHEN** the live status reply names another target, region, runtime or ARN
- **THEN** status fails instead of printing a mixture of deployment facts

### Requirement: Deployment subprocesses do not inherit gateway credentials

AgentCore subprocesses SHALL receive an explicit environment that removes the
resolved gateway token variable and copies of its value while preserving required
AWS and Node settings. npm subprocesses SHALL receive the gateway-filtered
environment with all AWS settings removed. Status SHALL use a restricted fallback
environment when gateway resolution fails rather than passing an unfiltered
environment.

#### Scenario: A token loaded from the fleet file is not inherited
- **WHEN** deployment or status starts AgentCore or npm with a token loaded from `.env`
- **THEN** neither the token variable nor its value reaches the subprocess

### Requirement: Deployed runtime compatibility is preserved

A deployed runtime SHALL NOT change its target, region, account, gateway, factory
API endpoint or S3 destinations in place. Redeploy SHALL inherit omitted
destinations and refuse changes before provisioning; the operator SHALL drain
active work and use a new runtime name or project. Factory API secret ARNs SHALL
match the runtime, factory-api kind, region and account; malformed or incompatible
ARNs SHALL be refused.

#### Scenario: An omitted separate logs destination is inherited
- **WHEN** a redeploy omits the previous separate logs bucket and prefix
- **THEN** the previous destinations are retained rather than reset to the workspace bucket

#### Scenario: An in-place destination change is refused
- **WHEN** a deployed runtime is asked to change its S3 destinations
- **THEN** the command fails before writing policy, scaffold, registry or deployment resources

### Requirement: Runtime workspace writes are attempt-scoped

The generated runtime SHALL upload workspace snapshots only beneath the configured
staging prefix using the exact attempt and claim identity. It SHALL NOT write the
canonical per-item snapshot. The factory's conditional completion transaction SHALL
promote the staged object and current pointer together; a late old-attempt upload
SHALL remain unreachable.

#### Scenario: An old attempt cannot overwrite a newer snapshot
- **WHEN** an old attempt uploads after a newer attempt has promoted its snapshot
- **THEN** the old staging object does not replace the current pointer

### Requirement: Runtime execution claims are atomic

The generated runtime SHALL obtain a durable execution claim through
`POST /v1/attempts/{attemptID}/start` before workspace or agent work, supplying
the attempt, claim, session and idempotency key. The first eligible execution
claim SHALL return `started: true`.

#### Scenario: A start claim precedes workspace work
- **WHEN** a runtime process receives an attempt delivery
- **THEN** it obtains the durable execution claim before workspace or agent work

### Requirement: Runtime start retries are idempotent

A retry with the same delivery idempotency key while the original attempt remains
active SHALL return the original decision without another execution or
lease/revision renewal.

#### Scenario: A same-key start replay does not renew the claim
- **WHEN** a runtime retries the original start with the same idempotency key while the original attempt remains active
- **THEN** it receives the original decision without another execution or lease/revision renewal

### Requirement: Runtime start decisions fence duplicates

A different delivery, or a terminal, aborted, removed, expired or fenced attempt,
SHALL return `started: false` without workspace, agent, log or completion side
effects or lease renewal; a terminal or fenced replay SHALL NOT authorize another
execution. The runtime SHALL NOT execute after an unknown or no-start decision.

#### Scenario: A duplicate delivery after completion does no work
- **WHEN** the same invocation arrives after the attempt completed in another runtime process
- **THEN** no workspace, agent, log or completion side effect occurs

#### Scenario: A terminal start replay does not authorize execution
- **WHEN** a start delivery arrives after the attempt became terminal or fenced
- **THEN** it returns `started: false` without side effects or lease renewal, even if an earlier delivery used the same key

### Requirement: Invocation and delivery deadlines are independent

A payload `timeoutSeconds` SHALL bound credential resolution, start, workspace and
agent work through the outer invocation signal. `SPINLOOP_TIMEOUT_SECONDS` SHALL
be only an agent-loop fallback when that field is absent; it SHALL NOT bound
start, workspace or finalization. Start/completion retries and final log/delivery
operations SHALL use independent bounded deadlines, so an expired invocation does
not suppress recovery delivery.

#### Scenario: An expired invocation does not suppress delivery
- **WHEN** the payload invocation deadline expires before final delivery
- **THEN** final log and completion delivery use their independent bounded deadline

### Requirement: Workspace I/O is confined

Untrusted archives SHALL NOT contain symbolic or hard links; workspace I/O SHALL
use real-path confinement.

#### Scenario: A workspace link cannot escape the scratch directory
- **WHEN** a snapshot or workspace path contains a symbolic-link escape
- **THEN** extraction or the workspace operation is refused rather than following it outside the workspace

### Requirement: Runtime completion transcripts follow upload

The runtime SHALL write a staged intent before the first workspace upload. After
a known successful upload, it SHALL write a post-upload staged intent and then
the final `succeeded` transcript with the exact attempt/claim, `logLocation` and
`workspaceLocation`. Workspace snapshots SHALL be uploaded only to immutable
attempt/claim staging keys; the runtime SHALL NOT write the canonical per-item
snapshot.

#### Scenario: A staged transcript is not final evidence
- **WHEN** recovery reads a transcript written before the workspace upload
- **THEN** it does not complete the attempt as a successful result

#### Scenario: A post-upload final transcript is recovery evidence
- **WHEN** recovery reads the successful transcript written after a known successful upload
- **THEN** it can submit the recorded result and exact log location for factory promotion

### Requirement: Factory promotes workspace atomically

`workspaceCommitted: true` SHALL NOT be treated as proof of pointer promotion.
The factory SHALL validate the final transcript, exact log location and exact
staged key, then promote the current snapshot pointer and commit the attempt
outcome in one conditional transaction. Successful completion and recovery
SHALL require the final transcript and that durable pointer commit.

#### Scenario: A transcript flag without a pointer commit is not success
- **WHEN** a final transcript names a staged object but the attempt was aborted before promotion
- **THEN** recovery refuses successful completion and leaves the abort fence authoritative

### Requirement: Completion evidence distinguishes failure

A failed completion MAY omit workspace or log objects when the corresponding
writes failed and SHALL NOT be treated as successful recovery evidence.

#### Scenario: A failed completion need not invent evidence
- **WHEN** a failed attempt cannot write its workspace or log object
- **THEN** the completion may record the failure without those objects and is not successful recovery evidence

### Requirement: Ambiguous finalization remains fenced

Ambiguous upload, final-write or completion outcomes SHALL remain fenced for
recovery; an ambiguous upload SHALL NOT be retried or converted into an ordinary
failure or success. An expired claim that never reached an ambiguous invocation
SHALL be conditionally fenced when only a staged intent remains; an ambiguous
session SHALL follow remote-stop confirmation.

#### Scenario: An ambiguous upload remains fenced
- **WHEN** the runtime cannot determine whether the workspace upload succeeded
- **THEN** the attempt remains fenced for recovery and is not retried or reported as an ordinary failure or success

#### Scenario: An expired non-remote staged intent is fenced
- **WHEN** an expired claim never reached an ambiguous invocation and only a staged intent remains
- **THEN** recovery conditionally fails that claim without promoting the staged workspace

#### Scenario: An ambiguous staged intent awaits remote-stop recovery
- **WHEN** an expired invocation may still have a live remote session and only a staged intent remains
- **THEN** recovery does not complete it successfully or fail it before remote-stop confirmation

### Requirement: The factory custom runtime command group

`spinloop factory` SHALL provide `init`, `bootstrap`, `deploy`, `status`, and `destroy` for the factory-owned custom AgentCore Runtime V2 lifecycle. No command SHALL invoke managed harness creation or `InvokeHarness` deployment flows, and SHALL NOT retain a top-level `runtime` compatibility alias.

#### Scenario: Factory help shows the command family
- **WHEN** the operator runs `spinloop factory --help`
- **THEN** help is shown and nothing is deployed

#### Scenario: The foreground factory remains runnable
- **WHEN** the operator runs `spinloop factory` without a subcommand
- **THEN** the existing foreground work loop starts and no deployment command is implied

#### Scenario: Deploy targets the custom runtime
- **WHEN** the operator runs `spinloop factory deploy` with `dispatch: agentcore`
- **THEN** the command deploys the custom Runtime V2 agent rather than a managed harness

### Requirement: factory init creates the custom runtime configuration

`spinloop factory init <project-name>` SHALL create `factory.yaml` and `workflows.yaml` with an active `agentcore` configuration and no managed harness scaffold. Existing configuration files SHALL be refused unless `--overwrite` is supplied. `--overwrite` SHALL replace both files, and the former `--force` flag SHALL NOT be accepted.

#### Scenario: Init creates the custom scaffold
- **WHEN** the operator runs `spinloop factory init myproject` in a directory with no configuration files
- **THEN** both files are created with the custom runtime configuration and no managed harness configuration

#### Scenario: An existing configuration is protected
- **WHEN** factory.yaml or workflows.yaml already exists and `--overwrite` is not supplied
- **THEN** the command fails naming `--overwrite` and leaves both files untouched

#### Scenario: Overwrite replaces the configuration
- **WHEN** factory.yaml and workflows.yaml already exist and the operator supplies `--overwrite`
- **THEN** both files are replaced with the new custom runtime configuration

#### Scenario: The old force flag is refused
- **WHEN** the operator supplies `--force`
- **THEN** the command fails as an unknown flag and makes no changes

### Requirement: factory init creates the named AgentCore project

`spinloop factory init <project-name>` SHALL create an empty AgentCore project with that name through the AgentCore CLI. An existing named project SHALL be refused unless `--overwrite` is supplied. `--overwrite` SHALL replace the named project with a new empty project without deleting deployed AWS resources.

#### Scenario: Init creates the named project
- **WHEN** the operator runs `spinloop factory init myproject` and no project with that name exists
- **THEN** an empty AgentCore project named myproject is created before the configuration is written

#### Scenario: An existing project is protected
- **WHEN** the named project already exists and `--overwrite` is not supplied
- **THEN** the command fails naming `--overwrite` and leaves the project and configuration files untouched

#### Scenario: Overwrite replaces the project scaffold
- **WHEN** the named project already exists and the operator supplies `--overwrite`
- **THEN** the named project is replaced with a new empty project and no deployed AWS resource is deleted

### Requirement: factory deploy suggests init for a missing project

When `factory deploy` names a project that does not exist or lacks `agentcore/agentcore.json`, it SHALL fail with a hint to run `spinloop factory init <project-name>` using the supplied project name. Deploy SHALL NOT create the project itself.

#### Scenario: Missing project directory suggests init
- **WHEN** the operator passes a nonexistent project directory to `factory deploy`
- **THEN** the error suggests `spinloop factory init <project-name>` with that project name

#### Scenario: Missing project marker suggests init
- **WHEN** the project directory exists but has no `agentcore/agentcore.json`
- **THEN** the error suggests `spinloop factory init <project-name>` instead of requiring manual project creation

### Requirement: The generated application is self-contained and config-driven
The generated application SHALL include its Node.js source and a spinloop-managed `spinloop.config.json` written at deploy time. Deployment-specific non-secret values SHALL be read from that file or the runtime environment, not substituted into TypeScript source.

#### Scenario: Deploy writes configuration data
- **WHEN** spinloop writes a custom runtime scaffold
- **THEN** the application contains the configuration file and placeholder-free TypeScript source

#### Scenario: The generated app is self-contained
- **WHEN** the generated application directory is used independently of the spinloop source tree
- **THEN** its entrypoint and config loader resolve the application files without repository templates

### Requirement: Deploy-time harness source is version matched
`factory deploy` with `dispatch: agentcore` SHALL download the production `harness/` subtree from `spinloop-ai/spinloop` on GitHub at the ref matching the running CLI version. An explicit `--ref` SHALL override that default for both the harness and CDK `remote/` sources, and source retrieval SHALL finish before AWS provisioning.

#### Scenario: Clean release uses its matching tag
- **WHEN** a clean release deploys without a ref override
- **THEN** the harness is downloaded from the corresponding version tag

#### Scenario: Development build uses the default branch
- **WHEN** a development, dirty, or mid-history build deploys without a ref override
- **THEN** the harness is downloaded from `main`

#### Scenario: Ref override wins
- **WHEN** the operator supplies `--ref`
- **THEN** that ref is used instead of the CLI-version default

#### Scenario: Fetch failure stops before provisioning
- **WHEN** the GitHub download or archive extraction fails
- **THEN** deployment stops before AWS resource mutation and names the ref

#### Scenario: Invalid source manifest stops before provisioning
- **WHEN** the downloaded source contains the required paths but its package manifest is malformed or lacks required fields
- **THEN** deployment stops before AWS resource mutation and names the ref

#### Scenario: Archive contents are confined
- **WHEN** the source archive contains unsafe paths or non-production entries
- **THEN** only allowlisted production files are extracted and unsafe paths are refused

#### Scenario: Test fixtures are not deployed
- **WHEN** the source archive contains test fixtures or dependency directories
- **THEN** the generated application excludes them

### Requirement: Runtime configuration precedence is explicit
For deployment-owned compatibility settings, an explicitly supplied environment value SHALL take precedence over the generated file, and invocation compatibility fields SHALL be used only when neither deployment source supplies the setting. Per-attempt limits SHALL retain payload-first precedence, with environment and then file values as fallbacks.

#### Scenario: Environment overrides file configuration
- **WHEN** a deployment environment value and the generated file provide different values for a deployment-owned setting
- **THEN** the runtime uses the deployment environment value

#### Scenario: Invocation remains a compatibility fallback
- **WHEN** deployment environment and generated file omit an optional factory API setting and the invocation carries its legacy field
- **THEN** the runtime uses the invocation field without treating it as authoritative over deployment configuration

#### Scenario: Per-attempt limits keep payload precedence
- **WHEN** an invocation supplies a limit and deployment environment or file configuration also supplies one
- **THEN** the invocation limit is used as before

#### Scenario: Workspace exclusions use deployment configuration first
- **WHEN** the generated file supplies workspace exclusions and an invocation supplies a different list
- **THEN** the generated file list is used, including an explicitly empty list

### Requirement: Deploy-time configuration excludes credential values
The generated configuration SHALL contain only non-secret deployment values and secret references. It SHALL NOT contain raw tokens, secret values, or derived attempt credentials.

#### Scenario: Scaffold contains references only
- **WHEN** spinloop writes the custom runtime configuration
- **THEN** no credential value appears in the configuration file or deployment package

### Requirement: Generated configuration is protected during redeployment
The generated configuration SHALL be preflighted with the other spinloop-managed files. A hand-written or locally modified configuration file SHALL be refused rather than overwritten.

#### Scenario: Modified generated config is refused
- **WHEN** redeployment finds local edits in the generated configuration file
- **THEN** redeployment fails before changing the application

#### Scenario: Pristine generated config is refreshed
- **WHEN** redeployment resolves new deployment options
- **THEN** a pristine generated configuration file is updated from those options

### Requirement: The generated runtime executes shell workflow steps

The generated custom runtime SHALL execute a workflow step carrying `run` with
`/bin/sh -c` in its staged workspace after obtaining the durable execution
claim. It SHALL stream the command's output to the attempt log, sync the
workspace only after a clean exit, and report completion through the factory
API; agent steps continue to use the runtime's prompt and agent loop.

#### Scenario: A shell step runs after the execution claim
- **WHEN** the runtime receives a workflow step with multiline `run`
- **THEN** it obtains the claim, executes every command in order in the staged workspace, and reports the resulting log and workspace evidence

#### Scenario: A failed shell step does not commit the workspace
- **WHEN** a command in a runtime shell step exits non-zero
- **THEN** the runtime reports failure and does not promote the partial workspace

### Requirement: AgentCore shell execution is isolated

Shell execution SHALL use root UID isolation or a Linux user/PID/mount
namespace with `unshare` and `setpriv`. Before operator input runs, the
non-root wrapper SHALL drop and lock all namespace capabilities and verify
that no capability sets or new-privilege elevation remain. A runtime without a
working isolation and capability-drop probe SHALL refuse the step with
redeploy/isolation guidance.

#### Scenario: An unisolated runtime refuses a shell step
- **WHEN** the runtime is neither root nor able to create a Linux user/PID/mount namespace with `unshare` and drop its capabilities with `setpriv`
- **THEN** it refuses the step instead of exposing same-UID supervisor credentials through `/proc` or allowing mount protection to be reversed

### Requirement: AgentCore shell staging is not replaceable

For root execution, the private staging parent SHALL remain root-owned and
traverse-only, and the snapshot archive SHALL NOT be writable by the shell. A
symlink or non-directory workspace root SHALL be refused before workspace sync.

#### Scenario: The shell cannot replace the staging root
- **WHEN** a root shell step attempts to rename the workspace root or replace the snapshot archive
- **THEN** the runtime refuses the operation instead of allowing root-side archive tampering

### Requirement: Custom runtime loads workspace skills
The generated custom AgentCore application SHALL discover agentskills.io skills beneath `.agents/skills/` in the attempt workspace after workspace mirror-in and before `agent.invoke`, and SHALL include their instructions and supported skill tools in the invocation.

#### Scenario: A selected skill is loaded
- **WHEN** an AgentCore attempt's mirrored workspace contains a selected skill
- **THEN** the runtime loads that skill before invoking the agent

#### Scenario: An invalid skill stops the attempt
- **WHEN** a discovered skill has invalid agentskills.io frontmatter or a symlink escape
- **THEN** the runtime fails the attempt before agent invocation, naming the skill and fault

#### Scenario: No skills preserves existing behavior
- **WHEN** an attempt workspace contains no `.agents/skills/` directory
- **THEN** the runtime invokes the agent exactly as it did before context support

### Requirement: Custom runtime context repositories remain confined
The generated runtime SHALL leave materialised context repositories under `.spinloop/context/` in the attempt workspace and SHALL NOT fetch them from the factory host or require operator-local Git credentials. Workspace tools SHALL remain confined to the attempt workspace.

#### Scenario: Context files are readable by workspace tools
- **WHEN** an AgentCore attempt selects a context repository
- **THEN** workspace tools can read that repository beneath `.spinloop/context/`

#### Scenario: A context symlink cannot escape
- **WHEN** a context repository contains a symlink or archive path outside the attempt workspace
- **THEN** the runtime refuses the workspace content rather than reading or writing the external target

#### Scenario: No factory-local Git cache is required
- **WHEN** the runtime receives a context-enabled attempt on a host without the factory's Git cache
- **THEN** it uses the mirrored attempt workspace rather than depending on local cache state

### Requirement: Context delivery preserves invocation compatibility
Context SHALL be delivered through an attempt-scoped workspace bundle. The invocation MAY carry a non-secret bundle location and content hash, but SHALL NOT carry credentials or inline repository contents. An invocation without selected context SHALL continue to use the existing payload and runtime behavior.

#### Scenario: An existing invocation remains valid
- **WHEN** a client invokes the runtime with the existing prompt and attempt fields and no context selection
- **THEN** the invocation is accepted and runs without context

#### Scenario: Context requires no payload credential
- **WHEN** a context-enabled attempt is invoked
- **THEN** the invocation carries only a non-secret bundle location and hash, and the runtime obtains context from that bundle

#### Scenario: An older runtime is not silently used for context
- **WHEN** a context-enabled attempt is sent to a runtime without context-bundle support
- **THEN** dispatch fails with redeployment guidance before invocation

### Requirement: Factory init boilerplate includes context examples
`spinloop factory init <project-name>` SHALL include commented context registry guidance in the generated `factory.yaml` and a commented context-enabled object-form example in the generated `workflows.yaml`. The examples SHALL remain inert, and init SHALL NOT create `context.yaml` or enable context implicitly.

#### Scenario: Init shows context without enabling it
- **WHEN** the operator runs `spinloop factory init myproject` in a directory with no configuration files
- **THEN** both generated files contain context examples, no `context.yaml` is created, and the generated configuration still parses with no active workflows or context selection
