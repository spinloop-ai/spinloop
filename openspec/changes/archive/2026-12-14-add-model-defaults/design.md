# Design: Default the item's model to the run

## Authored stays authored; resolved lives in the run

The items file is the operator's text and the source of truth for
intent: an item written model-less means "the run decides", forever —
not "the run decided once at first sight". So resolution stamps only
the run's in-memory view (`WorkList.items`), at every intake: initial
load, re-read, API add. The file's own rewrites — add, priority —
serialize the authored words through `written` (id → model as read), so
a default a later run sets still takes the item. Stamping the file
would have been the simplest implementation and the wrong one: it turns
a default into a pin the moment anyone touches `work priority`.

## The rules are a value, and its zero is the old world

`ModelRules{Default, IgnoresItemModels}` arrives through
`WithModelRules`, and its zero value — no default, item models
respected — is exactly the pre-change world for any construction that
never speaks of rules (tests, embedders). Inverting the flag from
"respects" to "ignores" is what makes the zero safe; a
`RespectsItemModels` bool would hand every direct construction
agentcore semantics by accident.

## Agentcore guesses nothing

The deployed harness asks for the one model `runtime deploy` baked in.
factory.yaml's `model:` is the run's only word on which that is, so an
agentcore run without it is refused at startup rather than admitting
items onto a guessed route — a wrong guess is a silent misroute: the
backlog budgets one model, inference flows on another. Where the default
stands and an item names otherwise, the item is warned over and run on
the default; naming the same name is silent, because a warning that
contradicts nothing is noise.

## Validation before network

Startup asks the fast questions first — items, backend, project, store
combination, model — and the S3 access probe last. The probe is the one
check that touches the network; making it wait behind every local
refusal keeps an eight-second IMDS timeout off the path of an operator
whose config was simply wrong.
