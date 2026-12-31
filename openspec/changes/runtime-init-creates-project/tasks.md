# Tasks

## 1. Runtime init flow

- [x] 1.1 Add the required positional project name and rename `--force` to `--overwrite` in `runtime init`; verify help output and argument/flag tests pass.
- [x] 1.2 Implement preflight checks and empty AgentCore project creation through an injectable command runner; verify creation, existing-project refusal, invalid-name handling, and no configuration write after creation failure.
- [x] 1.3 Implement `--overwrite` for the named local project scaffold and both generated configuration files without deleting deployed AWS resources; verify overwrite behavior and rejection of the old `--force` flag.
- [x] 1.4 Add a missing-project hint to `runtime deploy` that suggests `spinloop runtime init <project-name>`; verify missing-directory and missing-marker tests pass.

## 2. Tests and documentation

- [x] 2.1 Add CLI tests for project creation, existing-project refusal, overwrite, configuration replacement, missing-project hints, and deploy's unchanged existing-project requirement; verify `go test ./cmd/spinloop -run 'TestRuntimeInit' -count=1` passes.
- [ ] 2.2 Update `docs/commands/runtime.md` and generated getting-started text for the positional argument and `--overwrite`; verify the documented commands and `go test ./cmd/spinloop` pass.

## 3. Verification

- [ ] 3.1 Run gofmt, `go test ./...`, `go vet ./...`, strict OpenSpec validation, and coverage checks; verify all pass and total coverage remains at least 80%.
