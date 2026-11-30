# Proposal

## Why

The control-plane Lambdas (start, stop, stats) reach the on-instance daemon
over SSM Run Command: an AWS-managed shell document, polled every 1.5 s to
completion, with stdout truncated at 24 000 characters and a SendCommand grant
carried by every one of the three functions — most of it unneeded. The same
VPC the engines live in already serves the gateway directly over HTTP, so the
Lambdas can reach the daemon the same way: the function runs in the VPC and
calls the daemon at the instance's VPC-private IP. This is the remaining
"SSM invokes the daemon" path in the control plane, and replacing it removes
the slow, truncated, grant-heavy shell hop entirely.

## What Changes

- **BREAKING (instance-side contract): the daemon listens non-loopback.** The
  boot writes the daemon unit to bind `0.0.0.0:4242` with a per-environment
  bearer token read from a root-only file (`--api-token-file`), instead of the
  loopback-only, tokenless bind it uses today. The token is a per-environment
  Secrets Manager secret created by deploy, like the API key, and read by the
  boot through the instance's existing secrets grant.
- **The lifecycle Lambdas run in the VPC.** `start`, `stop` and `stats`
  become VPC-attached to the control plane's public subnets (the same subnets
  the engines launch into, so their AWS API calls stay off the NAT gateway —
  the property that kept them outside the VPC) with their own outbound-only
  security group. The gateway is unchanged.
- **The environment security group admits the control plane.** The deploy
  Lambda reconciles ingress to the deploying CIDR + gateway SG (if any) +
  control-plane SG on the engine port, and to the control-plane SG alone on
  the daemon port (4242). The control plane records its SG id in the
  well-known SSM parameter `/cloud-vm-llm/control-plane/security-group-id`,
  read best-effort by deploy, exactly the pattern the gateway uses.
- **Every daemon call becomes direct HTTP.** Metrics, status, version, the
  idle scrape, the engine start request, the engine stop request, the status
  branch's activity read, and the wake's daemon-answers and health polls are
  all `fetch` calls to the private IP, authenticated with the per-environment
  token — no more `curl` over SSM, and no more polling a shell document.
- **SSM remains only for the boot-failure marker.** The marker file is read by
  SSM (the only remaining SSM call on the wake path), because there is no HTTP
  endpoint for a file on disk. The start Lambda keeps the SendCommand /
  GetCommandInvocation grants the marker read needs; the stop and stats
  Lambdas drop their SSM grants entirely.
- **The crash-nudge script is written at boot, not baked.** The boot writes
  `/usr/local/bin/spinloop-nudge` fresh (reading the token file at runtime)
  instead of the AMI baking a tokenless curl — no AMI re-bake, and no token
  ever sits in the script.
- **The engine health check goes direct too** (engine port admitted to the
  control-plane SG), so the wake path makes no daemon-related SSM calls.

## Capabilities

### New Capabilities
- None — everything fits existing capabilities.

### Modified Capabilities
- `remote-engine-host`: the daemon binds non-loopback behind a bearer token;
  control Lambdas read the daemon over the VPC network at the instance's
  VPC-private IP instead of over SSM; the environment SG admits the control
  plane.
- `environment-deployment`: deploy provisions a per-environment daemon-token
  secret alongside the API key.
- `lambda-gateway-hosting`: the deploy's ingress reconcile also admits the
  control plane's security group, and the daemon port admits the control
  plane alone.

## Impact

- `remote/lambda/shared/daemon.ts` — the SSM curl commands become a direct
  HTTP client (`fetch`) against the private IP.
- `remote/lambda/start|stop|stats/index.ts` — daemon calls, the wake's health
  poll and the status branch become direct HTTP; the marker read and the boot
  failure stay SSM.
- `remote/lambda/shared/aws.ts` — `startEngineDaemon` / `stopEngineDaemon` /
  the idle scrape become direct HTTP; the marker read stays SSM.
- `remote/lambda/runners/daemon-boot.ts` and `remote/lambda/start/index.ts` —
  the boot writes the daemon unit with the non-loopback bind and the
  token-file ExecStart, fetches the daemon token, and writes the crash-nudge
  script fresh.
- `remote/lib/llm-stack.ts` — the three Lambdas are VPC-attached with a new
  control-plane security group (outbound-only), an SG-id SSM parameter,
  narrowed SSM grants.
- `remote/lambda/deploy/index.ts` + `remote/lambda/shared/environments.ts` —
  the SG reconcile covers both ports and admits the control plane; the
  daemon-token secret is created on first deploy and deleted on undeploy.
- `remote/lib/image-stack.ts` — no change to the bake (the boot overwrites the
  nudge script at every launch); the baked nudge script becomes inert.
- `remote/docs/architecture.md`, `docs/http-api.md` — the SSM relay is gone.
- The `daemon-api` and `daemon-api-contract` purposes (the one prose line that
  says the Lambdas curl the API over SSM) are updated in place at apply time.
- Tests in `remote/test/` for the boot script, the SG reconcile, the daemon
  client and the three Lambdas.
