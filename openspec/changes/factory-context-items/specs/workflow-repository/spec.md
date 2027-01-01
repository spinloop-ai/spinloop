# Spec Delta

## ADDED Requirements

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
