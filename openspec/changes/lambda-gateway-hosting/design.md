# Design

## Context

See proposal.md — Why. The gateway today is a foreground `spinloop gateway`
process over `internal/gateway` (an `http.Handler`), wired to `internal/fleet`
for routing, wake and key handling, and served by `cmd/spinloop/gateway.go`.
The `cloud` feature deploys an account-level control plane — a CDK project in
`remote/` whose Lambda functions expose Function URLs with `AWS_IAM` auth —
driven by `spinloop cloud` (bootstrap/bake/deploy). The gateway is stateless
HTTP with an in-memory reading cache (`cacheTTL`, `sourcesTTL`); nothing in
the handler depends on a long-lived process, which is what makes Lambda hosting
possible.

## Goals / Non-Goals

**Goals:**
- Deploy the gateway to AWS Lambda behind a Function URL, reusing the
  existing `internal/gateway` handler and the existing `remote/` CDK project.
- Keep the foreground `spinloop gateway` hosting exactly as it is.
- Preserve the gateway's contract in Lambda hosting: the same paths, the same
  bearer-token gate, the same routing/wake, streamed replies, the same startup
  failure modes.

**Non-Goals:**
- Hosting the foreground gateway anywhere else (ECS, Fargate, a VPS).
- A fleet file stored outside the function (S3, Secrets Manager) — the fleet
  file is baked into the ZIP, per the deployment shape chosen.
- Storing the caller token in Secrets Manager — the caller token is set as a
  function environment variable at deploy time, consistent with the fleet
  file's token model (names a variable, never a value).
- Streaming the request body through (requests are still read in full, as the
  gateway does today, with the 64 MiB limit).
- A fleet-node provisioning or orchestration layer — this hosts the gateway,
  it does not deploy the fleet.

## Decisions

### D1: The gateway serves as an AWS Lambda custom-runtime binary

The Go gateway binary is built for `linux/arm64` (matching the plane's
`ARM_64` Lambdas) and deployed as a custom-runtime Lambda. The foreground
server stays the default hosting; the Lambda entrypoint is a new hidden
mode of the existing `gateway` command (selected by the `SPINLOOP_LAMBDA=1`
environment variable the function carries — the runtime invokes the ZIP's
binary with no arguments, so the mode is detected, not flagged) that builds
the same handler and registers it with the AWS Lambda Go adapter
(`github.com/aws/aws-lambda-go`) instead of listening. `internal/gateway` is
unchanged — the adapter translates Lambda Function URL events into
`http.Request`s and responses back out, so the handler's routing, wake,
authentication and body limit are literally the same code. The fleet file
defaults to the one the ZIP baked in (`/var/task/config/fleet.yaml`, or
`SPINLOOP_FLEET_PATH`), and the binary is invoked as `bootstrap`.

Alternatives considered:
- *A separate `spinloop gateway-lambda` command* — rejected: it would fork
  the launch path the codebase deliberately keeps single.
- *A Node/TypeScript gateway reimplementation* — rejected: it would duplicate
  ~700 lines of routing/wake logic and drift from the Go contract.

### D2: Streaming through a Function URL with `RESPONSE_STREAM`

The Function URL SHALL be created with `invokeMode: RESPONSE_STREAM`, and the
gateway SHALL return a streaming response (`events.LambdaFunctionURLStreamingResponse`)
so a streamed engine reply passes through as it is produced — the gateway's
contract (`FlushInterval: -1`). The aws-lambda-go adapter requires compiling
with `-tags lambda.norpc` or a `provided`/`provided.al2` runtime for the
streaming response type; the design pins `provided.al2` (the plane already
uses arm64 runtimes and a provided runtime needs no managed runtime image).
Buffered mode (`BUFFERED`, the Function URL default) is not acceptable: it
would break the streamed-reply contract. The 20 MB soft limit on streamed
payloads is a documented known limit, noted in Risks.

Alternatives considered:
- *Buffered responses* — rejected: breaks streaming.
- *API Gateway proxy integration* — rejected: API Gateway's 10 MB limit and
  lack of chunked encoding; Function URL is the direct, streaming-capable
  path.

### D3: The fleet file is baked into the function ZIP

