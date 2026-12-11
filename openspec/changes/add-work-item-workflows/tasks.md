# Tasks

## 1. Workflow definitions in factory.yaml

- [x] 1.1 Add `Workflows` to `FactoryConfig` (`yaml:"workflows"`: a map of name to an ordered list of steps — `name`, `instructions`, optional `tags`), with validation reporting the workflow and fault: step without a name or instructions, a step name named twice in one workflow, a step name that is not safe as a file name (no path separator, not `.`/`..`), a tag that is not a well-formed `key=value` pair or names a key twice. Verify: unit tests in `internal/factory` covering each fault naming the workflow and the step, and a well-formed section loading.
- [x] 1.2 Check every item the items file carries names a defined workflow before the run works an item, in `runFactoryCommand`, failing the command naming the item and the name. Verify: unit test that an items file naming an undefined workflow fails before the API listens / before any item is worked.
- [x] 1.3 Thread the validated definitions into the run: `factory.Config` and `NewWorkList` take them; an item added to the file while the run works that names an undefined workflow fails alone when admitted, naming the item and the name. Verify: unit test through the work list's pass with a fake topology.

## 2. The items file carries `workflow`

- [x] 2.1 Add `Workflow` to `Item` and `fileItem`, with validation: exactly one of `instructions`/`workflow` — both or neither is an error naming the item; the file round-trips through `SaveItems`/`fileItemFromItem`. Verify: unit tests in `internal/factory/items.go`'s tests for a workflow item, both-fields, neither-fields, and a round trip.
- [x] 2.2 Update the `spinloop factory` help text to describe `workflow` beside `instructions`. Verify: the command's `--help` shows it; no test depends on the old wording.

## 3. Step state, recovery and logs

- [x] 3.1 Add `StepState` and `ItemState.Step`/`ItemState.Steps` to the record (`state.go`), keeping old state files loading (empty steps = a plain record). Verify: unit tests reading a legacy state file and a stepped one.
- [x] 3.2 Branch `OpenStore`'s recovery: a record with steps left running resumes — the running step back to pending, the record standing, the recovery note appended to the item's canonical log naming the step the item resumes at; a record without steps is failed today. Verify: unit tests for both branches, including the note.
- [x] 3.3 Add the step log path helper (`<items>.logs/<id>/<step>.log`) and the item's kept-log assembly (canonical contents, plus the in-flight step's file while a step runs; empty where nothing has run). Verify: unit tests for the assembly across no steps, a running step, ended steps and a step re-run.
- [x] 3.4 Make `Remove` delete a workflow item's step log directory as it removes the log today, and keep `LogPathFor`/`Log` answering plain items unchanged. Verify: unit test removing a workflow item leaves nothing beside the items file.

## 4. Per-step admission, finish and the item lifecycle

- [x] 4.1 Give the flight its step, and admit a workflow item at its next step: resolve the definition by the item's current `workflow` name, initialise or match the record's steps (a mismatch fails the item, naming the change), match on the step's effective tags (the step's own where it declares them, the item's otherwise) through the existing `Match`. Verify: unit tests for a step's own tags, a step with none using the item's, a step matching no node waiting, and a record/definition mismatch failing the item.
- [x] 4.2 Count an in-flight workflow item against the total and the effective tags of its in-flight step in `Admits`, and admit the next step of a running, non-in-flight record through the same machinery. Verify: unit tests — an in-flight step counts against its tags; between steps the item counts against nothing and another item may be admitted; the next step competes for a slot under full limits.
- [x] 4.3 Advance the record in `finish()`: a step's success marks it done — the record stays running with the next step pending where steps remain (the item no longer in flight), the last step ends the item done; a step's error fails the item, naming the step and the reason. Verify: unit tests for chaining (the next step admitted on the same pass where the fleet allows), a mid-workflow failure, and the done end.
- [x] 4.4 Preserve step progress on a clean interrupt, an abort marker, the API's abort and a retry: the in-flight (or failed) step back to pending, completed steps done, the item back in the backlog — a plain item's record removed as today. Verify: unit tests for each path, asserting the record's steps after the interrupt/abort/retry and the resumed admission running the right step.
- [x] 4.5 Hand the dispatcher the step: `Launch` an `Item` value whose `Instructions` is the step's, at the step's log path, under every backend unchanged; append the step's output to the canonical log and note the step's end when it ends; rewrite the item's own directory copy from the assembly after each step ends. Verify: unit tests through the existing launch seams asserting the step's instructions reach the launch, the step's log receives the output, and the item-directory copy carries the finished steps' output.

## 5. The API and the run's view

- [x] 5.1 Carry `step` and `steps` in `ItemView`/`Join`, and refuse an add request naming a workflow as a bad request, naming that workflow items enter through the items file. Verify: unit tests for the view's fields and the add refusal (and a plain add still succeeding).

## 6. The work commands and the board

- [x] 6.1 Add the STEP column to `spinloop work list`'s table and plain line (after STATE, a dash where an item names no workflow), and the same table in the factory's startup print. Verify: unit tests for the table's alignment with a long step name, the plain line's fields, and the dash for a plain item.
- [x] 6.2 Show the step on the board's card in place of instructions for a workflow item — the step's name and its position among the steps — and the steps' name, state, node and times in the detail. Verify: unit tests for the card and detail rendering, including between steps (the next pending) and on a failed item (the failed step).

## 7. Integration and verification

- [x] 7.1 Add an end-to-end run test: a two-step workflow item over the fake topology and launch seams — both steps run in the item's workspace in order, the record tracks the steps, the assembled log reads in step order, and an interrupt mid-workflow resumes at the unfinished step. Verify: the test passes under `go test ./internal/factory/...`.
- [x] 7.2 Run the whole suite and the gates: `go test ./... -cover` with total coverage >= 80%, `go vet ./...`, `gofmt -l ./...` empty. Verify: the commands pass from the repo root.
- [x] 7.3 Update the docs: `docs/guides/work-items.md` (a workflow item example, per-step tags, resume semantics), `docs/commands/factory.md` (the `workflows` section, the item's `workflow` field), `docs/commands/work.md` (the STEP column, the board's step), and the work list API's documented shape wherever it is described. Verify: `mkdocs` build via `scripts/docs-serve.sh` renders without warnings, or the docs' own checks pass.

## Workflow follow-up

- Archive the change (`openspec archive`) once merged — the one-shot-change-pr-draft flow raises the PR first; the merge is the user's.
