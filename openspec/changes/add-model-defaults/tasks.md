# Tasks: Default the item's model to the run

## 1. The rules

- [x] 1.1 `ModelRules` and `resolve` in `internal/factory/model.go`:
  item's own name under a respecting backend; the default where the item
  is silent; refusal where neither names one; substitution-with-warning
  and startup-refusal-under-a-silent harness backend.

## 2. Intake at every point the backlog changes

- [x] 2.1 Work list resolves on load, on the file's re-read, and on the
  API's add; the items file's rewrites (add, priority) carry the
  authored model, never the resolved one.
- [x] 2.2 The parse drops the model requirement; the refusal of a model
  neither source names moves to intake, naming both fixes.

## 3. The backends

- [x] 3.1 `agentcore` runs without a factory.yaml model are refused at
  startup, before the S3 probe and the run's lock.
- [x] 3.2 The dispatch block carries the effective model.
- [x] 3.3 Startup validation before network: the workspace probe runs
  after every local check.

## 4. Tests

- [x] 4.1 `model_test.go`: the resolve table, intake resolution with
  the file staying authored, the harness substitution, the refusals.
- [x] 4.2 Command tests: the agentcore-without-model refusal, the
  model-less item's gate.
- [x] 4.3 Existing tests moved to the new contract: parse and
  ValidateItem accept the model-less item.

## 5. Docs and examples

- [x] 5.1 `docs/commands/factory.md`: the model's two sources and the
  agentcore rule; the items table; `runtime.md`'s field note.
- [x] 5.2 The work-items guide: the model as authored-or-defaulted.
- [x] 5.3 The factory examples: the workflows example gains the
  `model:` its items always implied (unrunnable since #344); the
  factory example's comment names the default.
