# Spec Delta

## MODIFIED Requirements

### Requirement: The work commands as work list clients

`spinloop work` SHALL be a top-level command group with the subcommands add,
list, abort, retry, remove, logs, board and priority, each a client of the
orchestrator's work list API.

#### Scenario: The API's address is named

- **WHEN** the operator runs a work command naming the API's address with
  `--url`
- **THEN** it calls that API, presenting the token as a bearer

#### Scenario: The address comes from the environment

- **WHEN** the operator runs a work command naming no `--url`, and the
  `SPINLOOP_API_URL` environment is set
- **THEN** it calls the API that variable names, presenting the token as a
  bearer

#### Scenario: No address is named

- **WHEN** the operator runs a work command with no `--url` and no
  `SPINLOOP_API_URL`
- **THEN** it fails, naming the `--url` flag and the `SPINLOOP_API_URL`
  environment variable, and calls no API

### Requirement: Every subcommand SHALL take a `--url` flag

Every subcommand SHALL take a `--url` flag naming the API's base address, and
SHALL resolve the API's address from `--url`, else the `SPINLOOP_API_URL`
environment variable where the flag is not given — the flag winning over the
environment where both are given. It SHALL present the API's token as a bearer
on every request it makes — resolved from `--api-token`, else
`--api-token-file`, else the `SPINLOOP_API_TOKEN` environment variable, two of
the flags given at once being a refusal naming both. A subcommand that names
no address SHALL fail before it calls the API, naming the `--url` flag and the
`SPINLOOP_API_URL` environment variable.

#### Scenario: Two token flags at once

- **WHEN** the operator gives both `--api-token` and `--api-token-file`
- **THEN** the command fails, naming both flags, and calls no API

#### Scenario: The flag wins over the environment

- **WHEN** the operator runs a work command with both `--url` and the
  `SPINLOOP_API_URL` environment set
- **THEN** the command calls the API `--url` names