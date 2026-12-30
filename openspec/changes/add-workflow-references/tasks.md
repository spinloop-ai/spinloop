# Tasks

## 1. Shared workflow model and IDs

- [ ] 1.1 Move the workflow step/definition model and validation into `internal/workflow`, retaining factory aliases and wrappers; verify `go test ./internal/factory ./internal/workflow` passes.
- [ ] 1.2 Implement repository/path reference parsing, canonical repository identity, `--repo` precedence, and safe relative-path validation; verify short GitHub, SSH, HTTPS, nested-path, path-only, and unsafe-path tests pass with `go test ./internal/workflowrepo`.

## 2. Repository cache and management commands

- [ ] 2.1 Implement the config-backed workflow cache, Git fetch, safe bundle copying, atomic refresh, list, pull, remove, show, and per-run resolution; verify local-Git fixture tests for cached/associated files, isolation, refresh, removal, invalid definitions, symlinks, and config overrides pass with `go test ./internal/workflowrepo`.
- [ ] 2.2 Add the `spinloop workflow` Cobra group with `ls`, `pull`, `rm`, and `show`, a `--repo` flag on every subcommand, root registration, and offline-safe completion; verify command and completion tests pass with `go test ./cmd/spinloop -run 'TestWorkflow|TestCompletionCoversTree'`.
- [ ] 2.3 Document the management commands, default repository, cache behaviour, and path-only `--repo` usage in the spinloop docs; verify the new command examples are present and the docs build succeeds.

## 3. Factory integration and ID examples

- [ ] 3.1 Connect qualified workflow IDs to factory startup and admission through the shared resolver while preserving local names and recorded-step behaviour; verify local, short-ID, SSH-ID, unavailable-remote, memoisation, and mid-run-item tests pass with `go test ./internal/factory ./cmd/spinloop`.
- [ ] 3.2 Add at least two spinloop repository examples showing `workflow: spinloop-ai/spinloop-workflows/design-build-review` and `workflow: git@github.com:another-org/some-workflows/some-workflow`, beside the existing local `workflows.yaml` form; verify both examples are delivered in the docs or example files and the docs build succeeds.

## 4. Public workflow repository

- [ ] 4.1 Create `spinloop-ai/spinloop-workflows` as a public GitHub repository and push its bootstrap branch; verify `gh repo view spinloop-ai/spinloop-workflows --json visibility` reports `PUBLIC` and a fresh clone contains the expected files.
- [ ] 4.2 Add `openspec`, `design-build-review`, `bare`, and `bmad` workflow directories with `workflow.yaml` and associated files; verify all four definitions parse with the new workflow parser and the design/build/review and bare workflows have the requested step counts.
- [ ] 4.3 Add the repository README with released `spinloop workflow ls|pull|rm|show` usage, `--repo`, short and SSH IDs, and factory item examples; verify the README commands and both ID forms are present in the pushed repository.

## 5. Integration verification

- [ ] 5.1 Run `gofmt`, `go test ./... -cover` with total coverage at or above 80%, `go vet ./...`, `openspec validate add-workflow-references --strict`, and the docs build; fix any failures and confirm the public repository remains public.

## Workflow follow-up

- Archive `add-workflow-references` after implementation and review, syncing its delta specs into `openspec/specs/`.
- Create the draft pull request for the spinloop change and check its CI status.
