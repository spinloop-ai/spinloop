# Proposal

## Why

Factory workflows currently carry only step prompts, so operators cannot declare reusable agent skills and context repositories or select them from a workflow. This makes workflows difficult to share and gives the custom AgentCore harness no equivalent way to receive the context available to other factory harnesses.

## What Changes

- Add an operator-owned `context.yaml` beside the factory configuration (or beside the items file when no factory configuration is loaded). It declares `skills` and `repos` entries, each with a required `id` and repository `source` using the standard Git forms (`owner/repo`, `git@github.com:owner/repo`, and optional `/path`). IDs are unique across both lists, not merely within one list. A skill source without an explicit path uses the repository's `skills/` directory; an explicit path selects one agentskills.io skill directory. Skill bundles are validated as agentskills.io skills.
- Allow a workflow to declare an optional workflow-level `context` list of context-item IDs in both local and repository workflow definitions. Preserve the existing local step-list form and all launches that do not use context. Unknown, duplicate, or malformed references fail before the affected launch.
- Include commented context registry and workflow examples in the `factory init` boilerplate while keeping `context.yaml` optional and leaving the existing two-file scaffold and overwrite contract unchanged.
- For each selected context item, clone the context repository (or its selected subdirectory) into a factory-owned directory in the item workspace and expose the selected skills through the harness's skill-discovery mechanism. The custom AgentCore runtime receives the same materialised workspace and loads the skills before invoking the agent. Context is not treated as agent work or synced back as user changes.
- Cover bare, Docker, Fargate, and custom AgentCore dispatch, including recovery and hosted factory staging. Hosted execution must not depend on the operator's machine-local Git cache, and context files or packages must not contain credentials.

## Capabilities

### New Capabilities

- `factory-context`: the `context.yaml` schema, globally unique context-item IDs, repository/skill coordinate parsing and validation, and context materialisation into item workspaces.

### Modified Capabilities

- `work-workflows`: workflow-level context-item references and backward-compatible workflow definition parsing.
- `workflow-repository`: repository workflow definitions may declare context-item references.
- `agent-dispatch`: context repositories and skills are delivered to every factory dispatch backend.
- `runtime-deploy`: the generated custom AgentCore application loads materialised skills and context from its attempt workspace.
- `factory-lambda-hosting`: hosted deployment stages the context configuration and required context assets for the API, Fargate supervisors and AgentCore dispatcher without secrets.

## Impact

Affected areas include `internal/factory`, the workflow and workflow-repository packages, a new context-item package, dispatch backends, `internal/runtime` and the embedded TypeScript harness, hosted factory staging/CDK assets, documentation, and tests. Fetching or materialising context requires Git/network access where the source is remote; hosted execution needs an explicit staged or fetchable source rather than relying on local cache state.
