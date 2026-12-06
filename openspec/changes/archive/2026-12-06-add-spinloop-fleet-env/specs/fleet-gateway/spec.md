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

### Requirement: Showing a non-deployed gateway

When no gateway stack is deployed, `spinloop gateway show` SHALL read the
fleet file's gateway section — `--fleet <path>` or `SPINLOOP_FLEET`, default
`./fleet.yaml` — and
probe the gateway it names: the gateway's own `/health`, reached with the
token the section names (resolved the way a caller's token is resolved
elsewhere, and never printed). The command SHALL print the gateway's address
and the version the gateway reported. AWS credentials are not required for
this path.

#### Scenario: Show prints the address and the version

- **WHEN** the user runs `spinloop gateway show` and no gateway stack is deployed
- **THEN** the output names the gateway's address and the version the gateway's health path reported

#### Scenario: An unreachable gateway still prints the address

- **WHEN** the gateway named by the fleet file does not answer its health path
- **THEN** the output still names the gateway's address, the version line is omitted, and the reason is noted to stderr

#### Scenario: No gateway section fails naming the fix

- **WHEN** the user runs `spinloop gateway show`, no gateway stack is deployed, and the fleet file names no gateway section
- **THEN** the command fails naming the fleet file and the gateway section to add

#### Scenario: The environment names the fleet file shown

- **WHEN** the user runs `spinloop gateway show` with no `--fleet` and
  `SPINLOOP_FLEET` naming a file with no gateway section
- **THEN** the failure names the variable's file and the section to add