# Spec Delta

## MODIFIED Requirements

### Requirement: How a key is rendered for local and remote endpoints

The key rendering SHALL follow that rule, except where spinloop supplies a
token file for the endpoint — the gateway-token case below — where this
requirement yields to the managed token file's rendering.

An unset key at a local endpoint therefore yields no `apiKey` option for
opencode and the keyless placeholder for Pi, while a set key — or any
non-local endpoint — yields the environment reference the harness resolves
at run time, unless a token file is supplied for the endpoint, where the
block instead references that file. Its default port coinciding with another
provider's is not a conflict: the catalogue places no uniqueness requirement
on base URLs.

#### Scenario: Remote server keeps the key reference

- **WHEN** the base URL is overridden to a non-local host
- **THEN** the API key is written as an environment reference, never as the
  resolved secret

## ADDED Requirements

### Requirement: A gateway token SHALL reach the harness as a managed token file

Where spinloop holds a gateway's token on the caller's behalf and writes a
provider block for that endpoint, the block's key SHALL reference a
spinloop-managed token file by its path, in the file-reference form the
harness's config loader substitutes, so that any process loading the config
reads the token itself, whatever its own environment. The token file SHALL
be written owner-only (`0600`) and SHALL hold the token and nothing else.
The token SHALL NOT appear in the harness config in any form. The other
harnesses SHALL reference the key variable, as they do for a set variable,
and the launched agent's environment SHALL carry the token. The token file's
life SHALL be the block's: written or rewritten whenever the block is
written, and removed whenever the block is removed.

#### Scenario: The config loader's own environment need not hold the token

- **WHEN** a provider block for a gateway whose token spinloop holds is
  written, and the process that loads the harness config was started without
  the token in its environment
- **THEN** the config's key is the token file's path reference, and the
  loading process reads the token from that file itself

#### Scenario: The secret never lands in the config

- **WHEN** a gateway-token provider block is written
- **THEN** the harness config holds the file reference, and the token's
  value appears nowhere in the config file

#### Scenario: The token file is written owner-only

- **WHEN** the token file is written or rewritten
- **THEN** its permissions are owner-only (`0600`), and its contents are the
  token and nothing else

#### Scenario: The token file is removed with the block

- **WHEN** the provider block referencing the token file is removed
- **THEN** the token file is removed with it

#### Scenario: The other harnesses keep the environment reference

- **WHEN** the same gateway selection is applied for a harness that resolves
  its key variable in the launched agent's own process
- **THEN** that harness's config references the key variable, and the
  launched agent's environment carries the token