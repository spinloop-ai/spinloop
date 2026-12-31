# Spec Delta

## ADDED Requirements

### Requirement: The generated application is self-contained and config-driven
The generated application SHALL include its Node.js source and a spinloop-managed `spinloop.config.json` written at deploy time. Deployment-specific non-secret values SHALL be read from that file or the runtime environment, not substituted into TypeScript source.

#### Scenario: Deploy writes configuration data
- **WHEN** spinloop writes a custom runtime scaffold
- **THEN** the application contains the configuration file and placeholder-free TypeScript source

#### Scenario: The generated app is self-contained
- **WHEN** the generated application directory is used independently of the spinloop source tree
- **THEN** its entrypoint and config loader resolve the application files without repository templates

### Requirement: Deploy-time harness source is version matched
Runtime deploy SHALL download the production `harness/` subtree from `spinloop-ai/spinloop` on GitHub at the ref matching the running CLI version. An explicit `--ref` SHALL override that default, and source retrieval SHALL finish before AWS provisioning.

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
