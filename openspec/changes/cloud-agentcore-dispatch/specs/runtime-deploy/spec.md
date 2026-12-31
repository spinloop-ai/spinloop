# Spec Delta

## REMOVED Requirements

### Requirement: The custom runtime command group
**Reason**: The top-level `runtime` command family is removed; factory commands own the custom runtime lifecycle.
**Migration**: Use `spinloop factory init`, `factory bootstrap`, `factory deploy`, and `factory status`.

## ADDED Requirements

### Requirement: The factory custom runtime command group

`spinloop factory` SHALL provide `init`, `bootstrap`, `deploy`, `status`, and `destroy` for the factory-owned custom AgentCore Runtime V2 lifecycle. No command SHALL invoke managed harness creation or `InvokeHarness` deployment flows.

#### Scenario: A bare factory shows help
- **WHEN** the operator runs `spinloop factory` without a subcommand
- **THEN** help is shown and nothing is deployed

#### Scenario: Deploy targets the custom runtime
- **WHEN** the operator runs `spinloop factory deploy` with `dispatch: agentcore`
- **THEN** the command deploys the custom Runtime V2 agent rather than a managed harness

## MODIFIED Requirements

### Requirement: runtime init creates the custom runtime configuration

`spinloop factory init` SHALL create `factory.yaml` and `workflows.yaml` with an active `agentcore` configuration and no managed harness scaffold. An existing `factory.yaml` SHALL be refused unless `--force` is supplied.

#### Scenario: Init creates the custom scaffold
- **WHEN** the operator runs `spinloop factory init` in an empty directory
- **THEN** both files are created with the custom runtime configuration and no managed harness configuration

#### Scenario: An existing configuration is protected
- **WHEN** factory.yaml already exists and `--force` is not supplied
- **THEN** the command fails naming `--force` and leaves the file untouched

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
