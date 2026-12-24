# Spec Delta

## ADDED Requirements

### Requirement: Foreground serve and up dispatch remain separate

Top-level `spinloop serve` SHALL remain a foreground engine launcher, and `spinloop up` SHALL retain fleet-first dispatch when a `fleet.yaml` is present. Alias API start SHALL NOT turn either command into a daemon supervisor or bypass fleet selection.

#### Scenario: Foreground serve stays foreground

- **WHEN** a user runs `spinloop serve` with a Spinloop
- **THEN** the engine runs in the foreground and no daemon-only alias start is implied

#### Scenario: Fleet up still chooses the fleet

- **WHEN** `spinloop up` runs in a directory containing both `fleet.yaml` and a Spinloop
- **THEN** the fleet is started and the local Spinloop is not used for dispatch

## REMOVED Requirements

### Requirement: Foreground serve exposes one existing instance

**Reason**: The alpha `serve --api` mode is removed; control-API ownership belongs to `spinloop daemon`.
**Migration**: Run `spinloop daemon` and use its instance routes.

### Requirement: Foreground serve and up dispatch are unchanged

**Reason**: Replaced by `Foreground serve and up dispatch remain separate` to remove the alpha foreground API scenario.
**Migration**: Foreground serve and fleet-first `up` behaviour is unchanged; run `spinloop daemon` for control-API access.
