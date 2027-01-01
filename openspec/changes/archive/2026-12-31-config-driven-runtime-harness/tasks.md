# Tasks

## 1. Version-matched harness source retrieval

- [x] 1.1 Add `spinloop runtime deploy --ref` and resolve the default from the running CLI version; verify CLI tests cover clean-release tags, development fallback, and explicit override precedence.
- [x] 1.2 Add a safe GitHub harness downloader with a separate ref-keyed cache; verify hermetic tests for archive confinement, cache reuse, HTTP errors, and exclusion of test fixtures and dependency directories.
- [x] 1.3 Fetch and validate the selected source before AWS provisioning and pass it to the scaffold writer; verify fetch failure causes no AWS calls or application writes, and document `--ref` in `docs/commands/runtime.md`.

## 2. Deploy-time configuration and scaffold generation

- [x] 2.1 Add a Go configuration model and serialize `spinloop.config.json` from resolved deployment options using the retrieved source; verify scaffold tests inspect the file and confirm it contains references rather than credential values.
- [x] 2.2 Replace inline TypeScript and package formatting with placeholder-free assets and structured manifest serialization; verify generated source has no deployment placeholders and package metadata matches the resolved options.
- [x] 2.3 Include the new configuration in scaffold preflight and legacy migration; verify pristine files migrate, while hand-written or locally modified files are refused without partial writes.

## 3. Runtime configuration loading and behaviour

- [x] 3.1 Add a validated application-local TypeScript config loader with environment overlay and documented precedence; verify tests for file loading, environment overrides, compatibility fallback, and malformed configuration.
- [x] 3.2 Update agent, model, invocation, destination, and limit consumers to use the loader without changing per-attempt semantics; verify the existing Node behaviour suites pass.
- [x] 3.3 Add configuration behaviour to the Go-driven Node coverage suite and document the config file, precedence, and coverage scope; verify the coverage thresholds and documented test command pass.

## 4. Integration verification

- [x] 4.1 Run the Go race/coverage suite, Node runtime and coverage tests, vet, strict OpenSpec validation, formatting, and cloud-identifier checks; verify all commands pass and the working tree contains only intended changes.

## Workflow follow-up

- Review the completed change and archive it with its delta spec synced into `openspec/specs/`.
- Commit and push the change, open a ready PR, wait for green CI, and complete the squash merge through the archive-and-squash-merge workflow.
