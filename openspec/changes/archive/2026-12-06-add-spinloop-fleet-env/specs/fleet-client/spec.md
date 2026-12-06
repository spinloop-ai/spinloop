# Spec Delta

## MODIFIED Requirements

### Requirement: When no node would be chosen, it

When no node would be chosen, it SHALL report each node's state and the
reason it was passed over, and SHALL name what would happen on a real
launch: which node would be woken, or that none could serve it. The Spinloop
and the fleet file SHALL resolve as they do for a launch: the Spinloop path
defaults to `./Spinloop`, the fleet file comes from `--fleet`/`-f` or from
`SPINLOOP_FLEET`, and a Spinloop the user did not name explicitly picks up a
`./fleet.yaml` in the working directory.

#### Scenario: The two preferences can be compared

- **WHEN** `spinloop fleet route --prefer active` runs against a fleet whose file
  declares `prefer: idle`
- **THEN** it reports the node `active` would choose and names that preference,
  without changing the fleet file

#### Scenario: A launch that would wake a node says so

- **WHEN** `spinloop fleet route` runs and no node is serving the model but one
  could
- **THEN** it names the node a launch would wake, and does not wake it

### Requirement: It SHALL accept `--prefer` and

It SHALL accept `--prefer` and `--node` as a launch does, and SHALL name the
activity preference in force — comparing the two preferences on a live fleet
is the cheapest way to decide which one a fleet should be run with. With no
fleet file in force, the command SHALL fail naming `--fleet` and
`SPINLOOP_FLEET`.

#### Scenario: No fleet file names the flag

- **WHEN** `spinloop fleet route` runs on an explicitly named Spinloop in a
  directory holding no `fleet.yaml`, passing no `--fleet` and setting no
  `SPINLOOP_FLEET`
- **THEN** it fails saying there is no fleet file to route through, and names
  `--fleet` and `SPINLOOP_FLEET`