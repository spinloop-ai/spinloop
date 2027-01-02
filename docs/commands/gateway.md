# spinloop gateway

Serve a [fleet](fleet.md) under one OpenAI-compatible endpoint. The gateway is
the fleet client wearing a server: it holds a `fleet.yaml`, answers
`/v1/models` and completion requests by choosing a node with the fleet's own
selector, and wakes a node when nothing is serving what a request asks for — so
a machine running agents needs nothing but a URL and one token.

```sh
spinloop gateway               # serves ./fleet.yaml on :4000
spinloop gateway --fleet ./fleet.yaml
spinloop gateway --listen 0.0.0.0:4000
spinloop gateway --api-token-file /run/secrets/gateway
```

It runs in the foreground, the way [`spinloop serve`](serve.md) does: it holds
the fleet file it serves, and a signal shuts it down cleanly. On startup it
resolves the fleet file and its own token, and checks the token references the
file names — a `tokenEnv`, `engineTokenEnv` or `apiKeyEnv` variable that is
named but set nowhere fails here, naming the node, rather than surfacing later
as a per-request authentication failure. A `kind: cloud` node needs no key
reference: its key is read from the control plane. It prints the address to name in the fleet file's `gateway` section:

```
Gateway for fleet.yaml is listening on [::]:4000
Name http://<this-machine>:4000 in the fleet file's gateway section
```

The host it can know is the one it was told to bind; for a wildcard bind the
machine's own name is only the operator's to know, so the printed address says
`<this-machine>` and you fill in whatever this machine is called from the other
side.

## Hosting it on AWS Lambda

The same gateway can be hosted on AWS Lambda instead of on a machine.
`spinloop gateway deploy` stages the function ZIP (the gateway binary, the
fleet file and every Spinloop source the file names, baked under
`/var/task/config/`), deploys the gateway stack (`cloud-vm-llm-gateway`)
through the same version-matched-sources machinery as `cloud bootstrap`, and
prints the Function URL to name in the fleet file's `gateway` section. The
fleet file comes from `--fleet`/`-f`, then `SPINLOOP_FLEET`, then `./fleet.yaml`
in the working directory:

```sh
spinloop gateway deploy   # uses ./fleet.yaml when no fleet is named
```

The deploy requires a caller token. Sources, in order, are `--api-token
<value>`, exported `SPINLOOP_GATEWAY_API_TOKEN`, exported `OPENAI_API_KEY`, then
`SPINLOOP_GATEWAY_API_TOKEN` and `OPENAI_API_KEY` from the working directory's
`.env`. Explicit flags and exported variables take precedence over `.env`.
The token becomes the function's `SPINLOOP_GATEWAY_API_TOKEN` at deploy time; a
token from the environment or `.env` is never written to the ZIP, command line,
stack outputs or plan. No token refuses the deploy, before anything is built.
Only those two caller-token variables are read from `.env`; the fleet file
baked in names environment variables, and every node and engine token resolves
from the function's environment at invocation time; a node whose source the ZIP
cannot provide — an alias, which the machine-local registry cannot carry — fails
the deploy naming the node and the fix.

The deploy sets `SPINLOOP_GATEWAY_API_TOKEN`, `SPINLOOP_CLOUD_START_URL`,
`SPINLOOP_CLOUD_STOP_URL`, `SPINLOOP_CLOUD_STATS_URL` and
`SPINLOOP_CLOUD_ENV_URL` on the function — the control plane's endpoints,
stated outright rather than read from a CloudFormation stack at runtime. A
`kind: cloud` node's engine key is read from the plane's env endpoint, so a
fleet of cloud nodes needs no key on the function at all; drop `apiKeyEnv`
from the fleet file unless you want a fallback. If the fleet file does name
token variables (a node's `tokenEnv`, `engineTokenEnv`, or the file's
fleet-wide `apiKeyEnv`), those variables must be set on the function itself —
or the gateway fails at cold start naming the variable, the same as any
hosting.

A control plane deployed before the gateway read keys from it has no
`EnvFnArn` output, and the deploy refuses naming it: run `spinloop cloud
bootstrap` to update the plane, then deploy the gateway again.

