# Spec Delta

## ADDED Requirements

### Requirement: Hosted deployment stages context configuration and assets
`spinloop factory deploy` SHALL stage `context.yaml` and the context assets required by hosted workflows under sanitized configuration or an immutable shared artifact store, and SHALL make them available to the hosted API, Fargate supervisors and AgentCore dispatcher. Hosted execution SHALL NOT rely on the operator's machine-local Git cache.

#### Scenario: Context configuration is staged
- **WHEN** hosted deployment uses a workflow with selected context
- **THEN** context.yaml and the required context assets are staged for the API and supervisors

#### Scenario: A missing context source stops deployment
- **WHEN** a required context asset cannot be staged or fetched
- **THEN** deployment fails before runtime deployment, workspace/log probes, secret creation or CDK changes, naming the context ID and source

#### Scenario: A staging input or binary is invalid
- **WHEN** an input is a dangling or non-regular link, an existing runtime metadata record is invalid, or the bootstrap binary cannot be prepared
- **THEN** deployment fails before runtime deployment, probes, secret creation or CDK changes

#### Scenario: A cold hosted start needs no local Git cache
- **WHEN** a hosted supervisor starts on a fresh host without the operator's Git cache
- **THEN** it uses the staged or immutable remote context source

### Requirement: Hosted deployment stages resolved qualified workflows
`spinloop factory deploy` SHALL stage a sanitized resolved-workflow sidecar for each qualified item or default workflow reachable from the authored backlog. Hosted loading SHALL overlay it on the authored local workflows and use a staged resolver that never falls back to Git. A qualified reference missing from the sidecar SHALL fail closed with redeployment guidance.

#### Scenario: A qualified workflow is staged without authored local YAML
- **WHEN** a hosted item or default names a qualified repository workflow and no local workflows file exists
- **THEN** the resolved definition is staged and available to the hosted API, supervisors and dispatcher

#### Scenario: An unused qualified-looking YAML entry is present
- **WHEN** a workflows file contains a qualified-looking entry that no item or default references
- **THEN** that entry is not staged in the resolved-workflow sidecar

#### Scenario: A late qualified reference is absent from the sidecar
- **WHEN** durable state later encounters a qualified workflow not present in the staged sidecar
- **THEN** admission fails rather than creating a machine-local Git cache or fetching the repository

#### Scenario: A deploy plan is dry-run or declined
- **WHEN** a plan contains a qualified repository workflow
- **THEN** planning and declining do not resolve it or write a machine-local Git cache

### Requirement: Hosted workflow resolution never trusts authored qualified entries
Hosted loading SHALL exclude authored qualified keys from the local definition map and SHALL consult the staged resolver for every qualified reference, including defaults and late durable references. Equivalent aliases SHALL carry identical definitions; conflicting aliases SHALL fail closed.

#### Scenario: An unused authored qualified key is present
- **WHEN** a later durable item names a qualified key omitted from the sidecar
- **THEN** the authored definition is not used and admission fails with redeployment guidance

#### Scenario: A qualified default has an authored key
- **WHEN** the default names a qualified repository workflow
- **THEN** the resolver supplies the definition rather than trusting the authored key

#### Scenario: A qualified default and item use different repositories
- **WHEN** an item workflow is resolved before a distinct qualified default workflow
- **THEN** the item definition remains in the effective map and staged sidecar

#### Scenario: Equivalent staged aliases disagree
- **WHEN** short, host-qualified, HTTPS, or SSH forms name the same workflow with different definitions
- **THEN** staged resolution fails closed

#### Scenario: Aliases use different hosts or host casing
- **WHEN** non-GitHub hosts or differently cased GitHub hosts are accepted as aliases
- **THEN** their canonical repository identities are preserved or normalized without rewriting one host to another

### Requirement: Hosted AgentCore dispatch uses staged context without probing

The hosted AgentCore dispatcher SHALL reattach process-local staged assets to the recorded effective launch before creating an attempt context bundle. It SHALL NOT fall back to Git or open the log-mirror probe. Its only workspace S3 permission for this delivery SHALL be `s3:PutObject` on `<workspace-prefix>/attempts/*/context.tar.gz`.

#### Scenario: A hosted AgentCore attempt receives immutable context

- **WHEN** a durable launch records context but omits process-local asset paths
- **THEN** the dispatcher reattaches the staged assets and uploads the bundle without reading, enumerating or probing workspace objects

