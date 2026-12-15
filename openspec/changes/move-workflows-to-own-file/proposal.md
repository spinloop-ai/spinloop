# Proposal

## Why

Workflow definitions are content — prose instructions per step — while
factory.yaml is the run's plumbing (backend, harness, pace, workspace).
Keeping the two in one file makes every instruction edit a factory-config
edit, and grows the plumbing file into the largest thing on disk. Workflows
deserve their own file, `workflows.yaml`, so definitions can be versioned,
reviewed and reused apart from the run's configuration.

The `workflows` section shipped on `main` only after the v1.62.0 release
and has never appeared in a release, so moving it now breaks no released
file format: this is a move, not a breaking change.

## What Changes

- Workflow definitions move from factory.yaml's `workflows` section into a
  `workflows.yaml` beside the factory.yaml the run reads (or beside the
  items file where no factory.yaml exists), with the same grammar: a map
  of workflow name to an ordered list of steps.
- A `--workflows <path>` flag on `spinloop factory` names the file
  explicitly, the way `--factory-config` names factory.yaml.
- A factory.yaml that still carries a `workflows` section is refused
  before the run works an item, naming `workflows.yaml` as the fix — no
  definition is ever silently ignored.
- `spinloop runtime init` now writes both files: factory.yaml without the
  workflows example, and a workflows.yaml carrying the commented
  design/implement/review example.
- Docs, the `examples/factory-workflows/` example, and the specs that
  name the section's home move with it.

## Capabilities

### New Capabilities

- None.

### Modified Capabilities

- `work-workflows`: the requirement on where named workflows are defined
  changes from "Named workflows in factory.yaml" to "Named workflows in
  workflows.yaml" — resolution, the `--workflows` flag, and the refusal
  of a stale factory.yaml section are specified there.
- `runtime-deploy`: `runtime init` creates a workflows.yaml alongside
  factory.yaml, and factory.yaml's scaffold no longer carries the
  workflows example.

## Impact

- `internal/factory`: `FactoryConfig.Workflows` leaves the struct; a new
  loader resolves and reads `workflows.yaml`; validation and error texts
  name the new file.
- `cmd/spinloop/factory.go`: new `--workflows` flag, plumbing the loaded
  definitions into validation and the work list.
- `cmd/spinloop/runtime.go`: the init template splits into two files.
- Tests: `cmd/spinloop/factory_test.go`, `internal/factory/*_test.go`,
  `cmd/spinloop/runtime_test.go` re-home their fixtures.
- Docs and examples: `docs/commands/factory.md`, `docs/guides/workflows.md`,
  `docs/guides/work-items.md`, `docs/index.md`, `docs/commands/work.md`,
  `docs/commands/runtime.md`, `examples/factory-workflows/`.
