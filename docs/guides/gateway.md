# Serve the fleet as a gateway

A fleet of [daemons](daemon.md) and [cloud nodes](cloud.md) is many
addresses. `spinloop gateway` puts one in front of them: an
OpenAI-compatible endpoint where each request is answered by the fleet's own
selector, and a stopped node is started — or the request refused — the way the
fleet file's wake policy says. A machine running agents then needs nothing but
a URL and one token.

```sh
spinloop gateway                    # serves ./fleet.yaml on :4000
spinloop gateway --listen 0.0.0.0:4000
spinloop gateway --api-token-file /run/secrets/gateway
```

It runs in the foreground, the way `serve` does: it holds the fleet file it
serves, and a signal shuts it down cleanly. On startup it resolves the file
and its own token, and a `tokenEnv` variable set nowhere fails here rather
than surfacing later as a per-request 401.

The same gateway can be hosted on AWS Lambda instead of on a machine — see
[Hosted on AWS Lambda](#hosted-on-aws-lambda).

## What it answers

| Path | Meaning |
| ---- | ------- |
| `GET /health` | That the gateway is up, and the gateway's build-time version — touches no node; how you tell gateway-down from fleet-down |
| `GET /v1/models` | What a request can reach: what running nodes serve, plus what a woken stopped node would start with — each item carrying the context size the gateway knows for that model |
| `POST /v1/chat/completions` | Routed to the node serving the request's `model` — or the default model when it names none |
| `POST /v1/completions` | The same, for the completions endpoint |
| `GET /v1/fleet` | The fleet's topology — what the [orchestrator](work-items.md) reads |

The body goes out unmodified and streamed replies flush as they are produced.
The caller's authorisation never travels past the gateway: the engine is
reached with the key its fleet entry names, and the reply the engine gives is
the reply the caller gets — no retry on another node; an upstream failure
names the node.

## The default model

The section can declare a `defaultModel` — the model a completion request
naming no model is answered with — and `spinloop gateway --default-model`
overrides it for one run:

```yaml
# fleet.yaml
gateway:
  url: http://gateway.internal:4000
  tokenEnv: GATEWAY_TOKEN
  defaultModel: qwen3-27b
```

A request answered with the default is routed the way a request naming it is —
a running node wins, a cold one is woken, nothing that cannot serve it is
started — with the one alteration that its body's `model` field is set to the
default. With no default declared, a model-less request is refused saying so.
A launch routed through the gateway takes the same declaration as the
harness's default model, when the gateway reports serving it. See
[The default model](../commands/gateway.md#the-default-model) for the full
behaviour.

## Waking a node

When no running node serves the model and [waking is allowed](../fleet-file.md#waking)
for at least one candidate, the gateway starts one and holds the request until
its engine answers, bounded by `--wake-timeout` (default 5m) — a timeout fails
the request and leaves the engine running, so a slow load is not thrown away.
Concurrent requests for the same model wake at most one engine: a request that
arrives mid-wake joins the one already under way, which is what keeps a burst
from booting — and billing for — more than one cloud instance.

A request nothing may serve fails without starting anything, naming the node
that would have woken and the `spinloop fleet start <node>` command that would
start it.

## Point an agent at it

A `gateway` section in the fleet file names the address and the variable
holding the token:

```yaml
# fleet.yaml
gateway:
  url: http://gateway.internal:4000
  tokenEnv: GATEWAY_TOKEN
```

```sh
spinloop code -O=./Spinloop --fleet ./fleet.yaml
```

The launch is pointed at the gateway rather than a node, and because the
gateway resolves the model per request, a launch through one needs no
Spinloop at all — `spinloop code --fleet ./fleet.yaml` is enough. The agent
holds exactly the gateway's one credential; the node tokens and engine keys
live with the gateway. A cloud node's key is read from the control plane, so
each node keeps its own and nothing needs copying into the gateway's
environment — redeploy a node with a new key and the gateway picks it up on
the next request.

## The gateway's token

Callers present it as a bearer token on every request. The same three
sources as the daemon's token — `--api-token-file`, `SPINLOOP_API_TOKEN`,
`--api-token` — and giving two at once is an error. A non-loopback listen with
no token refuses to start; the default `:4000` binds every interface, which is
why the token is not optional there.

## Hosted on AWS Lambda

A fleet with no long-lived host — in particular a fleet of cloud nodes — can
be served under one address with no machine of its own: the gateway hosted on
AWS Lambda behind a Lambda Function URL. It is the same handler, the same
paths, the same bearer-token gate and the same streamed replies as the
foreground gateway, run as a custom-runtime Lambda rather than in a foreground
process.

```sh
spinloop gateway deploy --fleet ./fleet.yaml
```

The deploy stages the function ZIP — the gateway binary, the fleet file and
every Spinloop source the file names, baked under `/var/task/config/` —
deploys the gateway stack (`cloud-vm-llm-gateway`) through the same
version-matched-sources machinery as `spinloop cloud bootstrap`, and prints
the Function URL to name in the fleet file's gateway section. The URL is the
only address the fleet is served under, configured to stream its response
(`RESPONSE_STREAM`), so a streamed engine reply passes through as it is
produced.

The ZIP never carries a secret: the fleet file baked in names environment
variables, the caller token is set on the function at deploy time
(`--api-token` or `SPINLOOP_API_TOKEN`), and every node and engine token
resolves from the function's environment at invocation time. The gateway
refuses to serve without a token — the deploy refuses to deploy one — and the
same cold-start refusals as the foreground gateway apply: a missing fleet
file, a token variable set nowhere, or a node whose source the ZIP cannot
provide (an alias, which the alias registry is machine-local, cannot ride
in) all fail at cold start, naming the problem.

```sh
spinloop gateway destroy   # removes the gateway stack and nothing else
```

The gateway stack creates no instance, no EIP and no always-on machine — a
function invocation per request and a log group. The fleet file's `gateway`
section names the Function URL, and the fleet is then served by the cloud,
not by any machine. (The control plane gains one NAT gateway per AZ for the
gateway's private subnets.)

The gateway's function runs **VPC-attached to the control plane's own VPC, in
the private subnets routed through a NAT gateway** — the same network the
engines live in — with its own security group (outbound only). The
control plane's lifecycle Lambdas (start, stop, stats) run in the same
private subnets with their own outbound-only control-plane security group.
The engines' per-environment ingress cannot admit a Lambda by IP (a Lambda
has no address of its own), so the environment's security group admits the
gateway's and the control plane's security groups instead — an SG-to-SG
rule, alongside the deploying machine's CIDR. The stacks record the
security group ids in well-known SSM parameters (`/cloud-vm-llm/gateway/security-group-id`
and `/cloud-vm-llm/control-plane/security-group-id`), and the environment
deploy reconciles the ingress — whenever it supplies an allowed CIDR — to
admit all three sources on the engine port, and the control plane's group
alone on the daemon port, so the gateway and the control plane reach every
deployed cloud node regardless of the deploying machine's address. After a
gateway deploy, re-run the environment deploy to admit the gateway; a
destroyed gateway stops being admitted on the next such deploy. The
engines' ingress is never widened to `0.0.0.0/0`.

Two paths, both scoped: the gateway reaches the control-plane functions over
the internet through the NAT gateway, and reaches a deployed cloud node at
that node's VPC-private IP — the instance's private address, carried in the
start Lambda's status reply as `private_ip` — not at the public EIP. The
control plane gains a private subnet per AZ beside its public subnets, each
routed through a NAT gateway (one per AZ), so the engines keep their public
subnets and EIPs exactly as they are. The gateway adds no instance, no EIP
and no always-on machine of its own — the price of the gateway living inside
the VPC is the NAT gateways (one per AZ, ~$36/month each) the control plane
gains for it.

## Where next

- [`spinloop gateway`](../commands/gateway.md) — the full reference
- [`spinloop gateway`](../commands/gateway.md#hosting-it-on-aws-lambda) — the Lambda hosting path, and `show` for the deployed gateway's URL and diagnostics
- [Work a backlog](work-items.md) — one-shot agents against the gateway, at the fleet's declared pace
- [The `Spinloop` file](../spinloop-file.md#running-the-model-on-another-machine-you-own) — the `fleet` and `gateway` fields
