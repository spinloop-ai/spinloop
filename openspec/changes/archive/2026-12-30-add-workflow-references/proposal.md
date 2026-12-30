# Proposal

## Why

Workflow definitions are currently confined to a project's `workflows.yaml`, so a useful design/build/review or delivery process cannot be shared as a versioned, repository-backed resource. Work items also need a stable reference that identifies both the repository and the workflow within it, rather than relying on a name that only exists in one local file.

## What Changes

- Create the public `github.com/spinloop-ai/spinloop-workflows` repository, with one directory per workflow and its associated files. Bootstrap `openspec`, `design-build-review`, `bare`, and `bmad`, plus a README explaining the released CLI usage.
- Add a `spinloop workflow` command group with `ls`, `pull`, `rm`, and `show`. Each subcommand accepts `--repo`, defaulting to `github.com/spinloop-ai/spinloop-workflows`, and manages workflows in spinloop's machine-local config cache.
- Accept workflow IDs that identify both repository and path, including the short form `spinloop-ai/spinloop-workflows/some-workflow` and the SSH form `git@github.com:another-org/some-workflows/some-workflow`. A path-only CLI argument uses `--repo` or the official default.
- Let a factory item's `workflow` field name a qualified remote workflow ID. The factory resolves it through the same cache, fetching the repository when needed; existing local names from `workflows.yaml` continue to work unchanged.
- Add a `workflow.default` setting to `factory.yaml`. At dispatch, an item with no explicit `workflow` inherits that default as a local `workflows.yaml` name or qualified repository/path ID; an item's own workflow always wins, and no default means no assignment. The authored backlog and its API views do not acquire the default. With a default configured, an item carrying neither instructions nor a workflow may use it; without one, the existing refusal remains.
- Add documentation and runnable examples in the spinloop repository showing both the short and SSH ID forms, alongside the existing local-definition form and the default-workflow setting.

## Capabilities

### New Capabilities

- `workflow-repository`: repository/path workflow IDs, repository caching, and the `spinloop workflow` management commands.

### Modified Capabilities

- `work-workflows`: factory items may reference a qualified repository/path workflow as well as a local `workflows.yaml` name.
- `fleet-factory`: work-item validation and admission accept the qualified workflow reference form.
- `config-location`: the machine-local workflow repository cache lives beneath the single resolved spinloop config directory.

## Impact

Adds an internal workflow repository/cache package, Cobra commands and completion integration, factory workflow resolution, tests, user documentation, and examples. Bootstraps a new public GitHub repository containing workflow definitions and its usage README. Uses the existing Git executable and Go/YAML dependencies; no new cloud service or credential storage is required.
