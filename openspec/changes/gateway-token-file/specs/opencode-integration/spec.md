# Spec Delta

## MODIFIED Requirements

### Requirement: Secrets and file permissions

The API key SHALL be written to the provider block as a reference opencode
substitutes when it reads the config — never the resolved secret, so no
secret is written to disk. Where spinloop supplies a token file for the
endpoint the reference is that file's path (see the provider catalogue);
otherwise the provider's key variable in opencode's `{env:VAR}` form. The
reference SHALL be written even when the variable is currently unset, so the
key may be set after the Spinloop is applied.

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