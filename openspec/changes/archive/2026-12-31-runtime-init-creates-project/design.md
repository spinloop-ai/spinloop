# Design

## Context

`runtime init` currently writes `factory.yaml` and `workflows.yaml` and uses `--force` to replace them. `runtime deploy` requires an existing AgentCore project and does not create one. The AgentCore CLI already provides the empty-project creation flow, so init can use that flow without introducing a managed harness or a second project scaffold.

## Goals / Non-Goals

**Goals:**

- Make `spinloop runtime init <project-name>` create the named empty AgentCore project and the custom runtime configuration.
- Refuse an existing named project or configuration file unless `--overwrite` is supplied.
- Use `--overwrite` for both project-scaffold and configuration replacement, replacing the old `--force` flag.
- Keep `runtime deploy` and its existing-project requirement unchanged.

**Non-Goals:**

- Do not deploy the project or create a managed harness during init.
- Do not delete deployed AWS resources during overwrite; overwrite is limited to the local project scaffold and generated configuration files.
- Do not silently overwrite an existing project or configuration file.

## Decisions

- **Positional project name:** require `<project-name>` and pass it to the AgentCore CLI's empty-project creation flow. Invalid names and CLI failures are returned before configuration is written.
- **Creation seam:** invoke `agentcore create --name <project-name> --template empty` through an injectable command runner so tests can verify creation without invoking AWS.
- **Existence boundary:** treat the named local project directory/CLI project as the existence check. Do not inspect or delete deployed AWS resources as part of init.
- **Overwrite scope:** with `--overwrite`, replace only the named local project scaffold and the two generated configuration files. Without it, preflight both the project and configuration before making changes.
- **Flag rename:** use `--overwrite` everywhere in init help, validation, tests and documentation. Do not retain `--force` as an alias.
- **Failure ordering:** preflight existing project and configuration state first. Create the project before writing configuration so a failed project creation leaves existing configuration untouched.
- **Missing-project hint:** when `runtime deploy` names a nonexistent project or one without `agentcore/agentcore.json`, return an error suggesting `spinloop runtime init <project-name>` with the supplied name. Deploy must not create the project itself.

## Risks / Trade-offs

- **Local overwrite can remove a project scaffold** → require the explicit `--overwrite` flag, scope replacement to the named project and two generated files, and leave deployed AWS resources untouched.
- **AgentCore CLI validation can differ by version** → surface the CLI error and cover name validation and creation failures with command-runner tests.
- **A later configuration write can fail after project creation** → preflight configuration paths and report partial initialization clearly; clean up only a newly created project when safe.

## Migration Plan

Operators changing from the old interface pass the project name positionally and replace `--force` with `--overwrite`. Existing deployed projects and `runtime deploy` behavior are unchanged.
