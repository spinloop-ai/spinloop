# Spec Delta

## MODIFIED Requirements

### Requirement: Showing the deployed gateway


The CLI SHALL provide `spinloop gateway show`, which SHALL print the
deployed gateway's Function URL, the state of the gateway stack and the
configured node names — the address the fleet is served under, whether the
deploy is healthy, and the fleet the gateway fronts. The command SHALL read
the live state of the gateway stack — its outputs and status — without
mutating anything, and SHALL read the gateway's `/v1/fleet` endpoint for the
node names, presenting the gateway's bearer token the same way the deploy
resolves it. The node list is a property of a reachable gateway, so a gateway
that answers nothing SHALL fail the command naming the gateway.


#### Scenario: Show prints the URL and the stack state

- **WHEN** the user runs `spinloop gateway show`
- **THEN** the output names the Function URL, the gateway stack and its state, and the region

#### Scenario: Verbose adds the diagnostics

- **WHEN** the user runs `spinloop gateway show --verbose`
- **THEN** the output also names the function's name, runtime, memory, timeout and log group, and the VPC with its subnets and security groups

#### Scenario: Show prints the configured node names

- **WHEN** the user runs `spinloop gateway show`
- **THEN** the output names the configured node names in the topology's file order

#### Scenario: An unreachable gateway fails naming it

- **WHEN** the user runs `spinloop gateway show` and the gateway answers nothing at `/v1/fleet`
- **THEN** the command fails naming the gateway
