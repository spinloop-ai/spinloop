# Spec Delta

## MODIFIED Requirements

### Requirement: With a fleet in force, --node names a fleet node

With no fleet in force the flag SHALL name a registered environment (see the
Cloud Environments specification), and its environment name SHALL key the
applied provider and supply the applied base URL exactly as an apply given
the flag does on its own. Alongside a fleet — a `./fleet.yaml` in force, a
`--fleet` flag, or `SPINLOOP_FLEET` — the same flag is not this capability's
at all: it names a node of that fleet, and this fetch never runs (see the
`fleet-routing` specification).

#### Scenario: harness without --node is unaffected
- **WHEN** the user runs `spinloop harness` with no `--node` flag
- **THEN** the command behaves as before with no cloud Lambda calls

#### Scenario: --node with a fleet is a fleet node, not an environment
- **WHEN** the user runs `spinloop harness --node dev-2` in a directory holding a `fleet.yaml` (or `--fleet` or `SPINLOOP_FLEET` is given)
- **THEN** no cloud endpoint is fetched: `dev-2` is sought among the fleet's nodes, and the launch follows the fleet-routing rules for that pin