# Tasks

## 1. Context registry and skill bundles

- [ ] 1.1 Add `internal/factorycontext` types and a `context.yaml` loader with factory/items-relative path resolution and global ID validation; verify unit tests cover valid entries, missing fields, duplicate IDs across types, unsafe IDs, and an absent file.
- [ ] 1.2 Implement standard Git coordinate parsing with optional paths and implicit `skills/` handling, reusing workflow repository canonical/path safety rules; verify table tests for GitHub, SSH, HTTPS, explicit paths, and credential or unsafe-source rejection.
- [ ] 1.3 Implement agentskills.io discovery and validation plus symlink-safe bundle copying for implicit bundle roots and explicit single-skill paths; verify fixtures for valid, missing, invalid, and escaping `SKILL.md` content.
- [ ] 1.4 Document the `context.yaml` schema and a skill/repository example in the workflow guide; verify the documentation builds with `mkdocs build --strict`.

## 2. Workflow definitions and launch manifest

- [ ] 2.1 Extend the shared workflow model and YAML decoding for legacy local lists, local `{steps, context}` objects, and repository `workflow.yaml` context; verify `go test ./internal/workflow ./internal/workflowrepo ./internal/factory` passes with legacy and context fixtures.
- [ ] 2.2 Resolve workflow context IDs into the canonical manifest with repository, path, commit, skill, destination, and content-hash data; verify unit tests for successful resolution and unknown or duplicate ID errors.
- [ ] 2.3 Thread the manifest through effective launch copies and durable `DispatchItem`/`DispatchIntent.Launch`, including default workflows without changing authored items or public item rows; verify foreground, durable, and default-workflow tests.
- [ ] 2.4 Include the manifest hash in workflow progress, stale-intent, and attempt validation; verify tests reject changed context under progress and stale hosted launches while unchanged retries resume.
- [ ] 2.5 Document local and repository workflow `context` lists and the legacy-compatible object form; verify the documentation builds with `mkdocs build --strict`.

## 3. Workspace and harness delivery

- [ ] 3.1 Implement non-destructive materialisation for `.spinloop/context/<id>/` and `.agents/skills/`, including exact sync exclusions and collision errors; verify unit tests for layout, duplicate skill names, path escape, existing-file refusal, and clean snapshots.
- [ ] 3.2 Wire materialisation into bare and Docker launches after workspace mirror-in and before startup; verify dispatch tests with stub harnesses observe context files, startup order, and retry behaviour.
- [ ] 3.3 Wire the same materialisation and sync exclusions into Fargate and hosted supervisor launch paths; verify Fargate specification and hosted supervisor tests.
- [ ] 3.4 Implement opencode and Pi skill discovery or launch-scoped adapters; verify tests prove each harness receives the selected skill rather than only a prompt reference.
- [ ] 3.5 Implement the Strands skill adapter; verify tests prove the generated agent receives the selected skill and no-context launches remain unchanged.

## 4. Custom AgentCore context bundle

- [ ] 4.1 Extend the internal launch and AgentCore payload models with optional non-secret context bundle location and hash fields; verify Go contract tests cover context payloads and no-context compatibility.
- [ ] 4.2 Implement factory bundle creation and upload beneath the attempt workspace prefix with scoped access and manifest hashing; verify tests for archive safety, upload location, credential exclusion, and older-runtime refusal.
- [ ] 4.3 Update the TypeScript invocation schema and workspace preparation to download and extract the bundle with path/link confinement and exact sync exclusions; verify TypeScript tests and `npm run build`.
- [ ] 4.4 Implement TypeScript skill discovery and loading before `agent.invoke`, including invalid-skill failure and no-skill compatibility; verify TypeScript tests and generated scaffold tests.
- [ ] 4.5 Bump the scaffold contract version, regenerate embedded assets, and update runtime deployment/dispatch compatibility tests and redeployment documentation; verify `go test ./internal/runtime ./internal/factory` and `npm run build` pass.

## 5. Hosted factory staging

- [ ] 5.1 Extend hosted configuration loading and `factory deploy` staging for `context.yaml` and immutable context assets, with secret scanning and preflight failure; verify hosting tests inspect the ZIP and missing-source refusal.
- [ ] 5.2 Update Lambda/Fargate supervisor configuration and CDK assets/IAM for context access and materialisation; verify hosted supervisor tests and the `remote` TypeScript/CDK test suite.
- [ ] 5.3 Document hosted context staging and runtime redeployment requirements; verify the documentation builds with `mkdocs build --strict`.

## 6. Integration and verification

- [ ] 6.1 Add an integration fixture combining a workflow, context repository, and skill across local dispatch and the AgentCore contract; verify the relevant integration tests pass.
- [ ] 6.2 Run `gofmt`, `go vet ./...`, `go test ./... -cover`, TypeScript tests/build, CDK tests, and the docs build; verify all commands pass and total Go coverage remains at least 80%.
