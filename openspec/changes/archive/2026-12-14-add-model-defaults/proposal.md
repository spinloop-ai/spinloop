# Default the item's model to the run

## Why

An item must today name its model — the one field every item carries
and every work.yaml repeats. Under `bare` and `docker` the name is the
request the agent makes; under `agentcore` it never reaches the session
at all: the deployed harness asks for the model `runtime deploy` baked
into it, so an item's different name misroutes admission while
inference flows on another model entirely. The reading of factory.yaml's
`model:` is genuinely ambiguous today — it reads as the run's default
and is in fact only the deploy's field.

## What Changes

- factory.yaml's `model:` becomes the run's model default: an item that
  names no model runs the default. An item that names none and a run
  that sets none is refused at intake, naming both places to fix it.
- Under `agentcore` the deployed harness speaks only its deployed model:
  an item naming another is warned over and run on the default; naming
  the same is silent. A `agentcore` run whose factory.yaml sets no
  model is refused at startup.
- The items file keeps the model-less item model-less: the run's
  rewrites of the file (add, priority) never stamp the resolved
  default, so a later run's default still takes the item.
- The board's add-form marks three fields required, not four: the
  model stays offered, optional.

## Impact

- Affected specs: `fleet-factory` (item grammar, intake resolution),
  `agent-dispatch` (the block's model; agentcore startup checks),
  `work-board` (the add-form).
- Affected code: `internal/factory` (items, worklist, dispatch block,
  new `model.go`), `cmd/spinloop/factory.go` (startup checks).
- No new flags, no config keys beyond the meaning of `model:`; no
  breaking change (pre-beta), every existing authored model behaves
  exactly as before.
