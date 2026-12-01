# Design

## Context

The lifecycle Lambdas (start, stop, stats) reach the on-instance daemon
through SSM Run Command: an AWS-managed shell document, polled every 1.5 s
to completion, with stdout truncated at 24 000 chars, and a SendCommand grant
carried by every one of the three functions. The daemon binds loopback
(`127.0.0.1:4242`), tokenless — nothing on the network reaches it, and the
Lambdas deliberately stay outside the VPC so their SSM traffic adds no NAT
cost. The gateway proves the alternative: a Lambda in the same VPC reaches
the engine at the instance's VPC-private IP over the VPC network. See
proposal.md — Why.

One correction to the earlier draft of this design: the lifecycle Lambdas
were first proposed to run in the public subnets, on the theory that their
AWS API calls would then reach the internet directly. AWS does not work that
way — a Lambda attached to a public subnet gets no internet access at all
("Connecting a function to a public subnet doesn't give it internet access") —
so the lifecycle Lambdas cannot run there. They ride the private subnets
with the gateway, which is where the gateway already runs and where the
NAT gateways already live.

## Goals / Non-Goals

**Goals:**
- The daemon listens non-loopback behind a per-environment bearer token.
- The start, stop and stats Lambdas run VPC-attached and call the daemon
  (and the engine, for the health check) over the VPC network at the
  instance's private IP.
- The environment's security group admits the control plane on both ports.
- SSM remains only for the boot-failure marker — a file on disk with no HTTP
  endpoint.

**Non-Goals:**
- The gateway is unchanged (it already uses the VPC-private-IP pattern).
- The seed, deploy, schedule and env Lambdas are unchanged (none reaches the
  daemon).
- The daemon itself is unchanged — it already enforces the exposure rule and
  authenticates a bearer token; the cloud deployment simply starts using it.
- The crash-nudge timer stays baked; only its script is written fresh.

## Decisions

### 1. The daemon binds `0.0.0.0:4242` behind a token file

The boot writes the token file (root-only, 0600) and starts the daemon with
`--api-token-file <path>` rather than an environment variable, because the
daemon's own documentation names the file form for service managers — a
literal would sit in the unit file *and* the process list. Binding every
interface (rather than the private IP) keeps the boot simple — it does not
need to discover the private IP — and the security group, not the bind
address, is the boundary: the environment's SG admits the control plane on
the control API port and nothing else, so the daemon is unreachable from the
internet even on a public-IP instance. Binding to the private IP was
considered and rejected for that complexity.

### 2. The token is a per-environment Secrets Manager secret

A deliberate non-goal: reusing the engine API key for the daemon's control
API was considered and rejected. The engine key reaches every client of the
engine — the harness at launch, the gateway, the start reply — so sharing it
would let every one of those clients start/stop the engine, push a deploy
config, and read the engine's logs, widening a client-facing credential into
a process-control surface. The daemon token stays control-plane-only.

The deploy Lambda creates `cloud-vm-llm/<env>/daemon-token` on first deploy
(generated once, never regenerated — the API key's pattern, minus its
explicit rotation). The boot fetches it through the instance's existing
`secretsmanager:GetSecretValue` grant on the `cloud-vm-llm/*` pattern and
writes the token file. The Lambdas fetch it at call time with the same grant
(already carried by start and stats; stop gains it). The alternative —
storing the token in the deploy-config SSM parameter — was rejected: it
would put the token in a plaintext parameter readable by every Lambda that
reads deploy-config, and it would conflate the token's lifecycle with the
config's.

### 3. The lifecycle Lambdas run in the private subnets

The engines launch into the public subnets; the control plane does not.
A Lambda attached to a public subnet gets no internet access — the public
subnet route to the internet gateway is an EC2 property, not a Lambda one
("Connecting a function to a public subnet doesn't give it internet access",
per AWS), so a public-subnet lifecycle Lambda could not make any of its
AWS API calls (EC2, SSM, Secrets Manager, Scheduler, logs) and would be
undeployable. The gateway already runs in the private subnets and gets
internet access through the NAT gateway; the lifecycle Lambdas ride the
same subnets, for the same reason. The NAT data-processing cost on their
AWS API calls is accepted: the volume is tiny (a handful of calls per
wake, stop or stats request) and the gateway is already paying for the
NAT gateways. The environment SG is outbound-only, so a private-subnet ENI
is no new exposure for a function with no inbound role. The public
subnets remain for the engines alone (public IP on launch, direct internet
access); the gateway and the lifecycle Lambdas stay in the private
subnets.

### 4. One outbound-only security group for the three Lambdas

