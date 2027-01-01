# Design

## Context

See `proposal.md` for motivation. Local workflows currently use a map of names to step lists, repository workflows use `name` and `steps`, and foreground, durable, and hosted launch assembly are separate paths. Workspace mirror-in happens before a launch, while the custom AgentCore runtime owns a remote S3 workspace mirror. The agreed delivery model is standard Git coordinates, one explicit skill directory per skill source, an implicit `skills/` bundle root, and context cloned into the attempt workspace.

The design must preserve no-context launches, prevent symlink/path escape, keep credentials out of configuration and packages, and make foreground, recovery, and hosted attempts agree on the selected context.

## Goals / Non-Goals

**Goals:**

- Use one context registry and one resolved context manifest for local and repository workflows and every dispatch backend.
- Materialise real repository and skill files in the attempt workspace, including remote AgentCore attempts.
- Keep context identity stable across workflow steps, retries, and hosted recovery.
- Stage hosted context assets without depending on the operator's Git cache.

**Non-Goals:**

- No prompt-only skill delivery and no new managed AgentCore harness configuration.
- No rewriting authored items, item API rows, or existing workflow files.
- No context repositories or materialised skills in workspace sync-back.
- No new revision-pinning syntax, arbitrary local paths, or credential-bearing source coordinates.

## Decisions

### 1. Parse context and workflow definitions without breaking existing files

`context.yaml` contains `skills` and `repos` lists of `{id, source}` entries. IDs are safe single path components and are validated in one registry across both types. The context parser reuses the workflow repository's canonical repository and safe-path rules, but has its own optional-path grammar because workflow IDs require an explicit path while context sources do not.

Local `workflows.yaml` accepts both the legacy list form and an object form with `steps` and optional `context`. Repository `workflow.yaml` adds the same optional top-level `context`. The `factory init` boilerplate includes commented registry and workflow examples, but does not create `context.yaml` or enable context implicitly. An omitted skill path treats `skills/` as a bundle root and discovers its immediate child skill directories; an explicit path selects one skill directory. Every discovered skill is validated as an agentskills.io `SKILL.md` bundle before use.

**Alternatives considered:** replacing the legacy local schema outright was rejected because it would break existing workflows. Per-step context lists were rejected because the requested selection is workflow-level.

### 2. Resolve a context manifest once and carry it with the effective launch

Resolving a workflow's IDs produces a canonical manifest containing each item's type, canonical repository, selected path, resolved commit, skill names, destination, and content hash. The manifest hash is part of the effective launch identity. Authored items and public item rows do not acquire context fields; the internal launch copy and durable `DispatchIntent.Launch` carry it instead.

Both foreground workflow admission and durable/hosted launch recomputation use the same manifest. Retries reuse the recorded commits and hash. A changed context list, source, or resolved content under recorded step progress fails the item rather than mixing context versions. This also lets stale-intent and attempt-claim checks reject a launch whose context no longer matches.

**Alternatives considered:** re-fetching at each step was rejected because a repository can move between steps. Injecting context only into the final prompt was rejected because it would diverge across backends and would not provide files or skill tools.

### 3. Use a factory-owned, non-destructive workspace layout

Context repositories are cloned beneath `.spinloop/context/<id>/`. Skills are copied beneath `.agents/skills/<skill-name>/`; a skill context item contributes only its selected skill directories, while a repository context item contributes its selected repository path (the repository root when no path is given). Two selected skills with the same agentskills.io name fail the launch instead of overwriting one another.

Bare, Docker, and Fargate materialise the manifest after workspace mirror-in and before startup scripts or the harness. Existing destination files are never overwritten. Sync-back excludes the exact factory-owned context tree and the exact materialised skill directories, not the whole `.agents` tree, so unrelated user files remain unaffected.

**Alternatives considered:** cloning at the workspace root was rejected because repository names can collide with item work. Excluding all of `.agents` was rejected because it would also hide user-authored skills from sync-back.

### 4. Deliver AgentCore context as an attempt-scoped bundle

The factory host cannot write into the AgentCore runtime's remote scratch directory. For AgentCore dispatch, the factory creates a symlink-safe tar bundle from the manifest, uploads it beneath the attempt's existing workspace S3 prefix, and adds an optional non-secret bundle location and context hash to the invocation. The runtime extracts it after workspace mirror-in and before `runAgent`, using the same real-path and link confinement as workspace snapshots. It then loads skills before `agent.invoke`.

