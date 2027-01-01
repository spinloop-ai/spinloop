# workflow-repository Specification

## Purpose

Provides shareable workflow definitions identified by repository and path, with a machine-local cache and commands for discovering, fetching, inspecting, and removing them.

## Requirements

### Requirement: Qualified workflow identifiers

A workflow ID SHALL identify a Git repository and a relative workflow directory. The CLI SHALL accept GitHub `owner/repo/path` shorthand and Git SSH or HTTPS repository URLs followed by the workflow path; a path-only CLI argument SHALL use `--repo`, defaulting to `github.com/spinloop-ai/spinloop-workflows`.

#### Scenario: Short GitHub ID

- **WHEN** an operator supplies `spinloop-ai/spinloop-workflows/some-workflow`
- **THEN** it resolves to the `spinloop-ai/spinloop-workflows` repository and the `some-workflow` directory

#### Scenario: SSH repository ID

- **WHEN** an operator supplies `git@github.com:another-org/some-workflows/some-workflow`
- **THEN** it resolves to the `git@github.com:another-org/some-workflows` repository and the `some-workflow` directory

#### Scenario: Path uses the selected repository

- **WHEN** an operator supplies a path-only argument with `--repo another-org/some-workflows`
- **THEN** the argument is resolved beneath that repository

#### Scenario: Path uses the official default

- **WHEN** an operator supplies a path-only argument without `--repo`
- **THEN** the argument is resolved beneath `github.com/spinloop-ai/spinloop-workflows`

### Requirement: Isolated machine-local cache

Workflow definitions and their associated files SHALL be cached beneath spinloop's resolved config directory. The cache SHALL distinguish repositories by canonical repository identity and workflows by relative path; pulling or removing one workflow SHALL NOT alter project files or another repository's cache.

#### Scenario: Pull copies the workflow bundle

- **WHEN** a workflow is pulled
- **THEN** its definition and associated files are copied into the cache for that repository and path

#### Scenario: Remove affects only the selected workflow

- **WHEN** a cached workflow is removed
- **THEN** only that workflow's cached directory is removed, leaving other cached workflows and project files untouched

#### Scenario: Config override relocates the cache

- **WHEN** `SPINLOOP_CONFIG_DIR` is set
- **THEN** the workflow cache is created beneath that directory

### Requirement: List available workflows

`spinloop workflow ls` SHALL list the workflow IDs available in the selected repository and identify which are currently cached.

#### Scenario: List before and after pull

- **WHEN** the operator lists workflows before and after pulling one
- **THEN** the list includes every available workflow and changes only the pulled workflow's cached state

### Requirement: Pull a workflow

`spinloop workflow pull` SHALL fetch or refresh the named workflow and its associated files in the selected repository.

#### Scenario: Pull a missing workflow

- **WHEN** the operator pulls a workflow that is not cached
- **THEN** the complete workflow bundle becomes available for factory resolution

#### Scenario: Pull an existing workflow

- **WHEN** the operator pulls a workflow that is already cached
- **THEN** its cached definition and associated files are refreshed from the repository

### Requirement: Remove a cached workflow

`spinloop workflow rm` SHALL remove the named workflow's cached copy without changing the repository or any project file.

#### Scenario: Remove a cached workflow

- **WHEN** the operator removes a cached workflow
- **THEN** a later list marks it uncached and a factory reference can fetch it again

#### Scenario: Remove an uncached workflow

- **WHEN** the operator removes a workflow that is not cached
- **THEN** the command fails naming the workflow ID and does not change other cached workflows

### Requirement: Show a workflow definition

`spinloop workflow show` SHALL print the named workflow's definition, fetching it into the cache when necessary.

#### Scenario: Show a remote workflow

- **WHEN** the operator shows a qualified workflow ID
- **THEN** the command prints the definition from that repository and path

### Requirement: Repository workflow format

Each workflow directory SHALL contain `workflow.yaml` with a workflow name and an ordered `steps` list using the existing workflow step fields. Associated files SHALL remain beside the definition in the cached workflow directory. A missing or invalid definition SHALL fail with the workflow ID and path.

