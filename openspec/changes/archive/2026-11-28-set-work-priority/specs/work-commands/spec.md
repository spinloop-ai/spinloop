# Spec Delta

## MODIFIED Requirements

### Requirement: The work commands as work list clients

`spinloop work` SHALL be a top-level command group with the subcommands
add, list, abort, retry, remove, logs, board and priority, each a client of the
orchestrator's work list API. Every subcommand SHALL take a `--url` flag
naming the API's base address, and SHALL present the API's token as a
bearer on every request it makes — resolved from `--api-token`, else
`--api-token-file`, else the `SPINLOOP_API_TOKEN` environment variable,
two of the flags given at once being a refusal naming both. A subcommand
that names no `--url` SHALL fail before it calls the API, naming the flag.
The commands SHALL be clients of the API alone: they SHALL NOT read or
write the items file, the state, or the logs directly, and SHALL NOT take
any lock beside them.

#### Scenario: The API's address is named

- **WHEN** the operator runs a work command naming the API's address with
  `--url`
- **THEN** it calls that API, presenting the token as a bearer

#### Scenario: No address is named

- **WHEN** the operator runs a work command with no `--url`
- **THEN** it fails, naming the `--url` flag, and calls no API

#### Scenario: Two token flags at once

- **WHEN** the operator gives both `--api-token` and `--api-token-file`
- **THEN** the command fails, naming both flags, and calls no API

#### Scenario: The token comes from the environment

- **WHEN** the operator names the API's address, sets no token flag, and the
  `SPINLOOP_API_TOKEN` environment is set
- **THEN** the command presents that value as the bearer

## ADDED Requirements

### Requirement: Setting an item's priority through the work list API

`spinloop work priority <id> <n>` SHALL call the API's `POST
/v1/items/{id}/priority` path, sending the item's new priority — a whole
number, negative where the operator means a lower rank — as the item's
priority, and report the API's answer: where the API accepts, the command
SHALL say the item's priority is the new one; where it refuses — an id
the run does not carry — the command SHALL fail naming the refusal the
way the API states it. The command SHALL take exactly two arguments, the
id and the number, and SHALL NOT itself check the item's state: the API
is the one that holds it. A number that is not a whole number is refused
by the command before it calls the API, naming the argument. The command
SHALL NOT itself check the file or the state: the API is the one that
holds them.

#### Scenario: An item's priority is set

- **WHEN** the operator runs `work priority` naming an item and a number,
  and the API accepts
- **THEN** the command says the item's priority is the new number

#### Scenario: A negative priority is set

- **WHEN** the operator runs `work priority` naming an item and a negative
  number, and the API accepts
- **THEN** the command says the item's priority is the new number

#### Scenario: An id the run does not carry is refused

- **WHEN** the operator runs `work priority` naming an id the API does not
  carry
- **THEN** the command fails, naming the id, the way the API states it

#### Scenario: A non-number is refused before the API is called

- **WHEN** the operator runs `work priority` naming an id and a value that
  is not a whole number
- **THEN** the command fails naming the argument, and calls no API
