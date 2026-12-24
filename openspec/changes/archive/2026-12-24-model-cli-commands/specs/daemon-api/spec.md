# Spec Delta

## ADDED Requirements

### Requirement: Alias list route

The daemon SHALL expose `GET /v1/aliases` for safe alias listing. It SHALL return an `aliases` array in deterministic alias-name order, with an empty array when no aliases are registered, and SHALL NOT return a partial list when any alias cannot be resolved.

#### Scenario: List aliases
- **WHEN** a caller requests `GET /v1/aliases` with registered aliases
- **THEN** the response contains allow-listed alias metadata and no credentials or source contents

#### Scenario: Empty alias registry
- **WHEN** the daemon has no registered aliases
- **THEN** the response contains an empty `aliases` array

#### Scenario: Resolution failure is sanitised
- **WHEN** any registered alias cannot be resolved
- **THEN** the response is a sanitised error and contains no partial alias list

## MODIFIED Requirements

### Requirement: API exposure

`spinloop daemon` SHALL always expose the control API — it is the command's
purpose. `spinloop serve` SHALL remain a foreground-only command and SHALL NOT
expose the control API; serve SHALL have no daemon or API flag.

#### Scenario: The daemon exposes the API

- **WHEN** `spinloop daemon` runs with no API flags
- **THEN** the control API listens on the default address

#### Scenario: Loopback shorthand

- **WHEN** `spinloop daemon` runs with `--loopback` and no `--api-addr`
- **THEN** the control API listens on `127.0.0.1:4242` and — being loopback —
  needs no bearer token

### Requirement: The

The listen address SHALL default to port 4242 on all interfaces and SHALL be
overridable by flag; `spinloop daemon` SHALL also offer a `--loopback`
(short `-l`) boolean flag that binds the API to loopback on the default
port, identical to giving `--api-addr 127.0.0.1:4242`. The shorthand applies
to `spinloop daemon` only; `spinloop serve` has no API listen-address flag.

#### Scenario: Loopback with an explicit address is a conflict

- **WHEN** `spinloop daemon` is given both `--loopback` and `--api-addr <addr>`
- **THEN** it fails at startup naming both flags, rather than choosing one

#### Scenario: Foreground serve is API-off by default

- **WHEN** a user runs `spinloop serve` without API flags
- **THEN** no control API listens

## REMOVED Requirements

### Requirement: Giving

**Reason**: The daemon-only loopback conflict is retained under `The`; the alpha serve opt-in scenario is removed with the foreground API mode.
**Migration**: Use `spinloop daemon` flags. There is no compatibility path for the removed serve API flags.
