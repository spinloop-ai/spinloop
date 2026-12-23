# Spec Delta

## ADDED Requirements

### Requirement: Keys are scoped to one start and one instance
An engine key SHALL be validated and used only by the start request that carries it. A later start SHALL NOT inherit it, and one instance's key SHALL NOT replace another running instance's key. The key file SHALL be private, per instance, and passed as a path rather than a literal command-line value.

#### Scenario: A keyless later start stays ungated
- **WHEN** one instance starts with a key and a later start omits one
- **THEN** the later instance starts ungated and the first instance retains its own key

#### Scenario: The key is never disclosed
- **WHEN** a start succeeds or fails with an engine key
- **THEN** no response, error, or log contains the key value

## REMOVED Requirements

### Requirement: The key is never passed on a command line
**Reason**: The file must now be per instance rather than one daemon-wide replacement file.
**Migration**: Use the instance-scoped key-file behaviour; the path-only and private-file protections remain.

### Requirement: A stored key gates a later start
**Reason**: Stored-key fallback is retired for this alpha revision.
**Migration**: Supply the engine key again with every start that requires one.