#### Scenario: Valid workflow bundle

- **WHEN** a repository directory contains a valid `workflow.yaml` and associated files
- **THEN** the workflow can be listed, pulled, shown, and resolved by the factory

#### Scenario: Missing definition

- **WHEN** a repository directory has no `workflow.yaml`
- **THEN** listing or pulling that path fails naming the workflow ID and missing file

#### Scenario: Invalid definition

- **WHEN** a repository directory contains an invalid or empty `workflow.yaml`
- **THEN** the command fails before using the workflow and names the ID and fault

### Requirement: Safe workflow paths

Workflow paths SHALL be relative, clean directory paths with no absolute path, `..` component, or symlink escape. Repository fetches SHALL NOT write outside the workflow cache.

#### Scenario: Unsafe path is refused

- **WHEN** an operator supplies an absolute path or a path containing `..`
- **THEN** the command fails without fetching or writing files

#### Scenario: Symlink escape is refused

- **WHEN** a workflow directory contains a symlink that points outside the repository
- **THEN** fetching the workflow fails without copying the external target

### Requirement: Repository workflows can declare context items
A repository `workflow.yaml` SHALL allow an optional top-level `context` list of context-item IDs alongside `name` and `steps`. The IDs SHALL use the same context registry and validation as local workflows, and an existing repository workflow without `context` SHALL remain valid.

#### Scenario: A repository workflow declares context
- **WHEN** a cached repository workflow contains `name`, ordered `steps`, and a `context` list of declared IDs
- **THEN** the factory resolves the workflow with that context selection

#### Scenario: An existing repository workflow remains valid
- **WHEN** a repository `workflow.yaml` contains only `name` and `steps`
- **THEN** it parses and runs without context exactly as before

#### Scenario: A repository workflow names an unknown context ID
- **WHEN** a repository workflow's context list names an ID absent from the factory's context.yaml
- **THEN** the workflow fails before its first launch, naming the workflow and context ID

### Requirement: Repository workflow coordinates exclude credentials and URL query data
A qualified repository workflow reference SHALL use a valid repository/path coordinate without embedded credentials, URL query components, or fragments. SCP coordinates SHALL use exactly one `git` user, a valid host, and one host separator. File URLs SHALL NOT carry userinfo or remote authorities. Malformed or credential-bearing references SHALL be rejected before resolution or hosted staging, and errors SHALL NOT echo their credential or query values.

#### Scenario: A workflow reference contains a token query
- **WHEN** a qualified workflow reference contains a query such as `?token=...`, including a two-component local-looking value
- **THEN** parsing and deploy validation fail rather than stripping or staging the credential-bearing coordinate

#### Scenario: SCP or file coordinates are malformed
- **WHEN** an SCP coordinate has an empty, encoded, or additional user/host component, or a file URL contains userinfo
- **THEN** parsing fails without passing the coordinate to Git or echoing its credential material

#### Scenario: An explicit repository path contains URL components
- **WHEN** a workflow path supplied with `--repo` contains a query, fragment, credential-like separator, escape, or whitespace
- **THEN** path validation rejects it without printing the credential-bearing value

#### Scenario: A host-qualified ID or URL has incomplete or distinct endpoint identity
- **WHEN** a non-GitHub host-qualified ID omits its workflow path, a host-qualified repository omits its owner/repository components, a file URL has a remote authority, or URLs use different ports
- **THEN** parsing rejects incomplete/file references instead of treating them as local paths or GitHub shorthand, and preserves each explicit port in canonical identity and clone source

### Requirement: Repository workflow aliases preserve canonical identity
Equivalent short, host-qualified, HTTPS, and SSH references SHALL share a canonical repository identity without rewriting non-GitHub hosts to GitHub. GitHub host casing SHALL be normalized.

#### Scenario: Repository aliases span hosts
- **WHEN** short, host-qualified, HTTPS, or SSH forms are parsed for the same repository
- **THEN** GitHub aliases share a case-normalized identity and non-GitHub aliases do not become GitHub repositories