A single `ControlPlaneSg` in the control-plane stack, outbound-only, shared
by start, stop and stats — the same shape as the gateway's one SG. The stack
records its id in the well-known SSM parameter
`/cloud-vm-llm/control-plane/security-group-id`, destroyed with the stack, so
the deploy Lambda reads it best-effort and admits it — exactly the gateway
pattern, and the same teardown-safe semantics. Per-Lambda SGs were rejected:
three near-identical SGs would make the reconcile and the docs harder to
follow for no security gain (all three functions carry the same role).

### 5. The deploy Lambda reconciles both ports

The engine port admits CIDR + gateway SG + control-plane SG (the CIDR and
the gateway keep their meaning; the control plane is a fixed account-level
source like the gateway, so it is added the same way). The control API port
(4242) admits the control-plane SG alone — no CIDR, no gateway: the daemon
is a control-plane concern, not a client-facing one. A torn-down or
unreadable control-plane record is reported as absent, never a deploy
failure — the same tolerance the gateway record gets.

### 6. The wake's health poll goes direct too

The start Lambda's health poll asks the engine's `/health` at the instance's
VPC-private IP over the VPC network, on the engine port — the port the SG
already admits the gateway on. The health check stays a poll of the engine's
own endpoint (the daemon's readiness field is not a substitute: the wake's
ready gate must answer "is the engine serving", not "has the daemon seen a
health check"). The SSM-agent-online phase is dropped: the daemon-answers
poll subsumes it — the daemon answering implies the instance is up and the
boot ran its tail — and the boot-failure marker read still tolerates the
agent being unreachable.

### 7. SSM remains only for the boot-failure marker

The marker is a file on disk; there is no HTTP endpoint for it. The start
Lambda keeps the SendCommand/GetCommandInvocation grants the marker read
needs (tag-scoped); the stop and stats Lambdas drop every SSM grant. The
`isSsmAgentOnline` gate is dropped from the status branch: the health and
activity calls decide, and a daemon that cannot be reached already reports
unhealthy / no activity.

### 8. The crash-nudge script is written at boot

The AMI bakes the nudge timer and an inert script; every boot writes
`/usr/local/bin/spinloop-nudge` fresh, reading the token file at runtime
(`TOKEN=$(cat <token file>)`, `Authorization: Bearer $TOKEN`), so no token
ever sits in the script or its process list. No AMI re-bake is needed — the
boot overwrites the baked script at every launch.

## Risks / Trade-offs

- **[Risk] Old running instances (loopback daemon, tokenless) cannot be
  called by the new control plane.** The daemon bind and token are
  instance-side contracts; an instance launched before this change answers
  no direct HTTP. → Mitigation: the control plane is deployed after the
  images that carry the new boot, and an old instance is handled by a fresh
  launch — the same "no compatibility path" rule the specs already carry.
- **[Risk] A leaked daemon token grants the control API on the instance.**
  The token authenticates a process-starting API. → Mitigation: it is a
  per-environment secret (never in the ZIP, the user data, the unit file or
  the script), the SG restricts the control API port to the control plane,
  and the token is only read by the control plane and the boot.
- **[Risk] The token file is root-only on the instance.** A boot that fails
  before writing it leaves no daemon — which is the honest failure, reported
  by the boot-failure marker. → Mitigation: the boot writes the token file
  before the daemon unit is enabled.
- **[Risk] Public-subnet ENIs for the Lambdas.** A Lambda's ENI has a public
  IP. → Mitigation: no inbound surface (outbound-only SG, no listener); the
  engines themselves carry public IPs; the gateway keeps its private-subnet
  hygiene.
- **[Risk] The control plane must be redeployed for the new SG and SSM
  parameter to exist.** → Mitigation: the control plane is a single stack
  deployed by `spinloop cloud bootstrap`; the change is deployed as one
  unit, and the deploy Lambda tolerates a missing record.
- **[Risk] Rollback is not clean for running instances.** An old boot's
  loopback daemon cannot be called by the new control plane, and a new boot's
  tokened daemon cannot be called by the old control plane's loopback curl.
  → Mitigation: the change is deployed as one unit; running instances are
  re-launched by the operator (a re-wake does not re-run the boot). This is
  the same non-rollback property the boot-install change already carries.

## Migration Plan

1. Redeploy the control plane (bootstrap) — new SG, SSM parameter, and the
   three Lambdas VPC-attached with narrowed grants.
2. Fresh instances launched afterwards boot with the new unit (non-loopback
   bind, token file) and the new crash-nudge script.
3. Instances running before the change are left as-is: the control plane
   cannot read their daemon, which reports as an unhealthy/starting wake —
   the same outcome as today's unreachable-daemon case. A re-wake does not
   re-run the boot, so old instances need a fresh launch to pick up the new
   contract.
4. The gateway is unchanged throughout; no gateway redeploy is needed.

## Open Questions

None — the genuinely deferrable details (the daemon's port constant, the
token file's exact path, the exact env-var wiring) are implementation
choices that do not change the specs, the approach or the task breakdown.
