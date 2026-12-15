# Tasks

## 1. The loader: workflows.yaml read on its own

- [ ] 1.1 In `internal/factory/workflows.go`, add `LoadWorkflows(flagPath, defaultDir string) (map[string][]WorkflowStep, error)`: read the flag's file, else `workflows.yaml` under `defaultDir`; missing file yields nil, nil; unparseable fails naming the file. Verify with new table tests in `internal/factory/workflows_test.go` (flag path, default path, absent file, parse fault naming the file).
- [ ] 1.2 Remove the `Workflows` field from `FactoryConfig` in `internal/factory/factoryconfig.go`, and in `LoadFactoryConfig` probe the decoded document for a top-level `workflows` key and refuse with "factory.yaml carries a workflows section: move it to workflows.yaml". Verify: `go test ./internal/factory/` with new tests — stale key refused, other unknown keys still tolerated.

## 2. The command: flag and plumbing

- [ ] 2.1 In `cmd/spinloop/factory.go`, add the `--workflows` flag ("the workflows.yaml to read (default: workflows.yaml beside factory.yaml, where one exists)"), thread it through `runFactoryCommand`, and call `factory.LoadWorkflows` with `defaultDir` the loaded factory.yaml's directory (items file's directory where none was read); pass the result to `ValidateWorkflows`, `CheckItemsWorkflows` and `run.Config`/`NewWorkList`. Update the command's long help to say workflows.yaml defines workflows. Verify: `go build ./...` and `go test ./cmd/spinloop/`.
- [ ] 2.2 Re-home the fixtures: `cmd/spinloop/factory_test.go`, `internal/factory/workflow_test.go`, `workflow_state_test.go` and `workflows_test.go` write `workflows.yaml` instead of a factory.yaml section. Add command tests: `--workflows` overrides the default location, the default follows factory.yaml's directory, and a stale factory.yaml section fails before an item is worked, naming workflows.yaml. Verify: `go test ./cmd/spinloop/ ./internal/factory/` green.

## 3. runtime init scaffolds two files

- [ ] 3.1 In `cmd/spinloop/runtime.go`, split the workflows example out of `factoryConfigTemplate` into a `workflowsConfigName`/`workflowsConfigTemplate` pair, write both files in `runRuntimeInit` (0600, after the existing factory.yaml check; `--force` rewrites both), and mention both in the printed banner. Verify: `cmd/spinloop/runtime_test.go` — init creates both, factory.yaml parses with no workflows section, workflows.yaml parses commented-and-empty, the design/implement/review example is in workflows.yaml.

## 4. Docs, examples, and the sweep

- [ ] 4.1 Move the section and its prose in `examples/factory-workflows/` from factory.yaml into a new `workflows.yaml`; update the example READMEs' wording where they say the section is defined in factory.yaml.
- [ ] 4.2 Update `docs/commands/factory.md` (the workflows section of the file format, the flag table's `--workflows` row, items-file wording), `docs/guides/workflows.md`, `docs/guides/work-items.md`, `docs/guides/workspace-store.md`, `docs/commands/work.md`, `docs/commands/runtime.md` (init's two files) and `docs/index.md` wherever they name the section's home. Verify: `grep -rn "workflows section" docs/ examples/` answers only workflows.yaml wording.

## 5. Whole-suite verification

- [ ] 5.1 Run `go build ./... && go vet ./... && go test ./... -cover` — coverage total stays >= 80%; run `gofmt -l .` and fix anything listed.
