# Spec Delta

## Purpose

Deploy and operate a spinloop-managed Node.js 22 TypeScript Strands agent as a custom AgentCore Runtime V2, with non-secret deployment metadata and scoped credentials.

## REMOVED Requirements

### Requirement: The runtime command group
**Reason**: The managed-harness command contract is replaced by custom Runtime V2 deployment.
**Migration**: Use `spinloop runtime deploy` for the custom runtime and `agentcore` for dispatch.

### Requirement: runtime init
**Reason**: The managed-harness scaffold is removed.
**Migration**: Generate the custom Runtime V2 configuration instead.

### Requirement: runtime init prints the getting-started instructions
**Reason**: The managed-harness getting-started flow is removed.
**Migration**: Follow the custom Runtime V2 deployment and dispatch instructions.

### Requirement: An existing factory.yaml is refused unless --force
**Reason**: The managed scaffold is replaced by the custom runtime scaffold.
**Migration**: Use the custom runtime scaffold and explicit replacement behaviour.

### Requirement: runtime deploy
**Reason**: Managed harness deployment is removed.
**Migration**: Deploy the custom TypeScript Strands agent as AgentCore Runtime V2.

### Requirement: The deploy's configuration is resolved from factory.yaml
**Reason**: Managed harness configuration fields are removed.
**Migration**: Resolve the custom runtime project, name, model, gateway and workspace fields.

### Requirement: The deploy takes the project and the harness name
**Reason**: Managed project harness names are replaced by custom runtime names.
**Migration**: Use the custom runtime project and runtime name.

### Requirement: The deploy takes the fleet file and the model
**Reason**: The managed harness model endpoint contract is replaced by custom runtime configuration.
**Migration**: Configure the custom runtime's model and fleet gateway endpoint.

### Requirement: The deploy carries the harness's prompt, skills and limits
**Reason**: Managed harness prompt, skills and limits are removed.
**Migration**: Configure the custom agent's instructions, tools and invocation limits directly.

### Requirement: The deploy carries the harness's memory
**Reason**: Managed harness memory configuration is removed.
**Migration**: Configure custom runtime state and memory behaviour in the custom agent.

### Requirement: The gateway's token is resolved from the fleet file
**Reason**: The managed credential-provider flow is removed.
**Migration**: Resolve gateway credentials for the custom runtime without writing them to the project.

### Requirement: The gateway's credential provider is created or refreshed
**Reason**: Managed harness credential providers are removed.
**Migration**: Use the custom runtime's gateway credential configuration and runtime role.

### Requirement: A new harness is added with the gateway as its model endpoint
**Reason**: `agentcore add harness` and managed `harness.yaml` are removed.
**Migration**: Deploy the custom Runtime V2 agent instead.

### Requirement: An existing harness is updated in place
**Reason**: Managed harness update flow is removed.
**Migration**: Update the custom Runtime V2 deployment instead.

### Requirement: The deploy runs and reports
**Reason**: The managed harness deployment report is replaced by custom runtime diagnostics.
**Migration**: Report the custom runtime ARN, target, region and endpoint.

### Requirement: The token is never on a command line or in the arguments
**Reason**: The managed CLI credential flow is removed, while the security invariant remains necessary.
**Migration**: Keep credentials out of arguments, output and generated files in the custom deployment.

### Requirement: Deployment never creates a project or writes credentials
**Reason**: Spinloop now deploys the custom runtime, so the old no-resource rule is replaced by scoped resource creation and secret handling.
**Migration**: Provision only the declared custom runtime resources and never write credentials.

### Requirement: The deploy carries the workspace contract
**Reason**: The managed harness prompt contract is replaced by custom runtime workspace behaviour.
**Migration**: Configure the custom agent's S3 workspace contract directly.

### Requirement: The init scaffold carries the workspace store
**Reason**: The managed `agentcore` scaffold is removed.
**Migration**: Generate an `agentcore` scaffold with its required S3 workspace settings.

### Requirement: The deploy checks the workspace bucket before deploying
**Reason**: The managed deployment sequence is replaced by custom runtime provisioning.
**Migration**: Validate the custom runtime's S3 workspace before creating runtime resources.

### Requirement: runtime status
**Reason**: Managed harness status is replaced by custom runtime status.
**Migration**: Read the custom Runtime V2 deployment and runtime ARN.

### Requirement: Status prints the harness's model and endpoint
**Reason**: Managed harness configuration is removed.
**Migration**: Report the custom runtime's model and gateway endpoint.

### Requirement: An unreadable live state still prints what the project carries
**Reason**: The managed CLI status fallback is replaced by custom runtime diagnostics.
**Migration**: Report local custom runtime facts when live status is unavailable.

### Requirement: Verbose adds the harness's configuration and the project's resources
**Reason**: Managed harness configuration and resources are removed.
**Migration**: Report custom runtime limits and deployed resources without secrets.

## ADDED Requirements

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
