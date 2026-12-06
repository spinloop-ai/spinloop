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
  `SPINLOOP_WORK_API_URL` environment is set
- **THEN** it calls the API that variable names, presenting the token as a
  bearer

#### Scenario: No address is named

- **WHEN** the operator runs a work command with no `--url` and no
  `SPINLOOP_WORK_API_URL`
- **THEN** it fails, naming the `--url` flag and the `SPINLOOP_WORK_API_URL`
  environment variable, and calls no API

### Requirement: Every subcommand SHALL take a `--url` flag

Every subcommand SHALL take a `--url` flag naming the API's base address, else
resolve it from the `SPINLOOP_WORK_API_URL` environment variable — the flag
winning where both are given. It SHALL present the API's token as a bearer on
every request — from `--api-token`, else `--api-token-file`, else the
`SPINLOOP_WORK_API_TOKEN` environment variable. A subcommand naming no address
SHALL fail before calling the API, naming the `--url` flag and the
`SPINLOOP_WORK_API_URL` environment variable.

#### Scenario: Two token flags at once

- **WHEN** the operator gives both `--api-token` and `--api-token-file`
- **THEN** the command fails, naming both flags, and calls no API

#### Scenario: The flag wins over the environment

- **WHEN** the operator runs a work command with both `--url` and the
  `SPINLOOP_WORK_API_URL` environment set
- **THEN** the command calls the API `--url` names

### Requirement: The commands SHALL be clients of the

The commands SHALL be clients of the API alone: they SHALL NOT read or write
the items file, the state, or the logs directly, and SHALL NOT take any lock
beside them.

#### Scenario: The token comes from the environment

- **WHEN** the operator names the API's address, sets no token flag, and the
  `SPINLOOP_WORK_API_TOKEN` environment is set
- **THEN** the command presents that value as the bearer