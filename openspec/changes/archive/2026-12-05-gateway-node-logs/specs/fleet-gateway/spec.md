# fleet-gateway — Delta

## ADDED Requirements

### Requirement: `spinloop gateway logs` signposts to the command that reads them

`spinloop gateway logs` SHALL NOT stream logs itself: the gateway's logs are
read by `spinloop logs --node gateway`. Running it SHALL fail, naming
`spinloop logs --node gateway` as the command that reads the fleet's gateway
logs, and naming the fleet file in play — the `--fleet` value given to it when
one is given, otherwise the working directory's default `fleet.yaml` — so the
command it names can be run verbatim.

#### Scenario: The signpost names the command and the fleet file

- **WHEN** the operator runs `spinloop gateway logs` in a directory holding a
  `fleet.yaml`
- **THEN** it fails naming `spinloop logs --node gateway` as the command that
  reads the gateway's logs, with the working directory's `fleet.yaml` as the
  fleet in play

#### Scenario: An explicit fleet file is named in the signpost

- **WHEN** the operator runs `spinloop gateway logs --fleet ./cluster.yaml`
- **THEN** the command it is pointed at names `--fleet ./cluster.yaml`