The deploy reads the fleet file from the user's machine and stages a ZIP:
the gateway binary plus `/var/task/config/fleet.yaml` and every Spinloop
source the fleet file names (a node's `file:` field, or a same-named
subdirectory beside the fleet file). The gateway resolves the fleet with
`fleet.Resolve("/var/task/config/fleet.yaml")` and relative paths exactly
the way the foreground gateway does — the file's `Dir` is `/var/task/config`,
which is what the adjacent-`.env` lookup and the node Spinloop resolution
already use. A node whose source is an alias cannot resolve in the
function (the alias registry is machine-local) and fails the startup the way
the foreground gateway reports it.

Alternatives considered:
- *Fleet file in S3* — rejected for this change (a copy step per deploy, an
  IAM grant for read, and a runtime read): the deployment shape is a baked
  file, and the ZIP is rebuilt on every deploy, which is the refresh story.
- *Fleet file contents as an env var* — rejected: the fleet file is prose
  YAML; an env var is a poor carrier for it, and the ZIP needs a real file
  for the Spinloop sources anyway.

### D4: The caller token and every other token resolve from the function's
environment

Tokens never enter the ZIP. The deploy reads the caller token from
`--api-token` or the `SPINLOOP_API_TOKEN` environment variable (the same
variable the foreground gateway reads) and sets it as the function's
`SPINLOOP_API_TOKEN` env var — the only token a Function URL caller presents.
Node and engine tokens are the fleet file's own references, resolved at
invocation time from the function's environment (never from the ZIP). The
startup refusal for a token variable set nowhere is identical to the
foreground gateway's.

Alternatives considered:
- *Secrets Manager* — rejected for this change (a runtime read per cold
  start, an IAM grant and a secret to manage); recorded as a future
  refinement.
- *`--api-token-file` baked in* — rejected: a secret must never be baked
  into a ZIP.

### D5: A new gateway stack in the existing CDK project

The gateway deploys as a new stack — `cloud-vm-llm-gateway` — in the existing
`remote/` project, driven by the same bootstrap machinery: the CLI downloads
the `remote/` tree at the binary's version (or a `--ref`), installs, and
`cdk deploy`s the new stack. The stack creates: a custom-runtime Lambda
(ARM_64, timeout 900 s — Lambda's max, covering the 5-minute default wake
timeout with margin), a Function URL (`authType: NONE`, `RESPONSE_STREAM`),
a log group (bounded retention), a gateway security group (outbound only —
no ingress), an SSM parameter recording the gateway's security group id, and
a function role scoped to: `lambda:InvokeFunctionUrl` on the start and stats
control-plane functions and `cloudformation:DescribeStacks` on the
control-plane stack (plane discovery). Nothing else. The stack exports the
Function URL, the gateway's security group id and the region as
CloudFormation outputs, which the deploy prints to name in the fleet file's
gateway section.

The function runs VPC-attached to the control plane's own VPC (the public
subnets, the same shape the engines launch into) — D6 is the network story.

Alternatives considered:
- *A separate CDK project* — rejected: it would fork the deploy machinery and
  double the source tree.
- *The same stack as the control plane* — rejected: the gateway's lifecycle
  (deploy, destroy) and its access pattern are distinct from the control
  plane's, and mixing them would force the control plane's users to hold
  gateway permissions.
- *A foreground `spinloop gateway` on an EC2 instance* — rejected: the whole
  point is a serverless front door with no long-lived host.

### D6: The gateway reaches cloud nodes over SG-to-SG, not an IP widening

A Function URL is not reachable from an arbitrary network: the engines are
reached over their public EIP, and their per-environment security group
admits only the deploying machine's CIDR. A Lambda-hosted gateway has no
address of its own — it is a set of network interfaces in the VPC — so an
IP rule for it cannot be written without widening the engines' ingress to
`0.0.0.0/0`, which would gut the per-environment scoped ingress the plane
deliberately keeps. Instead the gateway runs VPC-attached to the control
plane's own VPC, in the same public subnets the engines launch into, with
its own security group (outbound only). The engine's security group admits
that security group — an SG-to-SG rule — alongside the deploying machine's
CIDR, so the gateway reaches every deployed cloud node regardless of the
deploying machine's address.

