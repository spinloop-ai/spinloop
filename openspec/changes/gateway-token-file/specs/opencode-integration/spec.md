# Spec Delta

## MODIFIED Requirements

### Requirement: Secrets and file permissions

The API key SHALL be written to the provider block's options as a reference
opencode substitutes when it reads the config — the environment-variable
reference in opencode's `{env:VAR}` form, naming the provider's key
variable, except where spinloop supplies a token file for the endpoint,
where the block instead references that file by its path in opencode's
file-reference form (see the provider catalogue's managed token file
requirement) — never the resolved secret, so the secret is never written to
the harness config. The environment reference SHALL be written even when the
variable is currently unset, because opencode substitutes it when it reads
the config, so the key may be set after the Spinloop is applied.

#### Scenario: The key is referenced, not embedded

- **WHEN** a provider with an API key variable is applied
- **THEN** the config's `apiKey` is that variable's `{env:VAR}` reference,
  and the resolved secret appears nowhere in the file

#### Scenario: A key set after applying still works

- **WHEN** a Spinloop is applied with the key variable unset, and the variable is
  set before opencode runs
- **THEN** opencode resolves the reference to that value

#### Scenario: A supplied token file is referenced by path

- **WHEN** a provider block is written for an endpoint whose token spinloop
  holds on the caller's behalf
- **THEN** the config's `apiKey` is the token file's path reference, and the
  token's value appears nowhere in the file