# Tasks

## 1. Context registry and skill bundles

- [x] 1.1 Add `internal/factorycontext` types and a `context.yaml` loader with factory/items-relative path resolution and global ID validation; verify unit tests cover valid entries, missing fields, duplicate IDs across types, unsafe IDs, and an absent file.
- [x] 1.2 Implement standard Git coordinate parsing with optional paths and implicit `skills/` handling, reusing workflow repository canonical/path safety rules; verify table tests for GitHub, SSH, HTTPS, explicit paths, and credential or unsafe-source rejection.
- [x] 1.3 Implement agentskills.io discovery and validation plus symlink-safe bundle copying for implicit bundle roots and explicit single-skill paths; verify fixtures for valid, missing, invalid, and escaping `SKILL.md` content.
- [x] 1.4 Document the `context.yaml` schema and a skill/repository example in the workflow guide; verify the documentation builds with `mkdocs build --strict`.

## 2. Workflow definitions and launch manifest

- [x] 2.1 Extend the shared workflow model and YAML decoding for legacy local lists, local `{steps, context}` objects, and repository `workflow.yaml` context; verify `go test ./internal/workflow ./internal/workflowrepo ./internal/factory` passes with legacy and context fixtures.
- [x] 2.2 Resolve workflow context IDs into the canonical manifest with repository, path, commit, skill, destination, and content-hash data; verify unit tests for successful resolution and unknown or duplicate ID errors.
- [x] 2.3 Thread the manifest through effective launch copies and durable `DispatchItem`/`DispatchIntent.Launch`, including default workflows without changing authored items or public item rows; verify foreground, durable, and default-workflow tests.
- [x] 2.4 Include the manifest hash in workflow progress, stale-intent, and attempt validation; verify tests reject changed context under progress and stale hosted launches while unchanged retries resume.
- [x] 2.5 Document local and repository workflow `context` lists and the legacy-compatible object form; verify the documentation builds with `mkdocs build --strict`.

## 3. Workspace and harness delivery

- [x] 3.1 Implement non-destructive materialisation for `.spinloop/context/<id>/` and `.agents/skills/`, including exact sync exclusions and collision errors; verify unit tests for layout, duplicate skill names, path escape, existing-file refusal, and clean snapshots.
- [x] 3.2 Wire materialisation into bare and Docker launches after workspace mirror-in and before startup; verify dispatch tests with stub harnesses observe context files, startup order, and retry behaviour.
- [x] 3.3 Wire the same materialisation and sync exclusions into Fargate and hosted supervisor launch paths; verify Fargate specification and hosted supervisor tests.
- [x] 3.4 Implement opencode and Pi skill discovery or launch-scoped adapters; verify tests prove each harness receives the selected skill rather than only a prompt reference.
- [x] 3.5 Implement the Strands skill adapter; verify tests prove the generated agent receives the selected skill and no-context launches remain unchanged.
- [x] 3.6 Wire Strands skill discovery through foreground and hosted Fargate launch environments; verify real builder tests for both paths.

## 4. Custom AgentCore context bundle

- [x] 4.1 Extend the internal launch and AgentCore payload models with optional non-secret context bundle location and hash fields; verify Go contract tests cover context payloads and no-context compatibility.
- [x] 4.2 Implement factory bundle creation and upload beneath the attempt workspace prefix with scoped access and manifest hashing; verify tests for archive safety, upload location, credential exclusion, and older-runtime refusal.
- [x] 4.3 Update the TypeScript invocation schema and workspace preparation to download and extract the bundle with path/link confinement and exact sync exclusions; verify TypeScript tests and `npm run build`.
- [x] 4.4 Implement TypeScript skill discovery and loading before `agent.invoke`, including invalid-skill failure and no-skill compatibility; verify TypeScript tests and generated scaffold tests.
- [x] 4.5 Bump the scaffold contract version, regenerate embedded assets, and update runtime deployment/dispatch compatibility tests and redeployment documentation; verify `go test ./internal/runtime ./internal/factory` and `npm run build` pass.

## 5. Hosted factory staging

- [x] 5.1 Extend hosted configuration loading and `factory deploy` staging for `context.yaml` and immutable context assets, with secret scanning and preflight failure; verify hosting tests inspect the ZIP and missing-source refusal.
- [x] 5.2 Update Lambda/Fargate supervisor configuration and CDK assets/IAM for context access and materialisation; verify hosted supervisor tests and the `remote` TypeScript/CDK test suite.
- [x] 5.3 Document hosted context staging and runtime redeployment requirements; verify the documentation builds with `mkdocs build --strict`.
- [x] 5.4 Prepare context and resolved qualified workflows before hosted side effects; verify command ordering, sidecar staging and cold no-Git loading.
- [x] 5.5 Harden hosted workflow staging against missing sidecars, credential/query references, escaped secrets, aliases, and dry-run or declined Git resolution; verify focused regressions and the full Go suite.
- [x] 5.6 Exclude authored qualified definitions from hosted execution and staged YAML, canonicalize aliases, sanitize credential diagnostics, recursively scan structured secrets, and reject dangling inputs; verify the affected Go suites and ordering regressions.
- [x] 5.7 Preserve item workflows during default resolution, preflight existing AgentCore metadata, bound YAML alias expansion, reject ambiguous structured input and streams, normalize metadata identities fail-closed, and refuse executable identity redaction; verify the follow-up review regressions and full suites.

## 6. Integration and verification

- [x] 6.1 Add an integration fixture combining a workflow, context repository, and skill across local dispatch and the AgentCore contract; verify the relevant integration tests pass.
- [x] 6.2 Run `gofmt`, `go vet ./...`, `go test ./... -cover`, TypeScript tests/build, CDK tests, and the docs build; verify all commands pass and total Go coverage remains at least 80%.

## 7. Init boilerplate

- [x] 7.1 Add commented context registry and workflow examples to the `factory init` boilerplate without creating or enabling `context.yaml` implicitly; verify both generated files, overwrite behaviour, and the full Go suite.
