# Spec Delta

## MODIFIED Requirements

### Requirement: The orchestrator command

`spinloop orchestrator` SHALL run as a long-running foreground process, the
way `spinloop gateway` and `spinloop serve` do: its lifecycle is the
process's, and it is a top-level command beside them. It SHALL take the
address of a fleet's gateway and the path of its work items file.

#### Scenario: A gateway and an items file drive the command

- **WHEN** the operator runs the command naming a reachable gateway and an
  items file, with the gateway's token in the environment
- **THEN** it reads the fleet's topology from the gateway and works the
  items file's backlog

#### Scenario: A fleet file names the gateway

- **WHEN** the operator runs the command naming no gateway, and the fleet
  file — the one the fleet flag or `SPINLOOP_FLEET` names, or the file in the
  working directory — names a gateway in its section
- **THEN** the command works against that gateway, authenticating under the
  section's token variable where the token flag was not given, the token's
  value read from the environment first, then the `.env` beside the file

### Requirement: The behaviour described here SHALL apply

The behaviour described here SHALL apply. The gateway's address comes from
an explicit flag, or — where no flag is given — from the `gateway` section
of a fleet file, the one an explicit fleet flag or `SPINLOOP_FLEET` names or
the file in the working directory; the flag, where given, wins. The items
file is a flag with a default of `./work.yaml` in the working directory.

#### Scenario: No gateway anywhere stops the command

- **WHEN** the operator names no gateway, and no readable fleet file — or
  none whose section names a gateway — is to hand
- **THEN** the command fails before it works an item, naming the flag and
  the file