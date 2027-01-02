# lambda-gateway-hosting Specification

## Purpose
Hosts the spinloop fleet gateway on AWS Lambda behind a Lambda Function URL,
so a fleet — in particular a fleet of cloud nodes — is served under one
OpenAI-compatible endpoint with no long-lived host: one URL, one token, and
no extra infrastructure beyond the control plane the fleet already runs on.

## Requirements

### Requirement: Deploying the gateway to Lambda

The CLI SHALL provide `spinloop gateway deploy`, naming the fleet file to
serve by `--fleet <path>`, `SPINLOOP_FLEET`, or, when neither is given,
`./fleet.yaml` in the working directory, building the gateway for the Lambda
runtime, staging the function ZIP with the fleet file and every Spinloop source
it names baked in, deploying the gateway stack through the existing `remote/`
CDK project, and printing the Function URL to name in the fleet file's gateway
section.

#### Scenario: A successful deploy yields the gateway

- **WHEN** the user runs `spinloop gateway deploy --fleet ./fleet.yaml`
  and confirms the plan
- **THEN** the gateway stack is deployed, the function ZIP carries the fleet
  file and its sources, and the output names the Function URL to name in the
  fleet file's gateway section

#### Scenario: The plan is shown before anything is built

- **WHEN** the user runs `spinloop gateway deploy` in a directory holding a
  valid `fleet.yaml` and a caller token
- **THEN** the account, region, gateway-stack resources, cost caveat and
  commands are printed before the build, the CDK deploy or any AWS-mutating
  command runs

#### Scenario: The environment names the fleet file deployed

- **WHEN** the user runs `spinloop gateway deploy` with no `--fleet` and
  `SPINLOOP_FLEET` naming a file
- **THEN** that file is the one staged and served

#### Scenario: The working directory names the fleet file deployed

- **WHEN** the user runs `spinloop gateway deploy` with no `--fleet` and no
  `SPINLOOP_FLEET`, in a directory holding `fleet.yaml`
- **THEN** that file is the one staged and served

### Requirement: The gateway deploy creates no compute and no bake

The gateway deploy SHALL NOT create any Elastic IP, EC2 instance or
environment, and SHALL NOT start an AMI bake: the gateway stack is the whole
of what it builds. When neither `--fleet` nor `SPINLOOP_FLEET` is given, it
SHALL use `./fleet.yaml`; if that file is absent, it SHALL fail naming the
expected path, `--fleet` and `SPINLOOP_FLEET`, before anything is built.

#### Scenario: Neither flag nor variable fails naming both

- **WHEN** the user runs `spinloop gateway deploy` with no `--fleet`, no
  `SPINLOOP_FLEET` and no working-directory `fleet.yaml`
- **THEN** the command fails naming the expected path, `--fleet` and
  `SPINLOOP_FLEET` as the ways to give the fleet file, and nothing is built

### Requirement: Before anything is built or deployed, the

Before anything is built or deployed, the deploy SHALL print a plan naming
the target AWS account and region, the resources the gateway stack creates,
and a qualitative cost caveat, and SHALL require explicit confirmation;
`--dry-run` SHALL print the plan and make no changes, and `--yes` SHALL
satisfy the confirmation non-interactively.

#### Scenario: Dry run changes nothing

- **WHEN** the user runs `spinloop gateway deploy --dry-run`
- **THEN** the plan is printed and no build, package-manager, `cdk` or
  AWS-mutating command runs

### Requirement: Absent `--yes` and

Absent `--yes` and `--dry-run`, the deploy SHALL prompt and SHALL treat any
answer other than an explicit yes as a decline that makes no changes. A
development build SHALL fall back to the same documented default CDK
reference as `cloud bootstrap`.

#### Scenario: Declining stops the deploy

- **WHEN** the plan is shown and the user does not confirm
- **THEN** the deploy exits without creating any resources

### Requirement: The function ZIP carries the fleet, never secrets

The function ZIP SHALL contain the gateway binary and the fleet file, baked
under `/var/task/config/`, together with every Spinloop source the fleet
file names — a node's `file` field, or a same-named subdirectory beside the
fleet file — so the gateway resolves the fleet exactly the way the
foreground gateway does, with paths relative to `/var/task/config/`.

#### Scenario: The ZIP carries the fleet file and its sources

