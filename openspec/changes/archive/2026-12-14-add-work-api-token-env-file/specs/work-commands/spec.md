# work-commands delta

## MODIFIED Requirements

### Requirement: Every subcommand SHALL take a `--url` flag

Every subcommand SHALL take a `--url` flag naming the API's base address,
else resolve it from the `SPINLOOP_WORK_API_URL` environment, else from
that variable in the working directory's `.env`. It SHALL present the
API's token as a bearer on every request, resolving it the same way from
the token flags, the `SPINLOOP_WORK_API_TOKEN` environment, and the same
`.env`. A subcommand naming no address SHALL fail before calling the API,
naming all three of its sources.

#### Scenario: Two token flags at once

- **WHEN** the operator gives both `--api-token` and `--api-token-file`
- **THEN** the command fails, naming both flags, and calls no API

#### Scenario: The flag wins over the environment

- **WHEN** the operator runs a work command with both `--url` and the
  `SPINLOOP_WORK_API_URL` environment set
- **THEN** the command calls the API `--url` names

#### Scenario: The project's .env feeds a command run beside it

- **WHEN** the operator runs a work command from a directory whose `.env`
  sets `SPINLOOP_WORK_API_URL` and `SPINLOOP_WORK_API_TOKEN`, and the
  environment sets neither
- **THEN** the command calls that address with that bearer

#### Scenario: An exported value outranks the .env

- **WHEN** the operator exports the address or token and the working
  directory's `.env` says otherwise
- **THEN** the exported values are used: the file fills only gaps
