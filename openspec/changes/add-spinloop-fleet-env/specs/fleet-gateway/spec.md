# Spec Delta

## MODIFIED Requirements

### Requirement: The gateway command

`spinloop gateway` SHALL run in the foreground, the way `spinloop serve`
does, holding the fleet file it serves: `--fleet <path>` (with the `-f
<path>` short form) when given, otherwise `SPINLOOP_FLEET` when set, otherwise
`./fleet.yaml` in the working directory, and a missing file SHALL fail naming
the expected path, as the fleet commands do.

#### Scenario: The gateway starts and answers

- **WHEN** the user runs `spinloop gateway --listen :4000` in a directory
  holding a `fleet.yaml`
- **THEN** it prints the address to name in the fleet file's `gateway` section
  and serves requests until it is stopped

#### Scenario: An explicit fleet file is served

- **WHEN** the gateway is given a `--fleet` path
- **THEN** that file is the one it serves

#### Scenario: The environment names the file served

- **WHEN** the gateway is given no `--fleet` and `SPINLOOP_FLEET` names a file
- **THEN** that file is the one it serves

### Requirement: `spinloop gateway logs` signposts to the command that reads them

`spinloop gateway logs` SHALL NOT stream logs itself: the gateway's logs are
read by `spinloop logs --node gateway`. Running it SHALL fail, naming
`spinloop logs --node gateway` as the command that reads the fleet's gateway
logs, and naming the fleet file in play — the `--fleet` value given to it when
one is given, `SPINLOOP_FLEET` where the flag was absent, otherwise the working
directory's default `fleet.yaml` — so the command it names can be run verbatim.

#### Scenario: The signpost names the command and the fleet file

- **WHEN** the operator runs `spinloop gateway logs` in a directory holding a
  `fleet.yaml`
- **THEN** it fails naming `spinloop logs --node gateway` as the command that
  reads the gateway's logs, with the working directory's `fleet.yaml` as the
  fleet in play

#### Scenario: An explicit fleet file is named in the signpost

- **WHEN** the operator runs `spinloop gateway logs --fleet ./cluster.yaml`
- **THEN** the command it is pointed at names `--fleet ./cluster.yaml`

#### Scenario: The environment's file is named in the signpost

- **WHEN** the operator runs `spinloop gateway logs` with no `--fleet` and
  `SPINLOOP_FLEET` naming a file
- **THEN** the command it is pointed at names that file as the fleet in play