The function's name is the stack's `GatewayFn` (find it with
`aws lambda list-functions --query "Functions[?starts_with(FunctionName,
'cloud-vm-llm-gateway')].FunctionName" --output text`). Setting an
environment variable with `aws lambda update-function-configuration`
**replaces the whole `Variables` map** — including the variables the deploy
set — so the new variables are added to, never instead of, them:

```sh
aws lambda update-function-configuration --function-name <the gateway function> \
  --environment "Variables={SPINLOOP_LAMBDA=1,SPINLOOP_GATEWAY_API_TOKEN=<the caller token>,SPINLOOP_CLOUD_START_URL=<the start URL>,SPINLOOP_CLOUD_STOP_URL=<the stop URL>,SPINLOOP_CLOUD_STATS_URL=<the stats URL>,SPINLOOP_CLOUD_ENV_URL=<the env URL>,<a variable the fleet file names>=<its value>}"
```

The caller token in that command is the one the deploy set; it is visible in
your shell history and in the function's configuration, the same exposure
as any function env var.

The stack creates one custom-runtime Lambda (ARM_64, 900 s, bounded-retention
log group) behind a Lambda Function URL configured for `RESPONSE_STREAM` — the
same streamed replies as the foreground gateway — with the URL's own auth off:
the gateway's own bearer token is the only caller gate. The function's role is
scoped to what the gateway needs: invoking the start, stats and env
control-plane functions (the env function reads each node's key from its
secret, so the gateway's role needs no Secrets Manager permission). The control plane's endpoints are stated outright in the function's
environment, so the role carries no CloudFormation permission. No instance,
no EIP, no always-on machine of its own — the control plane's one fixed cost
for the gateway is the NAT gateway per AZ.

### Reaching cloud nodes

The gateway's function runs **VPC-attached to the control plane's own VPC, in
the private subnets routed through a NAT gateway** (one per AZ, beside the
engines' public subnets), with its own security group (outbound only, no
ingress). The control plane's lifecycle Lambdas (start, stop, stats) run in
the same private subnets with their own outbound-only control-plane security
group. A Lambda has no address of its own, so the engines' per-environment
ingress cannot admit it by IP — instead the environment's security group
admits the gateway's and the control plane's security groups alongside the
deploying machine's CIDR, on the engine port — the control plane's group
alone on the daemon's port: SG-to-SG rules. The stacks record the security
group ids in well-known SSM parameters (`/cloud-vm-llm/gateway/security-group-id`
and `/cloud-vm-llm/control-plane/security-group-id`, each destroyed with its
stack), and the environment deploy — the durable owner of the ingress
reconciliation — reads both parameters and admits both groups alongside the
deploying machine's CIDR. That is how the gateway reaches every deployed
cloud node **regardless of whether the node has an SG entry for the deploying
machine**: the rule is the gateway's security group, not an address.

Two paths, both scoped: the gateway reaches the control-plane functions
(start, stop, stats) over the internet through the NAT gateway, and reaches a
deployed cloud node at that node's **VPC-private IP** — the instance's
private address, carried in the start Lambda's status reply as `private_ip` —
not at the public EIP. The control plane gains a private subnet per AZ beside
its public subnets (each routed through a NAT gateway, one per AZ), so the
engines keep their public subnets and EIPs exactly as they are and the
gateway adds no instance, no EIP and no always-on machine of its own — the
price of the gateway living inside the VPC is the NAT gateways (one per AZ)
the control plane gains for it.

Every environment deploy brings the ingress up to date — so after a gateway
deploy, re-run the environment deploy (`spinloop cloud deploy --node <env>
--overwrite`) to admit the gateway, and a destroyed gateway stops being
admitted on the next deploy. The
engines' ingress is never widened to `0.0.0.0/0`; the per-environment scoped
ingress is preserved.

### Credentials

`deploy`, `status` and `destroy` sign with the administrator's ambient
credentials — environment credentials, an explicit profile or an SSO session —
and never the stored control-plane credential (`spinloop cloud auth`), the
same rule `bootstrap` and `bake` follow: the gateway stack is provisioned and
removed, and a day-to-day key must not stand in for the administrator's. A
stored credential will not work for any of the three — the stored policy
grants neither the gateway stack's reads nor the deploy's permissions.

### Status of the gateway

```sh
spinloop gateway status
```

prints the gateway's address, the version the gateway itself reports and
the configured node names — the address the fleet is served under, the
build-time version the gateway answers with on its `/health`, and the fleet
the gateway fronts, probed from its `/v1/fleet`. With a deployed gateway
stack, the stack's state and the region are printed alongside the address —
whether the deploy is healthy:

```
gateway:     https://abc123.lambda-url.us-east-1.on.aws/
stack:       cloud-vm-llm-gateway (CREATE_COMPLETE)
region:      us-east-1
version:     1.56.0
nodes:       alpha-node, beta-node
```

`--verbose` adds the diagnostics: the function's name, runtime, memory,
timeout and log group, and the VPC it runs in with its subnets and security
groups:

```sh
spinloop gateway status --verbose
```

The version and nodes lines are printed in both verbose and non-verbose
output, and both are probed rather than read from the stack — a stack output
can only describe what the deploy believed, not what the function is running.
The probes are made with the caller token. On the deployed-stack path the
sources are, in order: `--api-token`; exported `SPINLOOP_GATEWAY_API_TOKEN`;
the fleet file gateway section's exported `tokenEnv`; exported
`OPENAI_API_KEY`; then `SPINLOOP_GATEWAY_API_TOKEN`, that `tokenEnv`, and
`OPENAI_API_KEY` from the `.env` beside the fleet file. A missing token omits
both lines and notes the reason on stderr, leaving the deploy facts intact.
An unreachable or erroring `/v1/fleet` probe fails the command naming the
gateway — the node list is a property of a reachable gateway, never an empty
list that reads as a nodeless fleet.

When no gateway stack is deployed, the fleet file's gateway section is read
instead — the address it names, and the version and node names that gateway
reports, with no AWS at all:

```
gateway:     http://gateway.internal:4000
version:     1.56.0
nodes:       alpha-node, beta-node
```

The fleet-file path is best-effort like the version line: an unanswering
gateway omits the lines with the reason noted on stderr, and the address is
always printed.

The fleet file is `--fleet` or `SPINLOOP_FLEET`, default `./fleet.yaml`. On
the deployed-stack path it is read only when the flag and exported variables
do not supply a token; on the fleet-file path it is always read. The section's
token is resolved from the `tokenEnv` it names, the way the dashboard resolves
it. On the fleet-file path, a fleet file with no gateway section fails naming
the file and the section to add; a missing file fails naming the expected
path.

`spinloop gateway destroy` removes the gateway stack and nothing else:

```sh
spinloop gateway destroy   # removes the gateway stack and nothing else
```

The deploy, status and destroy all take `--region`; the deploy and destroy take
`--ref`, `--dir`, `--package-manager`, `--dry-run` and `--yes`; the deploy
also takes `--fleet` and `--api-token`; `status` takes `--fleet`,
`--api-token` and `--verbose`. The destroy removes exactly the gateway stack — no
environment, instance, control-plane function or other stack — and is a
no-op when the stack is not deployed. The `logs` signpost takes `--fleet`
alone, to name the fleet file in the command it points at — `SPINLOOP_FLEET`
counts where the flag is absent.

## Reading the gateway's logs

The gateway's own logs are read with
[`spinloop logs --node gateway`](logs.md) — the deployed gateway function's
log group, the same log the [dashboard](dashboard.md)'s gateway card streams:

```sh
spinloop logs --node gateway --fleet ./fleet.yaml
spinloop logs --node gateway -f        # follow it
```

`spinloop gateway logs` is a signpost: it reads nothing and fails naming that
command, with the fleet file in play, so the pointer can be run verbatim. A
foreground gateway logs to its own terminal and has no log to stream — only a
cloud-deployed one has a log group to read.

Every completion the gateway answers leaves exactly one line, routed or
refused, written when the exchange ends — never any part of the request
body, only its length. A routed request:

```
level=INFO msg=routed model=qwen2.5-coder node=mac-mini woken=false bytes=69 resp_bytes=105 stream=false status=200 ttfb=1.75ms duration=1.79ms
```

| Field | What it says |
| --- | --- |
| `model` | The model the request asked for, as the caller named it. |
| `node` | The node that served it. |
| `woken` | Whether this request started the node's engine. |
| `bytes` | The request body's length — how big the conversation had grown. |
| `resp_bytes` | The reply's length, counted as it flowed out; a streamed reply is counted chunk by chunk, never read. |
| `stream` | Whether the caller asked for a streamed reply. |
| `status` | The HTTP status the caller received: the engine's own, or the gateway's 502 when the engine failed to answer. |
| `ttfb` | Time to the caller's first byte — for a streamed reply, the model's thinking time. |
| `duration` | How long the gateway held the request, including any wait behind a starting engine or a wake. |

A request whose engine could not be reached at all is that same line at
`level=ERROR`, carrying the failure as `error=`; an engine's own 4xx or 5xx
is served through as an ordinary line with its status. While a cold request
waits, the `waiting for a starting engine` and wake-progress lines mark its
arrival, and the wake itself is accounted when it lands — who came up, for
what, and how long it took — before the request's own line follows.

A request the gateway refuses never passes silently: one line at
`level=WARN` names the status and the reason, and describes the request as
far as the refusal reached it.

```
level=WARN msg=refused status=413 duration=266µs error="the request body is larger than the gateway's limit of 64 bytes: raise it with --max-request-bytes"
level=WARN msg=refused bytes=15 status=400 duration=267µs error="the request names no model: completion requests need a `model` field"
level=WARN msg=refused model=org/wanted bytes=22 status=503 duration=957µs error="no node in fleet.yaml could serve org/wanted: …"
```

A 413 read only as far as the limit, so it names no `bytes` — the limit
itself is the number that matters and it sits in the reason.

### The gateway's own lines

Beyond its requests the gateway speaks for itself three more times. When it
begins serving it names the configuration it is running — the answer to
"which fleet file and which flags was this process?" when all you have is
its log, and on a cloud-deployed gateway the one line each cold start
leaves:

```
level=INFO msg=starting fleet=fleet.yaml listen=127.0.0.1:4100 auth=none wake=true max-request-bytes=67108864 nodes=1 version=0.9.3
```

When a request brings a node's engine up, the wake is accounted on its own
line — apart from the caller's own wait, which the routed line's `duration`
already carries:

```
level=INFO msg=woke node=mac-mini model=qwen2.5-coder waited=2.001721458s
```

And between consecutive readings of the fleet, a node that changes standing
— engine down, back up serving something else, or dark altogether — is
marked once, naming both standings. This timestamps the events you would
otherwise reconstruct by diffing request lines, and only the changes the
gateway actually watched: the first reading of a fleet marks nothing, and a
stable fleet says nothing at all:

```
level=INFO msg=topology node=mac-mini was=running:qwen2.5-coder now=idle
level=INFO msg=topology node=mac-mini was=running:qwen2.5-coder now=unreachable
```

## Pointing an agent at it

A [`gateway` section](../fleet-file.md#gateway) in the fleet file names the address and
the variable holding the token. A launch routed through that file — `spinloop
harness open -f` or `spinloop code -f` — is pointed at the gateway rather than
a node: the section's address is the agent's base URL (with the OpenAI-
compatible `/v1` prefix added when it carries no path), and the agent
authenticates with the gateway's token, resolved the way a key is resolved
elsewhere: an `ENV` instruction, then the process environment, then the `.env`
beside the Spinloop. `OPENAI_API_KEY` stands in where the section names no
variable. An agent pointed at the gateway holds exactly that one credential;
the node tokens and engine keys live with the gateway, which presents them to
the nodes and the engines:

```yaml
# fleet.yaml
gateway:
  url: http://gateway.internal:4000
  tokenEnv: GATEWAY_TOKEN
```

```sh
spinloop code -O=./Spinloop --fleet ./fleet.yaml
```

A Spinloop beside that file then needs only the model, and the address travels
with the file when the gateway moves. See
[The `Spinloop` file](../spinloop-file.md#running-the-model-on-another-machine-you-own).

A gateway resolves the model per request, so a launch through one needs no
Spinloop at all when the fleet file names one: with none given and none
beside the file, it configures opencode or Pi with a generic OpenAI-compatible
provider at the gateway's address, its models populated from the gateway's own
`GET /v1/models`, and no default model — labelled and keyed by the section's
`name` (or its address when none is given), so it reads distinctly in a model
picker and a second gateway does not overwrite this one. Each model the
gateway reports a size for is configured with that size as its context window
and a derived output limit — the same derivation a Spinloop applies — so the
harness shows the window the engine actually serves, not the harness's own
default. A model the gateway reports no size for is listed unlimited. See
[Launching the harness](fleet.md#launching-the-harness).

## What it answers

| Path | Meaning |
| ---- | ------- |
| `GET /health` | That the gateway is up, and the gateway's build-time version. It touches no node on purpose — it is how you tell the gateway down from the fleet down, and how `spinloop gateway status` reads the version without SSH access. |
| `GET /v1/models` | The OpenAI list of what a request can reach: what the running nodes report (the served name when a node reports one, else the model id), and, for a stopped node [waking can reach](#waking-a-node), the model it would start with — its own Spinloop source for a `kind: daemon` node, its own stats reply for a `kind: cloud` one. Each item carries the context size the gateway knows for that model — the running node's own report, or the size the config a stopped node would start with declares — where it knows one; an extra field, which OpenAI-compatible clients ignore. Duplicates once. Nothing reachable is an empty list, not an error. |
| `POST /v1/chat/completions` | Routed to the node serving the request's `model`, the way a launch routes. |
| `POST /v1/completions` | The same, for the completions endpoint. |
| `GET /v1/fleet` | The fleet's [topology](#the-fleets-topology) — what the fleet dashboard and `gateway status` read. |

A request naming no `model` is refused saying so, and a path the gateway does
not serve is refused with a `404` naming the ones it does.

The list is what a request can reach, so it is bounded by what the gateway can
start: a running node contributes only what it reports — a running engine is
never displaced to make room. A deployed-but-stopped `kind: cloud`
node contributes the model id its own stats reply reports — read
directly from its stored deploy config, the way `spinloop metrics --node <name>`
already reads it, since its status reply carries no such facts while
stopped — since the gateway can wake it the same way it wakes a
`kind: daemon` node; one with nothing deployed contributes nothing, and
neither does any node whose own `wake` (or the file's, when it names none)
is off. Each node's source is read at most once in a short window, so a
poll of the models list is cheap.

### Routing a request

A completion request is answered by the fleet's own selection: a node already
running the model wins, ranked by the fleet file's `prefer` with fleet-file
order breaking ties. A node whose engine is bound to loopback without an
[`engine` override](../fleet-file.md#where-a-nodes-engine-answers) is never selected,
and when it is the only match the failure says so rather than holding the
request until the wake timeout.

The request's body goes out unmodified and streamed replies are flushed as
they are produced, so a `stream: true` request streams through. The caller's
authorisation never travels past the gateway: a `kind: daemon` node's engine
is reached with the key its fleet entry names (`engineTokenEnv`), and an
ungated engine with none. A `kind: cloud` node's engine is reached with the key
the control plane holds for that node, read on first use and kept in memory
(never on disk); `engineTokenEnv`, else the fleet-wide `apiKeyEnv`, is used only
when the plane cannot be read. If a cloud node's engine answers `401` to a key
read from the plane — the node was redeployed with a new key since — the
gateway reads the key again and, if it has changed, sends the same request once
more to the same node. Otherwise the reply the engine gives is the reply the
caller gets: the gateway never retries another node, and an upstream failure
reaches the caller as an error naming the node.

### The fleet's topology

`GET /v1/fleet` answers with the fleet as it is now: the same cached fan-out
the model listing reads, joined with the file's claims about each node and its
fleet-level settings. Each node's entry carries its name, kind,
[tags](../fleet-file.md#tags), state, what it serves (the served name where a running
engine reports one, else the model id), whether it has answered its own health
check, when it last did work — and, for a node that is not running, the model
a request would start it with, where the node describes one and
[waking is allowed](../fleet-file.md#waking) for it. The file's `wake` and
`prefer` settings ride along, each absent where the file declares none. A node
that does not answer is reported in its place — the way the fleet's own views
report it — rather than failing the whole reply.

It is behind the [gateway's token](#the-gateways-token) like everything else it
serves, and it is the fleet dashboard's and `gateway status`'s view of the fleet.
The [`spinloop factory`](factory.md) reads none of it: the run knows
no node, and works its items against the gateway by the model they name.

### Waking a node

When no running node serves the model and [waking is allowed](../fleet-file.md#waking)
for at least one candidate, the gateway starts one and holds the request until
its engine answers. What a node is started with, and how it is picked, depends
on its kind — only nodes describing the requested model are candidates, and
one whose stored config already matches is tried first:

- A **`kind: daemon`** node is started with the config its own Spinloop
  source resolves to.
- A **deployed-but-stopped `kind: cloud`** node is booted as it is: its own
  stored deploy config — set by `spinloop cloud deploy`, not by this wake —
  decides what it serves, and the gateway pushes nothing new. An
  **undeployed** cloud node is never a candidate: it has nothing to serve
  yet, and choosing what to deploy is `spinloop cloud deploy`'s call, not a
  request's.

The wait is bounded by `--wake-timeout` (default 5m); a timeout fails the
request saying so and leaves the engine running, so a slow load — or, for a
cloud node, a slow boot — is not thrown away. Concurrent requests for the
same model wake at most one engine: the gateway coalesces two requests
racing to wake the same node into a single start, so a request that arrives
mid-wake joins the one already under way rather than starting a second
engine of its own — a daemon node's control API would refuse the second
start anyway, but a cloud node's control plane does not, so this is
what keeps a burst of requests from booting (and billing for) more than one
instance.

A request nothing is serving fails without starting anything, naming the node
and the `spinloop fleet start <node>` command that would start it, when no
candidate node may be woken — its own `wake`, or the file's when it names
none, is off — or when no node describes the model at all.

The gateway needs the same environment a machine running
`spinloop fleet start` would: the tokens the fleet file names, set in its
process environment or in a `.env` beside the fleet file.

### Request size

A completion request body is read in full or refused. The limit is 64 MiB by
default, set with `--max-request-bytes`. A larger body is answered `413`, naming
the limit and the flag, and nothing is sent to an engine. A long-context model
fed whole conversations may need the limit raised.

## The gateway's token

Callers present the gateway's token as a bearer token on every request — a
wrong or missing one is a `401`. The token comes from an explicit file or
flag, then `SPINLOOP_GATEWAY_API_TOKEN`, then the `OPENAI_API_KEY` fallback.
The environment is read before the `.env` beside the fleet file, and giving
both `--api-token-file` and `--api-token` is an error rather than a silent
precedence:

| Source | Notes |
| ------ | ----- |
| `--api-token-file <path>` | The file's contents, trimmed. |
| `SPINLOOP_GATEWAY_API_TOKEN` | The gateway-specific environment variable. |
| `OPENAI_API_KEY` | Fallback when `SPINLOOP_GATEWAY_API_TOKEN` is not set. |
| `--api-token <value>` | The token itself — readable by every local user through `ps`, like the daemon's. |

A non-loopback listen with no token refuses to start, naming the ways to supply
one; a loopback listen (`--loopback`, or `--listen 127.0.0.1:4000`) needs none.
The default, `:4000`, binds every interface — the shape a gateway on a shared
machine wants, and the reason the token is not optional there.

## Flags

| Flag | Meaning |
| ---- | ------- |
| `-f`, `--fleet` | The fleet file to use: `--fleet`/`-f`, then `SPINLOOP_FLEET`, then `./fleet.yaml` |
| `--listen` | The address to listen on (default `:4000`) |
| `-l`, `--loopback` | Bind to loopback on the default port (`127.0.0.1:4000`); needs no token |
| `--api-token-file` | Read the gateway's bearer token from this file |
| `--api-token` | The gateway's bearer token |
| `--wake-timeout` | How long to wait for a woken engine to answer (default 5m) |
| `--max-request-bytes` | The largest completion request body to accept, in bytes (default 67108864, 64 MiB); a larger one is answered `413` |

## See also

- [`spinloop factory`](factory.md#hosted-factory-and-custom-runtime-lifecycle-on-aws) —
  deploy the custom AgentCore runtime carrying this gateway as its model endpoint
- [`spinloop fleet`](fleet.md) — the file the gateway serves, and the nodes it
  drives
- [`spinloop logs`](logs.md) — what the gateway, and every engine, has said
- [`spinloop daemon`](serve.md#the-control-api-and-spinloop-daemon) — what
  each node runs
 - [`examples/gateway-docker/`](https://github.com/spinloop-ai/spinloop/tree/main/examples/gateway-docker)
   — a gateway and its fleet in containers, with the test suite that asserts
   all of this
