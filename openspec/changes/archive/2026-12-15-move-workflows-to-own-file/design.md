# Design

## Context

The `workflows` definitions are today one section of `FactoryConfig`
(`internal/factory/factoryconfig.go`), read by `LoadFactoryConfig` and
plumbed through `cmd/spinloop/factory.go` into `ValidateWorkflows`,
`CheckItemsWorkflows` and `NewWorkList`. The grammar lives in
`internal/factory/workflows.go`; `spinloop runtime init` scaffolds the
section commented into its factory.yaml template. The feature merged
after v1.62.0 and has shipped in no release, so the move carries no
compatibility burden — the operator base is examples and this repo only.

## Goals / Non-goals

- Goals: definitions in their own `workflows.yaml`; one obvious default
  location; a flag to name it elsewhere; stale factory.yaml sections fail
  loudly with the fix named; the grammar and all run-time semantics
  (validation, pacing, step state, logs) unchanged.
- Non-goals: no dual-reading of factory.yaml's section; no migration
  tooling; no change to the items file, the work list API, or the step
  engine; no new capability spec — the definitions keep living under
  `work-workflows`.

## Decisions

### One new file, resolved like factory.yaml's neighbour

`LoadWorkflows(flagPath, defaultDir string) (map[string][]WorkflowStep,
error)` joins `internal/factory/workflows.go`: it reads the flag's path
where given, else `workflows.yaml` under `defaultDir`, and returns nil,
nil where nothing exists — "no definitions" stays not a fault.
`cmd/spinloop/factory.go` computes `defaultDir` as the directory of the
factory.yaml the run loaded (`cfg.Path`), falling back to the items
file's directory where no factory.yaml was read — the same substitution
the work-list token's `.env` fallback already makes. Definitions a file
carries are validated by the existing `ValidateWorkflows`, whose errors
now quote `workflows.yaml` paths.

Alternative considered: keeping a `Workflows` field on `FactoryConfig`
and reading two files inside `LoadFactoryConfig`. Rejected — the load is
factory.yaml's contract, and `spinloop runtime deploy` reads it without
ever needing definitions; the factory plumbing takes
`map[string][]WorkflowStep` directly, as `run.Config.Workflows` already
does.

### A stale `workflows` key in factory.yaml is refused, not ignored

`yaml.Unmarshal` would silently drop the removed field — instructions
vanishing without a word is the worst failure this file can have.
`LoadFactoryConfig` therefore probes the decoded document for a
top-level `workflows` key (a second unmarshal into
`map[string]yaml.Node`) and fails: *"factory.yaml carries a workflows
section: move it to workflows.yaml"*. The refusal sits in
`LoadFactoryConfig`, so `spinloop factory` and `spinloop runtime deploy`
both refuse it — the fix is the same wherever the file is read. Unknown
keys other than this one keep being tolerated; the probe is aimed at the
one key this change moved.

### `spinloop factory` gains `--workflows`

`--workflows <path>`, help *"the workflows.yaml to read (default:
workflows.yaml beside factory.yaml, where one exists)"* — beside
`--factory-config`, same shape. `spinloop runtime deploy` takes no such
flag: the deploy never reads definitions. Threaded through
`runFactoryCommand` alongside `factoryConfigPath` (the parameter list is
long already; this follows its established shape rather than restructuring
it).

### init writes two scaffolds

`runRuntimeInit` splits `factoryConfigTemplate` (workflows block deleted)
and a new `workflowsConfigTemplate` carrying the commented
design/implement/review example with the guide's framing, and writes both
(`0o600`, as factory.yaml is) after the existing factory.yaml check. The
refusal still keys on factory.yaml — `--force` rewrites both files, and a
stray pre-existing workflows.yaml without a factory.yaml is replaced by
the scaffold. The banner mentions both files.

### Fixtures, docs and example

Tests that write `mustWrite(t, "factory.yaml", "workflows: …")` write
`workflows.yaml` instead (cmd/spinloop/factory_test.go,
internal/factory tests, runtime_test.go's template check now asserts the
example lives in workflows.yaml and factory.yaml carries no section).
New tests: the stale-key refusal, `--workflows` resolution, and the
default beside the loaded factory.yaml. `examples/factory-workflows/`
gains `workflows.yaml` with the section and its prose moved out of
factory.yaml; docs (`docs/commands/factory.md`, `docs/guides/workflows.md`
and its siblings, `docs/commands/runtime.md`, `docs/index.md`,
`docs/commands/work.md`, `examples/factory/README.md`) name the new file
wherever they point at the section.

## Risks / Trade-offs

- A long-lived `spinloop factory` wrapper script that relied on the
  section will fail at startup with a message naming the fix — loud, not
  silent. Accepted: unreleased surface.
- Two files instead of one adds a resolution question (`--factory-config`
  elsewhere — answered: the definitions follow factory.yaml, not the
  items file) — recorded in the spec so tests pin it.

## Migration Plan

Unreleased; none. `git grep` over docs, examples and the template is the
sweep for stragglers.

## Open Questions

None blocking: the flag name follows `--factory-config`, and renaming it
before release is cheap if the wording is wanted differently.
