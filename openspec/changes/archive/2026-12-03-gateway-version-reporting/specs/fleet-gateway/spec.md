# Spec Delta

## MODIFIED Requirements

### Requirement: Paths the gateway does not serve

A path other than `/v1/models`, `/v1/chat/completions`, `/v1/completions`, and
the gateway's own health path SHALL be answered with `404` naming the paths the
gateway serves. The health path SHALL answer that the gateway is up and report
the gateway's build-time version string, without contacting any node, so an
operator can tell the gateway down from the fleet down and can answer "is this
gateway on the release I expect?" without SSH access.

#### Scenario: An unknown path is named as such

- **WHEN** a request is made to a path the gateway does not serve
- **THEN** the response is `404` and names the paths it does serve

#### Scenario: The health path does not touch the fleet

- **WHEN** the health path is requested and every node is unreachable
- **THEN** it still answers that the gateway is up

#### Scenario: The health path reports the version

- **WHEN** the health path is requested
- **THEN** the response carries the gateway's build-time version string alongside that the gateway is up

## ADDED Requirements

### Requirement: Showing a non-deployed gateway

When no gateway stack is deployed, `spinloop gateway show` SHALL read the
fleet file's gateway section — `--fleet <path>`, default `./fleet.yaml` — and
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
