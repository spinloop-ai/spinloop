# runtime-deploy Specification

## Purpose

Deploy and operate a spinloop-managed Node.js 22 TypeScript Strands agent as a custom AgentCore Runtime V2, with non-secret deployment metadata and scoped credentials.

## Requirements

### Requirement: The custom runtime command group

`spinloop runtime` SHALL provide `init`, `deploy` and `status` for the custom
AgentCore Runtime V2 agent. It SHALL NOT invoke managed harness creation or
`InvokeHarness` deployment flows.

#### Scenario: A bare runtime shows help
- **WHEN** the operator runs `spinloop runtime` without a subcommand
- **THEN** help is shown and nothing is deployed

#### Scenario: Deploy targets the custom runtime
- **WHEN** the operator runs `spinloop runtime deploy`
- **THEN** the command deploys the custom Runtime V2 agent rather than a managed harness

### Requirement: runtime init creates the custom runtime configuration

`spinloop runtime init` SHALL create `factory.yaml` and `workflows.yaml` with
an active `agentcore` configuration and no managed harness scaffold.
An existing `factory.yaml` SHALL be refused unless `--force` is supplied.

#### Scenario: Init creates the custom scaffold
- **WHEN** the operator runs `spinloop runtime init` in an empty directory
- **THEN** both files are created with the custom runtime configuration and no managed harness configuration

#### Scenario: An existing configuration is protected
- **WHEN** factory.yaml already exists and `--force` is not supplied
- **THEN** the command fails naming `--force` and leaves the file untouched

### Requirement: Custom Runtime V2 deployment

`spinloop runtime deploy` SHALL build and deploy the Node.js 22 TypeScript
Strands agent as AgentCore Runtime V2 and record its runtime ARN, region and
deployment target for `agentcore` dispatch.

#### Scenario: The custom runtime is deployed
- **WHEN** the operator deploys a valid custom runtime project
- **THEN** a Runtime V2 runtime is deployed and its ARN, region and target are recorded

#### Scenario: No managed harness is created
- **WHEN** the custom runtime is deployed
- **THEN** no managed harness, `harness.yaml` or managed credential provider is created

### Requirement: Deployment metadata preserves the last good deployment

A redeploy SHALL leave an existing deployed `agentcore/spinloop-runtime.json`
record untouched until the replacement deployment succeeds. A failed redeploy
SHALL NOT replace the last good ARN, target, workspace, log destination or factory
API secret reference with a partial deployment record.

#### Scenario: A failed redeploy preserves the recorded deployment
- **WHEN** a previously deployed custom runtime fails its replacement deployment
- **THEN** the recorded deployed metadata remains available for dispatch and status

### Requirement: Runtime log destinations are resolved before state opens

The factory SHALL apply missing workspace and log destinations from the custom
runtime deployment before opening its state and attempt log stores. Explicit
`factory.yaml` values SHALL win. A separate deployment logs bucket SHALL be used
by both the runtime and the factory, and a completion's exact S3 location SHALL
take precedence over the original relative log key.

#### Scenario: Deployment supplies a separate logs destination
- **WHEN** factory.yaml omits the logs destination but deployment metadata names one
- **THEN** the runtime writes there and the factory reads the same durable object

### Requirement: Custom runtime configuration resolution

Deployment SHALL resolve the custom runtime project, runtime name, model and
gateway endpoint, instructions, workspace and invocation limits from flags
and `factory.yaml`, with an explicit flag winning field by field. Missing
required configuration SHALL fail before resources are changed.

#### Scenario: Configuration is resolved field by field
- **WHEN** flags and factory.yaml both provide custom runtime settings
- **THEN** each explicit flag wins and the remaining values come from the file

#### Scenario: Missing configuration fails before deployment
- **WHEN** the custom runtime project or required model configuration is missing
- **THEN** the command names the missing setting and creates no resources

### Requirement: Custom runtime tools and AWS access

The custom agent SHALL be able to wrap its agent loop and tools with code that
accesses S3 and the fleet gateway through its runtime execution role and calls
the factory API for state transitions. Deployment SHALL grant only the required
actions, SHALL NOT grant direct DynamoDB state-table access, and SHALL NOT write
credentials into the project, deployment package, arguments or output.

#### Scenario: The runtime role has scoped access
- **WHEN** the custom runtime needs S3, factory API or gateway access
- **THEN** its execution role receives only those permissions and no direct DynamoDB state-table permission

#### Scenario: Credentials are not persisted
- **WHEN** the custom runtime is deployed
- **THEN** no token or credential value appears in generated files, arguments or command output

### Requirement: Invocation credentials use secret references

Invocation payloads SHALL carry secret references, not credential values. The
runtime SHALL derive attempt-scoped credentials in memory and SHALL NOT persist
those values in generated files, deployment packages or logs.

#### Scenario: The invocation carries only a reference
- **WHEN** the factory invokes the custom runtime
- **THEN** the payload names the factory API secret ARN and no credential value

### Requirement: Custom runtime workspace and status

Deployment SHALL validate the configured S3 workspace before creating runtime
resources and SHALL apply the workspace bucket creation permission only when
explicitly configured. `spinloop runtime status` SHALL report the custom
runtime project, name, target, region, live state, ARN, model and endpoint;
when live status is unavailable it SHALL note the reason and still print the
local facts. Verbose status SHALL include invocation limits and deployed
resources without printing credentials.

#### Scenario: Workspace validation precedes provisioning
- **WHEN** the configured workspace bucket is missing and creation is not permitted
- **THEN** deployment fails before creating runtime resources and names both fixes

#### Scenario: Status reports the custom runtime
- **WHEN** the custom runtime is deployed
- **THEN** status reports its live state, ARN, target, region, model and endpoint

#### Scenario: Live status failure preserves local diagnostics
- **WHEN** live runtime status cannot be read
- **THEN** the reason is noted and the project's local runtime facts are still printed
