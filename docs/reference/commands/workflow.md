# spinloop workflow

Manage [repository-backed workflows](../../guides/workflows.md) in spinloop's
machine-local cache. A workflow is identified by its Git repository and its
directory within that repository, so the same definition can be shared by
different projects.

```sh
spinloop workflow ls
spinloop workflow pull spinloop-ai/spinloop-workflows/design-build-review
spinloop workflow show spinloop-ai/spinloop-workflows/design-build-review
spinloop workflow rm spinloop-ai/spinloop-workflows/design-build-review
```

## Repositories and workflow IDs

The default repository is
[`spinloop-ai/spinloop-workflows`](https://github.com/spinloop-ai/spinloop-workflows).
Every subcommand accepts `--repo` to select another Git repository or a local
Git mirror:

```sh
spinloop workflow ls --repo another-org/some-workflows
spinloop workflow pull openspec --repo another-org/some-workflows
spinloop workflow pull some-workflow --repo git@github.com:another-org/some-workflows
```

A path-only argument uses `--repo`, or the official default when the flag is
absent. A fully qualified ID names both parts directly:

- `spinloop-ai/spinloop-workflows/some-workflow` — GitHub shorthand
- `git@github.com:another-org/some-workflows/some-workflow` — SSH repository
  and path
- `https://github.com/another-org/some-workflows/some-workflow` — HTTPS form

Nested workflow paths are supported. Paths must be relative and clean; absolute
paths, `..` components, and symlink escapes are refused.

## Commands

- `spinloop workflow ls` (or `list`) prints each available workflow ID and a
  tab-separated state: `cached` or `available`.
- `spinloop workflow pull <workflow>...` fetches or refreshes the named
  workflow and its associated files. It accepts more than one workflow.
- `spinloop workflow show <workflow>` prints only the workflow's `workflow.yaml`
  to stdout, fetching it first when necessary. Fetch progress goes to stderr.
- `spinloop workflow rm <workflow>...` (or `remove`) deletes only the selected
  cached bundles. It does not change the repository or any project file.

Each repository workflow directory contains `workflow.yaml` with a `name` and
an ordered `steps` list. Steps use the same `name`, exactly one of `prompt` or `run`, and optional
`tags` fields as [local workflow definitions](../../guides/workflows.md). Other
files in the directory are retained with the cached bundle.

## Cache location

Pulled workflows live beneath spinloop's resolved config directory, under
`workflows/`. `SPINLOOP_CONFIG_DIR` overrides that location just as it does for
other spinloop-owned state. The cache is machine-local; pulling never installs
files into the current project. If a repository cannot be fetched, the error
names the workflow ID and the `spinloop workflow pull` command to retry.

Factory items can use the same qualified IDs in their `workflow` field. See
[Workflows](../../guides/workflows.md) for local and repository-backed examples.