#### Scenario: A staged asset is missing

- **WHEN** the staged asset required by the recorded manifest is absent
- **THEN** dispatch fails rather than cloning the source or invoking without context

### Requirement: Hosted supervisors materialise context after workspace mirror-in
Each hosted supervisor SHALL materialise the attempt's selected context after S3 workspace mirror-in and before startup or harness execution, and SHALL exclude context from workspace sync-back.

#### Scenario: A Fargate harness receives context
- **WHEN** a hosted workflow attempt launches with selected context
- **THEN** the harness sees the context in its attempt workspace before startup

#### Scenario: A hosted retry receives context
- **WHEN** a hosted attempt is retried after workspace mirror-in
- **THEN** the selected context is materialised again before the harness starts

#### Scenario: Hosted context is not saved as user work
- **WHEN** a hosted attempt finishes successfully
- **THEN** the synced workspace snapshot does not acquire factory-owned context files

### Requirement: Hosted context staging excludes secrets
Hosted context staging SHALL NOT include factory or gateway tokens, AWS credentials, operator credential files, or credential-bearing source coordinates. Synthesized templates and staged packages SHALL contain only non-secret references.

#### Scenario: Environment tokens do not enter context assets
- **WHEN** hosted deployment stages context while factory and gateway tokens are supplied through the environment
- **THEN** neither token value appears in the ZIP, context assets, or synthesized template

#### Scenario: Structured content uses escapes or multiple documents
- **WHEN** a staged JSON or YAML value represents a known secret using JSON escapes, YAML escapes, aliases, duplicate keys, malformed comments, or a later document
- **THEN** decoded secret scanning refuses the artifact or rejects the ambiguous structured input

#### Scenario: Sensitive YAML uses nested values or comments
- **WHEN** a sensitive YAML key contains a sequence, mapping, alias, mapping key, whitespace variant, malformed flow fragment, or comment assignment
- **THEN** its nested values are collected for redaction and comments are not staged

#### Scenario: Structured input is malformed or ambiguous
- **WHEN** staged JSON or YAML is malformed, has duplicate keys (including aliased or numeric/string key collisions), uses normalized identity aliases, or an authored file contains multiple YAML documents
- **THEN** staging or loading refuses the input instead of selecting a last value or dropping content

#### Scenario: YAML aliases expand excessively
- **WHEN** nested aliases would exceed the staging node, alias, or byte budget
- **THEN** staging fails with a bounded-expansion error

#### Scenario: AgentCore gateway settings are staged
- **WHEN** `dispatch-agentcore-gateway-token-env` names a variable and related gateway, region, or target fields are present
- **THEN** the variable name is preserved and known secrets in executable fields are refused rather than rewritten

#### Scenario: Authored identity contains a known secret
- **WHEN** an item ID, workflow or step name, tag, context ID, directory, source coordinate, or other executable identity contains a known secret
- **THEN** staging refuses it instead of rewriting the identity through redaction

#### Scenario: YAML aliases cross a sensitive or filtered node
- **WHEN** an anchored value is redacted or a qualified workflow is removed while another node aliases it
- **THEN** staging expands or rejects the alias so no dangling anchor or malformed YAML is emitted

#### Scenario: A credential-bearing context source is refused
- **WHEN** a context source embeds a credential
- **THEN** deployment fails before staging or provisioning, naming the context ID and source

#### Scenario: A workflow reference contains URL credentials or query data
- **WHEN** a qualified workflow reference embeds credentials, a query, or a fragment
- **THEN** deployment refuses it before the reference can be copied into a staged artifact

#### Scenario: A credential-bearing reference is rejected
- **WHEN** validation, durable resolution, staged resolution, API validation, or outbox validation rejects a credential-bearing reference, including a local-looking query reference or malformed SCP/file coordinate
- **THEN** the error does not echo the credential or query value

### Requirement: Supervisor launch references have object-scoped read access
The supervisor task role SHALL be granted `s3:GetObject` only on `<workspace-prefix>/attempts/*/launch.json` for staged foreground launch documents. It SHALL NOT receive bucket-wide `s3:ListBucket` or launch-object write permission; the foreground host's upload identity needs the corresponding object-scoped `s3:PutObject` grant.

#### Scenario: A supervisor can fetch only an attempt launch object
- **WHEN** a supervisor fetches a referenced foreground launch
- **THEN** its IAM grant is limited to the configured workspace's attempt launch objects and does not enumerate the bucket