The final workspace sync excludes the same exact context paths, so the bundle does not become canonical user state. The invocation schema, generated scaffold, and scaffold contract version are updated together. A context-enabled attempt on an older runtime fails with redeployment guidance; invocations without context remain compatible with the existing payload.

**Alternatives considered:** runtime Git fetching was rejected because it would need credentials and would not be reproducible on hosted/private sources. Inline prompt or base64 delivery was rejected because it would bloat prompts and bypass workspace confinement. A host-mounted workspace was not available for AgentCore.

### 5. Stage hosted context as immutable assets

`spinloop factory deploy` stages `context.yaml` and the required context bundles either in sanitized configuration or an immutable shared artifact store. The hosted API, Fargate supervisors and AgentCore dispatcher resolve the same manifest; supervisors materialise it after S3 workspace mirror-in, and the dispatcher reattaches staged assets when creating attempt bundles. Qualified item and default workflows reachable from the authored backlog are captured in a separate sanitized resolved-workflow sidecar without discarding item definitions while resolving a default. The staged authored YAML retains only local names; hosted loading excludes authored qualified keys and consults the staged resolver for every qualified reference, including defaults and late durable references. Equivalent aliases must agree and conflicts fail closed, including when the sidecar is absent; non-GitHub hosts retain their identity and GitHub host casing is normalized. Dry-run and declined plans do not resolve or fetch repository workflows. Source, existing runtime metadata, binary, context, and decoded-secret preparation completes before runtime deployment or access probes; runtime-generated metadata is validated immediately after the runtime phase and finalized with the ZIP. YAML aliases are expanded where safe within fixed node, alias, and byte budgets, hosted workflow aliases and merge keys are rejected, authored and repository-definition loaders reject multiple documents and duplicate keys using string-key identity, including aliased and numeric/string collisions, structured scans reject malformed or normalized-alias input, explicit URL ports remain in repository identity, downstream workflow diagnostics use safe labels, and executable identity fields are refused rather than redacted. No hosted process relies on ambient Git credentials or the operator's cache.

**Alternatives considered:** relying on outbound Git clones from private Fargate subnets was rejected because private repositories, moving branches, and cold starts would make attempts non-reproducible.

### 6. Keep skill loading behind harness adapters

The common workspace layout is `.agents/skills/`. Opencode, Pi, and Strands adapters use their supported discovery mechanism or a launch-scoped adapter that reads the validated skill directories. The custom TypeScript runtime explicitly parses `SKILL.md` and maps its instructions and supported tools into its agent invocation. Adapter tests must demonstrate actual skill availability rather than merely the presence of files.

## Risks / Trade-offs

- [Context bundles add an AgentCore payload field and S3 read surface] → use optional non-secret fields, the existing attempt workspace prefix, scoped IAM, and a scaffold contract version with an explicit redeployment gate.
- [Remote repositories can be large or unavailable] → use bounded fetches and path-limited skill bundles where possible; cache resolved commits and fail before harness startup with the context ID and source.
- [Skill names or harness discovery differ] → reject duplicate skill names and test each harness adapter against real `SKILL.md` bundles.
- [Context can accidentally enter durable user state] → exclude exact manifest-owned paths in every workspace sync and test clean and retry snapshots.
- [Context changes can diverge across recovery] → carry and compare the manifest hash in durable launch/attempt identity instead of re-resolving silently.
- [Hosted private repositories cannot use operator credentials] → stage immutable assets during deployment and refuse credential-bearing sources.

## Migration Plan

1. Add the context loader, coordinate parser, skill validator, and backward-compatible workflow parsing with legacy tests.
2. Add the resolved manifest and local materialisation, then wire it into foreground, durable, and hosted launch validation.
3. Add harness skill adapters and the AgentCore bundle/contract changes; regenerate the scaffold and redeploy custom runtimes before using context-enabled AgentCore workflows.
4. Stage hosted context assets and update the hosted image/CDK permissions, then run the Go and TypeScript suites and coverage checks.

Existing workflow files require no migration. Rollback is to remove context selections or `context.yaml`, restoring no-context launches; for a contract-version rollback, drain active attempts and restore the previous runtime deployment rather than invoking context-enabled work on an older runtime.