- **WHEN** the user deploys a fleet file naming a node with `file: Spinloop`
- **THEN** the ZIP contains `/var/task/config/fleet.yaml` and
  `/var/task/config/Spinloop`, and the gateway serves the fleet from them

### Requirement: The

The ZIP SHALL NOT contain any secret: the fleet file baked in names
environment variables, and the caller token and every node and engine token
resolve from the function's environment variables at invocation time, never
from the ZIP. A node whose source the ZIP cannot provide SHALL fail the
startup the way the foreground gateway reports it, naming the node and the
fix.

#### Scenario: The ZIP carries no token value

- **WHEN** the fleet file names a token variable and the user passes the
  caller token to the deploy
- **THEN** the ZIP contains neither the caller token nor any node or engine
  token value

### Requirement: The caller token is set from the deploy, not the ZIP

The deploy SHALL set the gateway's bearer token as the function's
`SPINLOOP_GATEWAY_API_TOKEN` environment variable, from `--api-token <value>`,
exported `SPINLOOP_GATEWAY_API_TOKEN`, exported `OPENAI_API_KEY` fallback, or
the working directory's `.env` values for `SPINLOOP_GATEWAY_API_TOKEN` and
`OPENAI_API_KEY` when the exported values are absent. Explicit flags and
exported variables SHALL take precedence over the `.env`. The deploy SHALL NOT
read node or engine token values from the fleet file or its adjacent `.env`;
the working directory's `.env` is consulted only for the two caller-token
variables above. The deploy SHALL NOT write the caller token to the ZIP, the
command line, the stack outputs or the plan, and SHALL NOT use the daemon's
`SPINLOOP_API_TOKEN`.

#### Scenario: The token is set at deploy time

- **WHEN** the user runs the deploy with `SPINLOOP_GATEWAY_API_TOKEN` set in the environment
- **THEN** the deployed function carries that value as `SPINLOOP_GATEWAY_API_TOKEN`, and requests without it are refused

#### Scenario: OPENAI_API_KEY is the deploy fallback

- **WHEN** the user runs the deploy with `SPINLOOP_GATEWAY_API_TOKEN` unset and `OPENAI_API_KEY` set
- **THEN** the deployed function carries the `OPENAI_API_KEY` value as `SPINLOOP_GATEWAY_API_TOKEN`

#### Scenario: The working directory .env supplies the gateway token

- **WHEN** the user runs the deploy with no `--api-token`, no exported gateway token and no exported `OPENAI_API_KEY`, and the working directory's `.env` sets `SPINLOOP_GATEWAY_API_TOKEN`
- **THEN** the deployed function carries that `.env` value as `SPINLOOP_GATEWAY_API_TOKEN`

#### Scenario: The working directory .env supplies the fallback token

- **WHEN** the user runs the deploy with no `--api-token`, no exported gateway token and no exported `OPENAI_API_KEY`, and the working directory's `.env` sets only `OPENAI_API_KEY`
- **THEN** the deployed function carries that `.env` value as `SPINLOOP_GATEWAY_API_TOKEN`

#### Scenario: Exported variables beat the working directory .env

- **WHEN** the user runs the deploy with an exported `SPINLOOP_GATEWAY_API_TOKEN` and a different value in the working directory's `.env`
- **THEN** the exported value is the one used for the deployed function

#### Scenario: No token at deploy time refuses to deploy

- **WHEN** the user runs the deploy with no token given, no exported gateway token or `OPENAI_API_KEY`, and no working-directory `.env` token
- **THEN** the deploy fails naming the fix, before anything is built

### Requirement: The gateway SHALL refuse to serve without

The gateway SHALL refuse to serve without a token — the same startup refusal
the foreground gateway makes — and SHALL NOT listen on an address where a
missing token would be unenforced, which for a Function URL means the token
SHALL be required.

#### Scenario: No token at deploy time refuses to deploy

- **WHEN** the user runs the deploy with no token given and no
  `SPINLOOP_API_TOKEN` set
- **THEN** the deploy fails naming the fix, before anything is built

### Requirement: The gateway stack serves the gateway

The gateway stack SHALL create a custom-runtime Lambda function (the Go
gateway binary) with a Lambda Function URL, and SHALL grant the function's
role only what the gateway needs: invoking the control-plane functions it
calls — start for a wake, stats for status and metrics, and env for each
cloud node's engine key.

