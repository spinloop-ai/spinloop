# factory-context Specification

## Purpose

Defines operator-owned factory context items and the rules for turning selected skills and repositories into isolated, harness-visible workspace content.

## Requirements

### Requirement: Context file declares typed items with globally unique IDs
The factory SHALL read `context.yaml` beside `factory.yaml`, or beside the items file when no factory configuration is loaded. It SHALL accept `skills` and `repos` lists whose entries each require a non-empty `id` and `source`. IDs SHALL be safe as a single path component and unique across both lists.

#### Scenario: A skill and repository with different IDs load
- **WHEN** context.yaml declares one skill and one repository with distinct IDs and valid sources
- **THEN** the run holds both context items

#### Scenario: An ID is duplicated across types
- **WHEN** a skill and a repository use the same ID
- **THEN** the command fails before work, naming context.yaml and the duplicated ID

#### Scenario: An entry lacks required fields
- **WHEN** an entry omits its ID or source
- **THEN** the command fails before work, naming the entry and missing field

#### Scenario: An ID is unsafe as a path component
- **WHEN** a context ID contains a path separator or dot segment
- **THEN** the command fails before work without writing outside the context directory

#### Scenario: No context file changes nothing
- **WHEN** context.yaml is absent
- **THEN** no context items are loaded and launches without workflow context behave as before

### Requirement: Context sources use standard Git coordinates
Context sources SHALL accept GitHub `owner/repo`, host-qualified `host/owner/repo`, SSH `git@host:owner/repo`, and HTTPS repository forms, with an optional clean relative path. A repository source with a path SHALL select that subdirectory; an omitted path SHALL select the repository root. A skill source with no path SHALL use the repository's `skills/` directory; an explicit skill path SHALL select one skill directory.

#### Scenario: A repository-only skill source uses the skills directory
- **WHEN** a skill source names only `git@github.com:owner/repo`
- **THEN** it resolves to that repository's `skills/` directory

#### Scenario: An explicit skill path selects its directory
- **WHEN** a skill source names `git@github.com:owner/repo/some-path/more-path`
- **THEN** it resolves to exactly `some-path/more-path` in that repository

#### Scenario: An unsafe or credential-bearing source is refused
- **WHEN** a source contains an absolute path, a `..` component, or embedded credentials
- **THEN** the command fails before fetching or writing files

### Requirement: Skill sources contain agentskills.io skills
Every skill discovered from a selected source SHALL contain a valid `SKILL.md` with agentskills.io frontmatter and SHALL be copied as a complete skill directory without symlink escape. The implicit `skills/` directory SHALL be treated as a bundle root whose immediate child skill directories are discovered.

#### Scenario: A valid skill is discovered
- **WHEN** the selected source contains a skill directory with valid `SKILL.md` frontmatter
- **THEN** that complete skill directory is available for materialisation

#### Scenario: A skill is missing its definition
- **WHEN** a discovered skill directory has no `SKILL.md`
- **THEN** the launch fails before the harness starts, naming the context item and path

#### Scenario: A skill has invalid frontmatter
- **WHEN** a `SKILL.md` lacks required agentskills.io fields or has an invalid name
- **THEN** the launch fails before the harness starts, naming the skill and fault

#### Scenario: A skill contains a symlink escape
- **WHEN** a selected skill directory contains a symlink pointing outside the repository
- **THEN** materialisation is refused without copying the external target

### Requirement: Selected context is materialised in the item workspace
When a workflow selects context IDs, the factory SHALL clone each selected repository beneath a factory-owned context directory in the item workspace and expose the selected skills through the workspace skills directory. The mapping from context ID to directory SHALL be traversal-safe and collision-free.

#### Scenario: A selected repository is visible to the harness
- **WHEN** a workflow selects a context repository and its item launches
- **THEN** the repository is present beneath the item workspace's factory-owned context directory

#### Scenario: Selected skills are visible to the harness
- **WHEN** a workflow selects a skill context item and its item launches
- **THEN** the skill is present beneath the workspace skills directory

#### Scenario: Selected skill names collide
- **WHEN** two selected context items contain skills with the same agentskills.io name
- **THEN** the launch fails naming both context items rather than overwriting one skill

#### Scenario: A context ID cannot escape its directory
- **WHEN** a context ID would produce a path outside the factory-owned context directory
- **THEN** materialisation is refused rather than writing the repository elsewhere

### Requirement: Context materialisation is launch-scoped and non-destructive
Context SHALL be materialised after workspace mirror-in and before startup or harness execution, SHALL NOT overwrite existing item files, and SHALL be excluded from workspace sync-back. A source or destination collision SHALL fail the affected launch, naming the context ID.

#### Scenario: An existing item file is not overwritten
- **WHEN** the item workspace already contains a file at a context destination
- **THEN** the launch fails naming the context ID and the factory does not overwrite the file

#### Scenario: Context is available on a retry
- **WHEN** an attempt is retried after a workspace mirror-in
- **THEN** the selected context is materialised again before the harness starts

#### Scenario: Context is not saved as user work
- **WHEN** an attempt finishes successfully
- **THEN** the workspace snapshot does not acquire the factory-owned context files

### Requirement: Workflow context references resolve exactly once
Every context ID named by a workflow SHALL resolve to exactly one item declared in context.yaml. Unknown IDs and duplicate references within one workflow SHALL fail before the workflow's first launch, naming the workflow and ID.

#### Scenario: An unknown context ID is refused
- **WHEN** a workflow names an ID absent from context.yaml
- **THEN** the command fails before the workflow's first launch, naming the workflow and ID

#### Scenario: A context ID is repeated within a workflow
- **WHEN** a workflow lists the same context ID twice
- **THEN** the command fails before the first launch, naming the duplicated ID

#### Scenario: A declared context ID resolves
- **WHEN** a workflow lists IDs declared in context.yaml
- **THEN** each referenced item is selected for materialisation

### Requirement: Context configuration excludes credentials
context.yaml SHALL NOT contain credential values, and source coordinates SHALL NOT embed credentials. Context assets staged for hosted execution SHALL NOT carry factory or gateway tokens.

#### Scenario: A credential-bearing coordinate is refused
- **WHEN** a source URL contains a password or other credential
- **THEN** the command fails before fetching or staging the source

#### Scenario: A token is not staged with context
- **WHEN** hosted deployment stages context configuration while tokens are supplied through the environment
- **THEN** neither token value appears in the staged context files or packages
