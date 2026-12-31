# Spec Delta

## MODIFIED Requirements

### Requirement: runtime init creates the custom runtime configuration

`spinloop runtime init <project-name>` SHALL create `factory.yaml` and `workflows.yaml` with an active `agentcore` configuration and no managed harness scaffold. Existing configuration files SHALL be refused unless `--overwrite` is supplied. `--overwrite` SHALL replace both files, and the former `--force` flag SHALL NOT be accepted.

#### Scenario: Init creates the custom scaffold
- **WHEN** the operator runs `spinloop runtime init myproject` in a directory with no configuration files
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

## ADDED Requirements

### Requirement: runtime init creates the named AgentCore project

`spinloop runtime init <project-name>` SHALL create an empty AgentCore project with that name through the AgentCore CLI. An existing named project SHALL be refused unless `--overwrite` is supplied. `--overwrite` SHALL replace the named project with a new empty project without deleting deployed AWS resources.

#### Scenario: Init creates the named project
- **WHEN** the operator runs `spinloop runtime init myproject` and no project with that name exists
- **THEN** an empty AgentCore project named myproject is created before the configuration is written

#### Scenario: An existing project is protected
- **WHEN** the named project already exists and `--overwrite` is not supplied
- **THEN** the command fails naming `--overwrite` and leaves the project and configuration files untouched

#### Scenario: Overwrite replaces the project scaffold
- **WHEN** the named project already exists and the operator supplies `--overwrite`
- **THEN** the named project is replaced with a new empty project and no deployed AWS resource is deleted

### Requirement: runtime deploy suggests init for a missing project

When `runtime deploy` names a project that does not exist or lacks `agentcore/agentcore.json`, it SHALL fail with a hint to run `spinloop runtime init <project-name>` using the supplied project name. Deploy SHALL NOT create the project itself.

#### Scenario: Missing project directory suggests init
- **WHEN** the operator passes a nonexistent project directory to `runtime deploy`
- **THEN** the error suggests `spinloop runtime init <project-name>` with that project name

#### Scenario: Missing project marker suggests init
- **WHEN** the project directory exists but has no `agentcore/agentcore.json`
- **THEN** the error suggests `spinloop runtime init <project-name>` instead of requiring manual project creation
