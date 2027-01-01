# Spec Delta

## MODIFIED Requirements

### Requirement: Adding an item through the work list API

`spinloop work add` SHALL take the item's fields from flags — its id, its
`prompt`, its working directory, the model its agent runs against, its
tags, repeatable, and its numeric priority — and send them to the API's add
path as the item to add, using the API's `prompt` JSON field. The old
`--instructions` flag SHALL NOT be accepted as an alias for `--prompt`.

#### Scenario: An item's fields come from flags

- **WHEN** the operator runs add naming an id, a prompt, a working
  directory, a model, two tags, and a priority
- **THEN** the command sends the item to the API with those fields under
  the `prompt` key

#### Scenario: The old flag is refused

- **WHEN** the operator runs add with `--instructions` instead of `--prompt`
- **THEN** the command fails naming the old flag and calls no API

#### Scenario: A field the validation refuses

- **WHEN** the operator runs add with no working directory, no model, or a
  tag that is not a `key=value` pair
- **THEN** the API refuses, and the command fails naming the item and the fault
