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
resolves it (the `--api-token` flag, else `SPINLOOP_API_TOKEN`). The node
list is a property of a reachable gateway, so a gateway that answers nothing
SHALL fail the command naming the gateway.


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

#### Scenario: A missing token omits the probes, not the deploy facts

- **WHEN** the user runs `spinloop gateway show` and no caller token resolves — no `--api-token` flag and no `SPINLOOP_API_TOKEN` environment variable
- **THEN** the output still names the Function URL, the gateway stack and its state, and the region; the version and node list lines are omitted and the reason is noted to stderr

## ADDED Requirements

### Requirement: The fleet-file path prints the node list too


When no gateway stack is deployed (or no AWS credentials resolve),
`spinloop gateway show` SHALL read the fleet file's gateway section instead
and SHALL print the node names that gateway reports, probed from the same
`/v1/fleet` endpoint with the token the section names. The fleet-file path
is best-effort: an unanswering gateway SHALL omit the node list and note the
reason on stderr, leaving the address printed and the command exiting
successfully.


#### Scenario: The fleet file path prints the node list

- **WHEN** the user runs `spinloop gateway show` and no gateway stack is deployed
- **THEN** the output names the gateway's address from the fleet file, and the configured node names in the topology's file order

#### Scenario: An unanswering gateway omits the node list

- **WHEN** the user runs `spinloop gateway show` and no gateway stack is deployed, and the fleet file's gateway does not answer `/v1/fleet`
- **THEN** the address is still printed, the node list line is omitted and the reason is noted to stderr
