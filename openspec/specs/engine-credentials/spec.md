# engine-credentials Specification

## Purpose
Where the API key that gates an inference engine comes from, how it reaches the
engine without being exposed to everyone on the machine, and what a node will
and will not tell a caller about it.

## Requirements

### Requirement: The caller supplies the engine's key

The client that asks a node to start an engine SHALL supply the API key that
engine is gated with, in the start request. The node SHALL NOT source a key of
its own: not from a file beside it, not from its environment, not from a preset.

#### Scenario: A start request gates the engine

- **WHEN** a start request carries an engine API key
- **THEN** the engine is started requiring that key, and reports itself as
  requiring one

#### Scenario: The node supplies no key of its own

- **WHEN** a start request carries no key and the node's own environment holds
  one
- **THEN** the engine is still ungated: the node's environment is not a source

### Requirement: A keyless start starts an ungated engine

This puts one party in charge of the secret. A client already holds the node's
bearer token, so it can already run engine commands on that machine and read
its logs; supplying a key is less than what it can already do. And because the
client sets the key, it knows the key — so nothing has to reconcile what the
node was gated with against what the client believes.

A start request that carries no key SHALL start an ungated engine, which is
correct for a node reached only over loopback.

#### Scenario: No key starts an ungated engine

- **WHEN** a start request carries no engine API key
- **THEN** the engine starts accepting unauthenticated requests, and reports
  that it requires no key

### Requirement: A node reports that a key is needed, never the key

A node SHALL report whether its engine requires a key and SHALL NOT return the
key under any endpoint. A caller authorised to drive a node is not thereby
authorised to be handed its engine's credential, and a client that set the key
already has it.

#### Scenario: The requirement is reported without the value

- **WHEN** a caller reads the status of a node whose engine is gated
- **THEN** the reply says a key is required and carries no key value

#### Scenario: No endpoint discloses the key

- **WHEN** any control endpoint is called on a node whose engine is gated
- **THEN** no reply carries the engine's key

### Requirement: Keys are scoped to one start and one instance
An engine key SHALL be validated and used only by the start request that carries it. A later start SHALL NOT inherit it, and one instance's key SHALL NOT replace another running instance's key. The key file SHALL be private, per instance, and passed as a path rather than a literal command-line value.

#### Scenario: A keyless later start stays ungated
- **WHEN** one instance starts with a key and a later start omits one
- **THEN** the later instance starts ungated and the first instance retains its own key

#### Scenario: The key is never disclosed
- **WHEN** a start succeeds or fails with an engine key
- **THEN** no response, error, or log contains the key value
