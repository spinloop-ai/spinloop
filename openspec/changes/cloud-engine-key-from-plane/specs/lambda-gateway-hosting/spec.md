## MODIFIED Requirements

### Requirement: The gateway stack serves the gateway

The gateway stack SHALL create a custom-runtime Lambda function (the Go
gateway binary) with a Lambda Function URL, and SHALL grant the function's
role only what the gateway needs: invoking the control-plane functions it
calls — start for a wake, stats for status and metrics, and env for each
cloud node's engine key. The control plane's endpoints are stated outright in
the function's environment (`SPINLOOP_CLOUD_START_URL`,
`SPINLOOP_CLOUD_STOP_URL`, `SPINLOOP_CLOUD_STATS_URL`,
`SPINLOOP_CLOUD_ENV_URL`), which is a complete
set of endpoint variables — a plane in its own right, resolved without a
CloudFormation read — so the role SHALL NOT carry any CloudFormation
permission. The stack SHALL create a log group with a bounded retention.
The Function URL SHALL NOT be configured with any authorisation of its own
beyond `NONE` — the gateway's own bearer token is the only caller gate,
exactly as in the foreground hosting. The Function URL SHALL be configured
to stream its response (`RESPONSE_STREAM`), so a streamed engine reply
passes through to the caller as it is produced, as the gateway's contract
requires. The function's timeout SHALL be long enough for a cold wake — the
gateway's wake timeout plus margin — so a request held for a wake is not cut
off by the function's own limit.

#### Scenario: The stack grants only what the gateway needs

- **WHEN** the gateway stack is deployed
- **THEN** the function's role can invoke the start, stats and env
  control-plane functions and nothing else

#### Scenario: The URL serves the gateway with its own token

- **WHEN** a caller requests the Function URL with the gateway's bearer token
- **THEN** the gateway answers as it does in the foreground hosting —
  `/health`, `/v1/models`, `/v1/fleet` and `POST /v1/chat/completions` /
  `/v1/completions` — and a request without the token is refused `401`

#### Scenario: A streamed reply passes through

- **WHEN** a caller requests a streamed completion and the chosen engine
  streams its reply
- **THEN** the caller receives the stream as the engine sent it

#### Scenario: The URL streams rather than buffers

- **WHEN** the Function URL is configured
- **THEN** it is configured for `RESPONSE_STREAM`, not buffered

#### Scenario: The hosted gateway reads each cloud node's key from the plane

- **WHEN** the hosted gateway routes a request to a cloud node
- **THEN** it reaches the node's engine with the key the plane's env function
  returns for that node, and the function's environment holds no engine key

### Requirement: The gateway reaches deployed cloud nodes regardless of the deploying machine

The gateway stack SHALL place the gateway's function VPC-attached to the
control plane's own VPC, in the private subnets routed through the NAT
gateway — the same network the engines live in — with the gateway's own
security group (outbound only, no ingress). The control plane's VPC SHALL
carry a private subnet per AZ beside its public subnets, each routed through
a NAT gateway (one per AZ), so the gateway reaches the control-plane
functions over the internet and the engines over the VPC network. The
gateway SHALL reach a deployed cloud node at that node's VPC-private IP —
the instance's private address, carried in the start Lambda's status reply
as `private_ip` — not at the public EIP, and the gateway SHALL NOT reach
the engine over the public EIP. The stack SHALL record the gateway's
security group id in the well-known SSM parameter
`/cloud-vm-llm/gateway/security-group-id`, destroyed with the stack, so the
control plane can admit the gateway on every environment's ingress without
knowing where the gateway lives. The control plane's environment deploy
SHALL reconcile the environment's ingress to admit the deploying machine's
CIDR **and** the gateway's security group — an SG-to-SG rule — so the
gateway reaches every deployed cloud node whether or not the node has an
SG entry for the deploying machine. The gateway stack SHALL NOT widen the
engines' ingress to `0.0.0.0/0` or otherwise weaken the per-environment
scoped ingress, and the gateway stack SHALL NOT write the engine security
groups itself: the deploy Lambda remains the durable owner of the ingress
reconciliation. A torn-down gateway (destroyed stack, parameter destroyed
with it) SHALL stop being admitted: the deploy Lambda SHALL read the
parameter best-effort and reconcile to just the deploying CIDR when the
gateway is not deployed.

#### Scenario: A deployed gateway reaches an engine with no entry for the deploying machine
- **WHEN** the gateway stack is deployed and an environment is deployed with
  an allowed CIDR and the gateway security group admitted alongside it
- **THEN** the gateway reaches that environment's engine at its VPC-private
  IP over the gateway's security group

#### Scenario: The deploy reconciles the ingress to the deploying machine and the gateway
- **WHEN** the environment deploy runs and supplies an allowed CIDR while
  the gateway is deployed
- **THEN** the environment's security group admits the deploying machine's
  CIDR and the gateway's security group, and the gateway reaches the
  engine

#### Scenario: A torn-down gateway is no longer admitted
- **WHEN** the gateway stack is destroyed and the environment is deployed
- **THEN** the environment's security group admits only the deploying
  machine's CIDR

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
