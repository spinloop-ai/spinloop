# Spec Delta

## MODIFIED Requirements

### Requirement: Showing the deployed gateway

The CLI SHALL provide `spinloop gateway show`, which SHALL print the
deployed gateway's Function URL and the state of the gateway stack — the
address the fleet is served under, and whether the deploy is healthy — and
SHALL print the version the deployed gateway reported, probed from the
gateway's own `/health`. The probe SHALL be made with the caller token,
supplied the way the deploy supplies it (`--api-token` or the
`SPINLOOP_API_TOKEN` environment variable), and SHALL be a read-only request
to the gateway it reports, never a mutation. The command SHALL read the live
state of the gateway stack — its outputs and status — without mutating
anything.

#### Scenario: Show prints the URL and the stack state

- **WHEN** the user runs `spinloop gateway show`
- **THEN** the output names the Function URL, the gateway stack and its state, and the region

#### Scenario: Verbose adds the diagnostics

- **WHEN** the user runs `spinloop gateway show --verbose`
- **THEN** the output also names the function's name, runtime, memory, timeout and log group, and the VPC with its subnets and security groups

#### Scenario: Show prints the version the gateway reported

- **WHEN** the user runs `spinloop gateway show` and the gateway's health path answers the probe
- **THEN** the output names the version the gateway reported, probed from the Function URL's `/health`

#### Scenario: A gateway that does not answer still prints the deploy facts

- **WHEN** the user runs `spinloop gateway show` and the gateway does not answer the health probe (the Function URL is unreachable, or no caller token is available so the health path refuses the probe)
- **THEN** the output still names the Function URL, the stack and its state, and the region, and the version line is omitted with the reason noted to stderr
