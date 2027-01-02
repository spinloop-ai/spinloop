# Spec Delta

## MODIFIED Requirements

### Requirement: The caller token is set from the deploy, not the ZIP

The deploy SHALL set the gateway's bearer token as the function's
`SPINLOOP_GATEWAY_API_TOKEN` environment variable, from `--api-token <value>`,
the `SPINLOOP_GATEWAY_API_TOKEN` environment variable, or the `OPENAI_API_KEY`
fallback when the gateway-specific variable is not set. The deploy SHALL NOT
read the token from the fleet file or its adjacent `.env`, and SHALL NOT accept
a token from the ZIP. The daemon's `SPINLOOP_API_TOKEN` SHALL NOT be used as the
gateway's token.

#### Scenario: The token is set at deploy time

- **WHEN** the user runs the deploy with `SPINLOOP_GATEWAY_API_TOKEN` set in the environment
- **THEN** the deployed function carries that value as `SPINLOOP_GATEWAY_API_TOKEN`, and requests without it are refused

#### Scenario: OPENAI_API_KEY is the deploy fallback

- **WHEN** the user runs the deploy with `SPINLOOP_GATEWAY_API_TOKEN` unset and `OPENAI_API_KEY` set
- **THEN** the deployed function carries the `OPENAI_API_KEY` value as `SPINLOOP_GATEWAY_API_TOKEN`

#### Scenario: No token at deploy time refuses to deploy

- **WHEN** the user runs the deploy with no token given and neither `SPINLOOP_GATEWAY_API_TOKEN` nor `OPENAI_API_KEY` set
- **THEN** the deploy fails naming the fix, before anything is built

### Requirement: Showing the deployed gateway

The CLI SHALL provide `spinloop gateway status`, which SHALL print the
deployed gateway's Function URL, the state of the gateway stack and the
configured node names. The command SHALL read the stack live and SHALL read
the gateway's `/v1/fleet` endpoint for the node names, presenting the
gateway's bearer token. The token SHALL resolve in this order: `--api-token`;
exported `SPINLOOP_GATEWAY_API_TOKEN`; the fleet file gateway section's
exported `tokenEnv`; exported `OPENAI_API_KEY`; then `SPINLOOP_GATEWAY_API_TOKEN`,
that `tokenEnv`, and `OPENAI_API_KEY` from the `.env` beside the fleet file.
The fleet file SHALL be optional on this path: a missing or unreadable fleet
file SHALL NOT fail the stack read, and a token that resolves nowhere SHALL omit
the probes with the reason noted rather than fail the command. A gateway that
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

#### Scenario: A token from the fleet file's .env probes the gateway

- **WHEN** the user runs `spinloop gateway status` with a deployed stack, no `--api-token`, no exported gateway variables, and the fleet file gateway section's `tokenEnv` set only in the `.env` beside the fleet file
- **THEN** the version and node-list probes present that `.env` token

#### Scenario: OPENAI_API_KEY is the status fallback

- **WHEN** the user runs `spinloop gateway status` with a deployed stack and only `OPENAI_API_KEY` supplies a token
- **THEN** the version and node-list probes present the `OPENAI_API_KEY` value

#### Scenario: An exported fleet tokenEnv wins over the .env

- **WHEN** the fleet file gateway section's `tokenEnv` is exported and the same variable or `SPINLOOP_GATEWAY_API_TOKEN` is also set in the adjacent `.env`
- **THEN** the probes present the exported `tokenEnv` value

#### Scenario: A missing token omits the probes, not the deploy facts

- **WHEN** the user runs `spinloop gateway status` and no caller token resolves from any source
- **THEN** the output still names the Function URL, the gateway stack and its state, and the region; the version and node list lines are omitted and the reason is noted to stderr

#### Scenario: The old verb is not a command

- **WHEN** the user runs `spinloop gateway show`
- **THEN** the command fails with the unknown-subcommand error and reads nothing

### Requirement: Status prints the version the gateway reported

The command SHALL also print the version the gateway reported, probed from
the gateway's own `/health` — a read-only request to the Function URL the
stack publishes, made with the caller token resolved as described in
"Showing the deployed gateway". The probe is never a mutation.

#### Scenario: Show prints the version the gateway reported

- **WHEN** the user runs `spinloop gateway status` and the gateway's health path answers the probe
- **THEN** the output names the version the gateway reported, probed from the Function URL's `/health`

#### Scenario: A gateway that does not answer still prints the deploy facts

- **WHEN** the user runs `spinloop gateway status` and the gateway does not answer the health probe (the Function URL is unreachable, or no caller token is available so the health path refuses the probe)
- **THEN** the output still names the Function URL, the stack and its state, and the region, and the version line is omitted with the reason noted to stderr
