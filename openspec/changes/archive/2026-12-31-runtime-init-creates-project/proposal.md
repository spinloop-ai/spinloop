# Proposal

## Why

`spinloop runtime init` currently writes configuration but requires the operator to create the AgentCore project separately, making the first-run flow unnecessarily fragile. The init command should own project scaffolding while deployment remains an explicit, guarded operation.

## What Changes

- `spinloop runtime init` accepts a positional project name and creates an empty AgentCore project through the AgentCore CLI before writing the custom runtime configuration.
- An existing named project is refused unless `--overwrite` is supplied.
- `--overwrite` also replaces an existing `factory.yaml` and `workflows.yaml`; it replaces the old `--force` flag for those configuration files.
- `runtime init` now takes a positional project name, and `--force` is renamed to `--overwrite`.
- `runtime deploy` continues to require an existing project and does not silently create or replace one. When the named project is missing, its error suggests running `spinloop runtime init <project-name>`.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `runtime-deploy`: `runtime init` takes a project name, creates the project, and uses `--overwrite` for project and configuration replacement.

## Impact

- `cmd/spinloop/runtime.go`: positional argument parsing, project creation and overwrite flow, missing-project hint, flag rename, and getting-started text.
- `cmd/spinloop/runtime_test.go` and related CLI tests: project creation, existing-project refusal, `--overwrite`, configuration replacement, and custom-runtime scaffold behavior.
- `docs/commands/runtime.md` and generated init guidance.
- The AgentCore CLI remains an external dependency; no managed harness deployment flow is introduced.