The gateway stack records its security group id in the well-known SSM
parameter `/cloud-vm-llm/gateway/security-group-id` (default removal policy:
destroy with the stack), so the deploy Lambda — which is the durable owner
of the environment ingress reconciliation — can admit the gateway on every
environment's ingress without knowing where the gateway lives. The deploy
Lambda reads the parameter (best-effort) and reconciles the environment's
ingress to `[deploying CIDR] + [gateway SG]` — it never writes the gateway's
rule itself, and a torn-down gateway stops being admitted.

Alternatives considered:
- *Widening the engine SG to `0.0.0.0/0`* — rejected: it removes the
  per-environment scoped ingress the control plane deliberately keeps, and
  the next environment deploy's reconciliation would clobber it.
- *A NAT-attached gateway Lambda* — rejected: the control plane's VPC is
  public subnets with an IGW and no NAT (`natGateways: 0`); a NAT gateway
  would be an always-on resource for no need, and the gateway does not need
  outbound internet access beyond the control-plane calls it makes.
- *An AWS-managed Lambda prefix list for the SG* — rejected: no such prefix
  list exists in us-east-1 (only dynamodb, secretsmanager, route53-healthchecks,
  vpc-lattice, ec2-instance-connect, s3), and the VPC-attached gateway does
  not need one.
- *A second subnet/VPC for the gateway* — rejected: the gateway needs to
  reach the engines directly; a separate network would need peering or a
  route, which is more machinery for the same reachability.

### D7: The command is `spinloop cloud gateway`, not a flag on `gateway`

`spinloop cloud gateway deploy` / `destroy` — the gateway is a cloud
deployment like any other, and the `cloud` group is where `cloud` deployments
live. The deploy reuses the bootstrap's machinery (version-matched sources,
consent gate, `--dry-run`/`--yes`) rather than inventing a new one.

### D8: The gateway in Lambda does not write logs or files

The gateway's `slog` logger writes to stdout/stderr; in Lambda that is the
function's log group. The gateway writes nothing to disk. The ZIP is
read-only.

## Risks / Trade-offs

- [The 20 MB soft limit on streamed responses] → Accepted and documented: a
  streamed reply larger than the limit will be cut short. The gateway's own
  64 MiB request-body limit is separate and unchanged. Raise the soft limit
  via the Service Quota console if a fleet needs it; this is a documented
  known limit of the hosting, not a defect.
- [No long-lived process means no shared reading cache across invocations] →
  Accepted: the reading cache is per-process, so a burst of requests arriving
  on different invocations pays a fan-out each. Cold starts also pay the
  fleet resolution (fleet file read + token resolution) per invocation, which
  is cheap (a local file read). The wake coalescing the gateway does
  in-process (one wake per node per burst) is only as strong as the burst's
  distribution across invocations — two requests on different invocations may
  race the same node's wake; the gateway's per-candidate `Wake` coalescing
  (409 + take-the-node) still bounds it to one engine start per node.
- [A Function URL is public] → Accepted: the Function URL is `NONE` auth and
  is gated solely by the gateway's bearer token, exactly as a foreground
  gateway on a public address is. The deploy SHALL refuse to deploy without
  a token, and SHALL say why, rather than deploying an ungated gateway.
- [The Go binary is larger and slower to build than the TypeScript plane] →
  Accepted: the binary is built at deploy time on the user's machine, not in
  CI; the build is a single `go build` for `linux/arm64`.
- [Daemon nodes from a Lambda-hosted gateway] → Accepted: a daemon node is a
  network address; a Lambda can reach one. Nothing in the hosting changes
  that, and no node kind is excluded.
- [The `.env` beside the fleet file is absent in the function] → Accepted:
  the fleet file's `.env` lookup degrades to the environment; tokens are
  expected from the function's environment, never from a baked `.env` (which
  would be a secret in the ZIP).

## Migration Plan

This is a new hosting path, not a migration: `spinloop gateway` (foreground)
is unchanged and stays the default. A user adopts Lambda hosting by running
`spinloop cloud gateway deploy --fleet <path>` once per fleet and naming the
printed Function URL in the fleet file's gateway section. Rollback is
`spinloop cloud gateway destroy`.

## Open Questions

- The exact handler/adapter invocation signature and the `-tags lambda.norpc`
  pin are pinned at apply time against the current aws-lambda-go version;
  the specs do not depend on the exact type names.
- The caller token's env var value in the stack's `environment` block is a
  plaintext function env var (visible in the console). A Secrets Manager
  refinement is a plausible future change; recorded as an open refinement,
  not a blocker.
