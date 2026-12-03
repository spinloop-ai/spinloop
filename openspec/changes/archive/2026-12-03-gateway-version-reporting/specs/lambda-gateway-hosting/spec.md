# Spec Delta

## MODIFIED Requirements

### Requirement: With `--verbose`, the command SHALL also print the diagnostics

With `--verbose`, the command SHALL also print the diagnostics: the function's
name, runtime, memory, timeout and log group, and the VPC it runs in with its
subnets and security groups, read live from the function's own configuration.
Diagnostics are the function's own configuration, so they print only when the
gateway stack is deployed; an undeployed gateway has none to print.

#### Scenario: Verbose adds the diagnostics

- **WHEN** the user runs `spinloop gateway show --verbose` and the gateway stack is deployed
- **THEN** the output also names the function's name, runtime, memory, timeout and log group, and the VPC with its subnets and security groups

#### Scenario: An undeployed gateway prints the fleet file's address, not the diagnostics

- **WHEN** the user runs `spinloop gateway show --verbose` and the gateway stack is not deployed
- **THEN** the output names the gateway's address from the fleet file, and no diagnostics are printed

## ADDED Requirements

### Requirement: Show prints the version the gateway reported

The command SHALL also print the version the gateway reported, probed from the
gateway's own `/health` — a read-only request to the Function URL the stack
publishes, made with the caller token (`--api-token` or the
`SPINLOOP_API_TOKEN` environment variable). The probe is never a mutation.

#### Scenario: Show prints the version the gateway reported

- **WHEN** the user runs `spinloop gateway show` and the gateway's health path answers the probe
- **THEN** the output names the version the gateway reported, probed from the Function URL's `/health`

#### Scenario: A gateway that does not answer still prints the deploy facts

- **WHEN** the user runs `spinloop gateway show` and the gateway does not answer the health probe (the Function URL is unreachable, or no caller token is available so the health path refuses the probe)
- **THEN** the output still names the Function URL, the stack and its state, and the region, and the version line is omitted with the reason noted to stderr
