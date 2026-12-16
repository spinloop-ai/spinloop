# Spec Delta

## RENAMED Requirements

- FROM: `### Requirement: Show prints the version the gateway reported`
- TO: `### Requirement: Status prints the version the gateway reported`

## MODIFIED Requirements

### Requirement: Showing the deployed gateway

The CLI SHALL provide `spinloop gateway status`, which SHALL print the
deployed gateway's Function URL, the state of the gateway stack and the
configured node names. The command SHALL read the stack live and SHALL read
the gateway's `/v1/fleet` endpoint for the node names, presenting the
gateway's bearer token the way the deploy resolves it. A gateway that
answers nothing SHALL fail the command naming the gateway. The verb `show`
SHALL NOT remain available in its place.


#### Scenario: Show prints the URL and the stack state

- **WHEN** the user runs `spinloop gateway status`
- **THEN** the output names the Function URL, the gateway stack and its state, and the region

#### Scenario: Verbose adds the diagnostics

- **WHEN** the user runs `spinloop gateway status --verbose`
- **THEN** the output also names the function's name, runtime, memory, timeout and log group, and the VPC with its subnets and security groups

#### Scenario: Show prints the configured node names

- **WHEN** the user runs `spinloop gateway status`
- **THEN** the output names the configured node names in the topology's file order

#### Scenario: An unreachable gateway fails naming it

- **WHEN** the user runs `spinloop gateway status` and the gateway answers nothing at `/v1/fleet`
- **THEN** the command fails naming the gateway

#### Scenario: A missing token omits the probes, not the deploy facts

- **WHEN** the user runs `spinloop gateway status` and no caller token resolves — no `--api-token` flag and no `SPINLOOP_API_TOKEN` environment variable
- **THEN** the output still names the Function URL, the gateway stack and its state, and the region; the version and node list lines are omitted and the reason is noted to stderr

#### Scenario: The old verb is not a command

- **WHEN** the user runs `spinloop gateway show`
- **THEN** the command fails with the unknown-subcommand error and reads nothing

### Requirement: With `--verbose`, the command SHALL also

With `--verbose`, `spinloop gateway status` SHALL also print the diagnostics:
the function's name, runtime, memory, timeout and log group, and the VPC it
runs in with its subnets and security groups, read live from the function's
own configuration. Diagnostics are the function's own configuration, so they
print only when the gateway stack is deployed; an undeployed gateway has none
to print.


#### Scenario: Verbose adds the diagnostics

- **WHEN** the user runs `spinloop gateway status --verbose` and the gateway stack is deployed
- **THEN** the output also names the function's name, runtime, memory, timeout and log group, and the VPC with its subnets and security groups

#### Scenario: An undeployed gateway prints the fleet file's address, not the diagnostics

- **WHEN** the user runs `spinloop gateway status --verbose` and the gateway stack is not deployed
- **THEN** the output names the gateway's address from the fleet file, and no diagnostics are printed

### Requirement: Status prints the version the gateway reported

The command SHALL also print the version the gateway reported, probed from
the gateway's own `/health` — a read-only request to the Function URL the
stack publishes, made with the caller token (`--api-token` or the
`SPINLOOP_API_TOKEN` environment variable). The probe is never a mutation.

#### Scenario: Show prints the version the gateway reported

- **WHEN** the user runs `spinloop gateway status` and the gateway's health path answers the probe
- **THEN** the output names the version the gateway reported, probed from the Function URL's `/health`

#### Scenario: A gateway that does not answer still prints the deploy facts

- **WHEN** the user runs `spinloop gateway status` and the gateway does not answer the health probe (the Function URL is unreachable, or no caller token is available so the health path refuses the probe)
- **THEN** the output still names the Function URL, the stack and its state, and the region, and the version line is omitted with the reason noted to stderr

### Requirement: The fleet-file path prints the node list too

When no gateway stack is deployed (or no AWS credentials resolve),
`spinloop gateway status` SHALL read the fleet file's gateway section instead
and SHALL print the node names that gateway reports, probed from the same
`/v1/fleet` endpoint with the token the section names. The fleet-file path
is best-effort: an unanswering gateway SHALL omit the node list and note the
reason on stderr, leaving the address printed and the command exiting
successfully.


#### Scenario: The fleet file path prints the node list

- **WHEN** the user runs `spinloop gateway status` and no gateway stack is deployed
- **THEN** the output names the gateway's address from the fleet file, and the configured node names in the topology's file order

#### Scenario: An unanswering gateway omits the node list

- **WHEN** the user runs `spinloop gateway status` and no gateway stack is deployed, and the fleet file's gateway does not answer `/v1/fleet`
- **THEN** the address is still printed, the node list line is omitted and the reason is noted to stderr
