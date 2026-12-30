# Design

## Context

The factory currently loads local workflow names from one `workflows.yaml` map through `internal/factory`. The new repository cache must be shared by that loader and by Cobra commands, while `internal/config` remains the single owner of the machine-local config directory. The workflow step type and validation also need to be shared without creating a package import cycle.

## Goals / Non-Goals

**Goals:**

- Give repository and workflow path one canonical identity across CLI commands and factory items.
- Keep local `workflows.yaml` names and their validation behaviour unchanged.
- Cache complete workflow bundles, including associated files, without writing into a user's project.
- Resolve remote definitions through the same code in both the CLI and factory, with offline-safe completion and actionable errors.

**Non-Goals:**

- Do not change the local `workflows.yaml` grammar or automatically install files into an item's workspace.
- Do not update an already cached repository on every factory start; fetching is for a missing workflow or an explicit `pull`.
- Do not store Git credentials or add a new cloud dependency. Git authentication remains with the user's Git configuration.
- Do not add workflow execution, retry, or workspace-store semantics beyond connecting the existing factory to the resolver.

## Decisions

### Shared workflow model

Move the step and definition types plus validation into a small leaf package, `internal/workflow`. Keep `internal/factory.WorkflowStep` and the existing factory validation entry points as aliases/wrappers so current callers and tests remain source-compatible. `internal/workflowrepo` can then parse remote `workflow.yaml` files using that model, and `internal/factory` can consume the repository resolver without an import cycle.

A remote directory contains `workflow.yaml` with `name` and `steps`; its other regular files are retained as part of the bundle. Local `workflows.yaml` remains a map of names to step lists. Associated files stay in the cache and are not implicitly copied into an item workspace.

### Dispatch-time default

`FactoryConfig` carries the singular `workflow` section as `workflow.default`; it is a workflow name or qualified ID, never a path to `workflows.yaml`. The default is resolved into the run's definition map alongside explicit references, including remote references through the shared cache. Parsing and backlog writes retain the authored item: an item with no `workflow` stays that way in the items file, durable item row, and API view.

Foreground admission makes an effective copy only for the dispatch and its step bookkeeping. Durable dispatch keeps the authored item in `DispatchIntent.Item` and puts the effective workflow in the workflow `Launch`, so the existing authored-item stale-intent check continues to compare the same fields. Default-only items are accepted by the config-aware backlog parser when a default is present; the existing `ParseItems`/`LoadItems` behaviour and the no-default refusal remain unchanged. The hosted supervisor derives the effective workflow from the dispatch launch, while retries, aborts, next-step intents, and log assembly use that same effective workflow without rewriting the backlog.

### Reference grammar

Parse a reference into a repository and a clean relative path. With no explicit `--repo`, a slash-containing shorthand with at least three components is GitHub `owner/repo/path`; the first two components name the repository and the remainder names the workflow. Git SSH and HTTPS forms use the same owner/repository/path split after the repository prefix. A path-only argument uses `--repo`, or the official default when the flag was not explicitly supplied. An explicitly supplied `--repo` makes the positional argument a path unless the argument is itself a full Git URL. This precedence is covered by tests so nested paths and full IDs cannot be silently confused.

Canonicalise GitHub URL spellings to one repository identity for cache lookup, while retaining a display form for output. Reject empty paths, absolute paths, `.`/`..` components, and paths that escape the repository. Local repository paths are accepted by `--repo` for mirrors and tests; factory-facing qualified IDs use the documented Git forms.

### Cache and Git operations

Store each repository beneath `<config.Dir()>/workflows/repositories/<sha256(canonical-repo)>/`, with a small metadata file recording the canonical and display repository forms. The workflow path is the directory below that repository cache. A hash prevents repository names from becoming filesystem paths and keeps different repositories isolated.

Fetch into a temporary directory using the Git executable, validate the selected directory and its definition, copy only regular files and directories without following symlinks, then rename the completed bundle into the cache. Refresh uses the same atomic replacement. This avoids leaving a partial workflow visible after a failed clone or copy. `ls` inspects a temporary checkout so it can list unpulled workflows without caching the whole repository; it prints stable, sorted IDs with cached/available state. `show` ensures the selected bundle is cached and writes only its YAML definition to stdout. `rm` removes only the selected cached directory and reports an error when it is absent.

The resolver memoises definitions for one factory run. Existing items resolve at startup; an item added later resolves at admission, preserving the existing distinction between startup failures and item-level failures.

### CLI and documentation

Add `cmd/spinloop/workflow.go` and register `workflowCmd()` in the root tree. Each subcommand carries its own `--repo` flag, matching the existing command-family pattern. Help and errors follow `cli-ux`: lowercase imperative help, plain British copy, and no usage dump. Completion comes from the Cobra tree; workflow value completion may use cached IDs but never fetches or emits errors during completion.

Add two item examples to the workflows guide: the short GitHub ID and the full SSH ID, with the existing local-name example beside them. Bootstrap the public `spinloop-workflows` repository with `openspec`, `design-build-review`, `bare`, and `bmad` directories, each containing `workflow.yaml` and an associated README or step files. Its README describes the commands as available after this change is merged and released.

## Risks / Trade-offs

- **Git URL/path ambiguity** → Use explicit precedence for `--repo`, support full Git URLs, and test short, SSH, HTTPS, nested-path, and path-only forms.
- **Malicious repository content** → Reject unsafe paths and symlinks, copy only regular files, and stage before atomic cache replacement.
- **Offline or unavailable repositories** → Use any valid existing cache, return an error naming the ID and `spinloop workflow pull`, and keep completion network-free.
- **Concurrent cache updates** → Stage each pull in a unique temporary directory and use atomic renames; do not expose partially copied files.
- **Remote definitions changing during a run** → Memoise each resolved definition for the run and retain the existing recorded-step checks.
- **Public repository creation permissions** → Verify the repository and visibility with `gh` before pushing the bootstrap commit; report any permission failure rather than creating a private substitute.

## Migration Plan

Existing projects need no migration: local workflow names continue through the current loader. The new cache is additive and can be removed by deleting the workflow cache beneath the config directory. After the CLI is released, the public workflow repository README can use the new commands without a compatibility shim. Rolling back the CLI leaves existing local workflows and project files untouched.
