# fleet-factory delta

## MODIFIED Requirements

### Requirement: The command SHALL take a `--loopback` flag

The command SHALL take a `--loopback` flag selecting loopback port 4010,
and SHALL refuse to run the API on a non-loopback address unless an API
token is set. It resolves the token from `--api-token`, `--api-token-file`,
the `SPINLOOP_WORK_API_TOKEN` environment, and that variable in the `.env`
beside the factory.yaml the run loaded — the items file's directory where
none was read — and SHALL NOT write the token anywhere.

#### Scenario: A listen address that conflicts is refused

- **WHEN** the operator gives both a loopback flag and a listen address, or
  an address that is not loopback with no token
- **THEN** the command fails before it works an item, naming the conflict

#### Scenario: The .env beside factory.yaml feeds the token

- **WHEN** an operator runs the command on a non-loopback address with
  `SPINLOOP_WORK_API_TOKEN` set in the `.env` beside its factory.yaml and
  nowhere else
- **THEN** the command serves the API with that token, and the same run
  with the `.env` removed is refused

#### Scenario: The environment outranks the file

- **WHEN** the variable is exported and the `.env` beside factory.yaml
  sets it differently
- **THEN** the exported value is the token: the file fills only a gap