#### Scenario: The stack grants only what the gateway needs

- **WHEN** the gateway stack is deployed
- **THEN** the function's role can invoke the start, stats and env
  control-plane functions and nothing else

#### Scenario: The URL serves the gateway with its own token

- **WHEN** a caller requests the Function URL with the gateway's bearer token
- **THEN** the gateway answers as it does in the foreground hosting —
  `/health`, `/v1/models`, `/v1/fleet` and `POST /v1/chat/completions` /
  `/v1/completions` — and a request without the token is refused `401`

### Requirement: The control plane's endpoints are stated outright

The control plane's endpoints are stated outright in the function's
environment (`SPINLOOP_CLOUD_START_URL`, `SPINLOOP_CLOUD_STOP_URL`,
`SPINLOOP_CLOUD_STATS_URL`, `SPINLOOP_CLOUD_ENV_URL`), which is a complete
set of endpoint variables — a plane in its own right, resolved without a
CloudFormation read — so the role SHALL NOT carry any CloudFormation
permission. The stack SHALL create a log group with a bounded retention.

#### Scenario: A streamed reply passes through

- **WHEN** a caller requests a streamed completion and the chosen engine
  streams its reply
- **THEN** the caller receives the stream as the engine sent it

### Requirement: The Function URL SHALL NOT be configured

The Function URL SHALL NOT be configured with any authorisation of its own
beyond `NONE` — the gateway's own bearer token is the only caller gate,
exactly as in the foreground hosting. The Function URL SHALL be configured
to stream its response (`RESPONSE_STREAM`), so a streamed engine reply
passes through to the caller as it is produced, as the gateway's contract
requires.

#### Scenario: The URL streams rather than buffers

- **WHEN** the Function URL is configured
- **THEN** it is configured for `RESPONSE_STREAM`, not buffered

### Requirement: The function's timeout SHALL be long enough

The function's timeout SHALL be long enough for a cold wake — the gateway's
wake timeout plus margin — so a request held for a wake is not cut off by
the function's own limit.

#### Scenario: The hosted gateway reads each cloud node's key from the plane

- **WHEN** the hosted gateway routes a request to a cloud node
- **THEN** it reaches the node's engine with the key the plane's env function
  returns for that node, and the function's environment holds no engine key

### Requirement: The gateway behaves as the foreground gateway

The Lambda-hosted gateway SHALL answer the same surface, with the same
semantics, as the foreground gateway: the same paths, the same caller
authentication, the same body limit, the same routing and wake, the same 404
that names the served paths, and the same health path that touches no node.

#### Scenario: A missing token variable fails at cold start

- **WHEN** the fleet file names a token variable that is set nowhere
- **THEN** the function fails at cold start naming the node and the
  variable, rather than answering per request

#### Scenario: An unknown path is named as such

- **WHEN** a request is made to a path the gateway does not serve
- **THEN** the response is `404` naming the paths the gateway serves

### Requirement: A cold start SHALL resolve the fleet

A cold start SHALL resolve the fleet file and every token reference the way
the foreground gateway does, and SHALL fail at cold start naming the problem
— a missing fleet file, a token variable set nowhere, or a node whose source
cannot resolve — rather than listening and failing per request. The gateway
SHALL NOT write the fleet file, its sources, or the tokens it resolves to
any output or log line.

#### Scenario: Health touches no node

- **WHEN** the health path is requested and every node is unreachable
- **THEN** it still answers that the gateway is up

### Requirement: The gateway reaches deployed cloud nodes regardless of the deploying machine

The gateway stack SHALL place the gateway's function VPC-attached to the
control plane's own VPC, in the private subnets routed through the NAT
gateway — the same network the engines live in — with the gateway's own
security group (outbound only, no ingress).

#### Scenario: A deployed gateway reaches an engine with no entry for the deploying machine
- **WHEN** the gateway stack is deployed and an environment is deployed with
  an allowed CIDR and the gateway security group admitted alongside it
- **THEN** the gateway reaches that environment's engine at its VPC-private
  IP over the gateway's security group

#### Scenario: The deploy reconciles the ingress to the deploying machine and the gateway
- **WHEN** the environment deploy runs and supplies an allowed CIDR while
  the gateway is deployed
