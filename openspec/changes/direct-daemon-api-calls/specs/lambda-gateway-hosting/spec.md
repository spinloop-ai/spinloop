# Spec Delta

## MODIFIED Requirements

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
CIDR, the gateway's security group and the control plane's security group —
an SG-to-SG rule alongside the CIDR — on the engine port, and to admit the
control plane's security group alone on the control API's port, so the
gateway and the control plane reach every deployed cloud node whether or not
the node has an SG entry for the deploying machine. The gateway stack
SHALL NOT widen the engines' ingress to `0.0.0.0/0` or otherwise weaken the
per-environment scoped ingress, and the gateway stack SHALL NOT write the
engine security groups itself: the deploy Lambda remains the durable owner of
the ingress reconciliation. A torn-down gateway (destroyed stack, parameter
destroyed with it) SHALL stop being admitted: the deploy Lambda SHALL read
the parameter best-effort and reconcile to just the deploying CIDR and the
control plane's security group on the engine port when the gateway is not
deployed.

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
  machine's CIDR and the control plane's security group

#### Scenario: The gateway never widened the engines' ingress

- **WHEN** the gateway stack is deployed or destroyed
- **THEN** no engine security group admits `0.0.0.0/0` and the deploying
  machine's CIDR is still the per-environment scoped rule

#### Scenario: The gateway states the plane outright

- **WHEN** the gateway stack is deployed
- **THEN** the function carries the control plane's start, stop and stats
  URLs as `SPINLOOP_CLOUD_START_URL`, `SPINLOOP_CLOUD_STOP_URL` and
  `SPINLOOP_CLOUD_STATS_URL`, so the gateway resolves the plane without a
  CloudFormation read at runtime
