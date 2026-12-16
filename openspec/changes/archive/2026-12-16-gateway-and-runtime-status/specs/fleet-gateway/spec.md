# Spec Delta

## MODIFIED Requirements

### Requirement: Showing a non-deployed gateway

When no gateway stack is deployed, `spinloop gateway status` SHALL read the
fleet file's gateway section — `--fleet <path>` or `SPINLOOP_FLEET`, default
`./fleet.yaml` — and
probe the gateway it names: the gateway's own `/health`, reached with the
token the section names (resolved the way a caller's token is resolved
elsewhere, and never printed). The command SHALL print the gateway's address
and the version the gateway reported. AWS credentials are not required for
this path.

#### Scenario: Show prints the address and the version

- **WHEN** the user runs `spinloop gateway status` and no gateway stack is deployed
- **THEN** the output names the gateway's address and the version the gateway's health path reported

#### Scenario: An unreachable gateway still prints the address

- **WHEN** the gateway named by the fleet file does not answer its health path
- **THEN** the output still names the gateway's address, the version line is omitted, and the reason is noted to stderr

#### Scenario: No gateway section fails naming the fix

- **WHEN** the user runs `spinloop gateway status`, no gateway stack is deployed, and the fleet file names no gateway section
- **THEN** the command fails naming the fleet file and the gateway section to add

#### Scenario: The environment names the fleet file shown

- **WHEN** the user runs `spinloop gateway status` with no `--fleet` and
  `SPINLOOP_FLEET` naming a file with no gateway section
- **THEN** the failure names the variable's file and the section to add