- **THEN** the environment's security group admits the deploying machine's
  CIDR, the gateway's security group and the control plane's security group,
  and the gateway reaches the engine

#### Scenario: A torn-down gateway is no longer admitted
- **WHEN** the gateway stack is destroyed and the environment is deployed
- **THEN** the environment's security group admits only the deploying
  machine's CIDR and the control plane's security group

#### Scenario: The gateway never widened the engines' ingress
- **WHEN** the gateway stack is deployed or destroyed
- **THEN** no engine security group admits `0.0.0.0/0` and the deploying
  machine's CIDR is still the per-environment scoped rule

#### Scenario: The gateway states the plane outright
- **WHEN** the gateway stack is deployed
- **THEN** the function carries the control plane's start, stop, stats and
  env URLs as `SPINLOOP_CLOUD_START_URL`, `SPINLOOP_CLOUD_STOP_URL`,
  `SPINLOOP_CLOUD_STATS_URL` and `SPINLOOP_CLOUD_ENV_URL`, so the gateway
  resolves the plane without a CloudFormation read at runtime
  The control plane's VPC SHALL
carry a private subnet per AZ beside its public subnets, each routed through
a NAT gateway (one per AZ), so the gateway reaches the control-plane
functions over the internet and the engines over the VPC network.
  The
gateway SHALL reach a deployed cloud node at that node's VPC-private IP —
the instance's private address, carried in the start Lambda's status reply
as `private_ip` — not at the public EIP, and the gateway SHALL NOT reach
the engine over the public EIP.
  The stack SHALL record the gateway's
security group id in the well-known SSM parameter
`/cloud-vm-llm/gateway/security-group-id`, destroyed with the stack, so the
control plane can admit the gateway on every environment's ingress without
knowing where the gateway lives.
  The control plane's environment deploy
SHALL reconcile the environment's ingress to admit the deploying machine's
CIDR, the gateway's security group and the control plane's security group —
an SG-to-SG rule alongside the CIDR — on the engine port, and to admit the
control plane's security group alone on the control API's port, so the
gateway and the control plane reach every deployed cloud node whether or not
the node has an SG entry for the deploying machine.
  The gateway stack SHALL NOT widen the
engines' ingress to `0.0.0.0/0` or otherwise weaken the per-environment
scoped ingress, and the gateway stack SHALL NOT write the engine security
groups itself: the deploy Lambda remains the durable owner of the ingress
reconciliation.
  A torn-down gateway (destroyed stack, parameter destroyed
with it) SHALL stop being admitted: the deploy Lambda SHALL read the
parameter best-effort and reconcile to just the deploying CIDR and the
control plane's security group on the engine port when the gateway is not
deployed.

### Requirement: Showing the deployed gateway

The CLI SHALL provide `spinloop gateway status`, printing the deployed gateway's
Function URL, stack state and configured node names. It SHALL read the stack live
and probe `/v1/fleet` with the gateway's bearer token from `--api-token`,
`SPINLOOP_GATEWAY_API_TOKEN`, the fleet gateway section's `tokenEnv`, or
`OPENAI_API_KEY`, including the `.env` beside the fleet file. An unanswering
gateway SHALL fail the command naming it. The verb `show` SHALL NOT remain
available in its place.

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

#### Scenario: A missing fleet file does not fail the stack read

- **WHEN** the user runs `spinloop gateway status` with a deployed stack and no fleet file is present
- **THEN** the stack read still succeeds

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
stack publishes, made with the caller token resolved as described in
"Showing the deployed gateway". The probe is never a mutation.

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

### Requirement: Destroying the gateway

The CLI SHALL provide `spinloop gateway destroy`, which SHALL remove
the gateway stack, with the same explicit-consent and `--dry-run`/`--yes`
semantics as the deploy. It SHALL NOT remove any other stack or resource,
and SHALL NOT touch any environment, instance or control-plane function.

#### Scenario: A successful destroy removes the gateway stack

- **WHEN** the user runs `spinloop gateway destroy` and confirms
- **THEN** the gateway stack is removed and no other stack or resource is
  touched

#### Scenario: Dry run changes nothing

- **WHEN** the user runs `spinloop gateway destroy --dry-run`
- **THEN** the plan is printed and no stack is removed
