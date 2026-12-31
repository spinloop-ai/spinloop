# Spec Delta

## REMOVED Requirements

### Requirement: The custom runtime command group

**Reason**: The top-level `runtime` command family is removed; factory commands own the custom runtime lifecycle.

**Migration**: Use `spinloop factory init`, `factory bootstrap`, `factory deploy`, and `factory status`.

### Requirement: runtime init creates the custom runtime configuration

**Reason**: The requirement is renamed and its command is consolidated into the factory command family.

**Migration**: Use `spinloop factory init <project-name>`.

### Requirement: runtime init creates the named AgentCore project

**Reason**: The requirement is renamed and its command is consolidated into the factory command family.

**Migration**: Use `spinloop factory init <project-name>`.

### Requirement: runtime deploy suggests init for a missing project

**Reason**: The requirement is renamed and its command is consolidated into the factory command family.

**Migration**: Use `spinloop factory deploy` and `spinloop factory init <project-name>`.

## ADDED Requirements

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

## MODIFIED Requirements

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
