# Architecture

Maintainer-facing notes on how this deployment is put together. For *using* it, see
the [README](../README.md); for the pound-and-pence, [costs.md](costs.md).

## What it is

A **scale-to-zero, self-hosted OpenAI-compatible LLM endpoint** on AWS. A GPU
instance exists only while you are actually serving requests: a start Lambda
launches one on demand (or re-wakes one the sweep has stopped), and a stop
Lambda stops it after idle, then terminates it after a retention period.
Nothing runs (and almost nothing is billed) at rest.

Three ideas hold it together:

- **The instance is stateless.** No fixed EC2 instance; the weights live in S3
  and are synced onto the instance at boot. The start Lambda launches one from a
  baked AMI, or **re-wakes** a stopped one (its boot disk and synced weights
  survive a stop, so a re-wake skips the launch and the sync) — and the stop
  Lambda stops idle ones before terminating them past retention.
- **The runner is pluggable.** The inference server (currently vLLM; llama.cpp
  landing) is chosen per deployment, not hard-wired. A runner-neutral
  *deploy-config* says what to serve; the start Lambda builds the right command.
- **Deployment config is data, not a redeploy.** What to serve (runner, model,
  context, serve args) lives in an SSM parameter written by a deploy Lambda, so
  switching model or runner is a parameter write — no `cdk deploy`.

## The pieces

```mermaid
flowchart TB
  subgraph client["Your machine"]
    agent["coding agent<br/>(OpenAI client)"]
    spinloop["spinloop CLI"]
  end

  subgraph image["Image stack (cloud-vm-llm-image)"]
    pipeline["EC2 Image Builder<br/>pipeline (per runner)"]
    ami["slim AMI(s)<br/>tagged by role + runner"]
    pipeline -->|pnpm bake| ami
  end

  subgraph runtime["Runtime stack (cloud-vm-llm)"]
    start["StartFn"]
    stats["StatsFn"]
    stop["StopFn"]
    deploy["DeployFn"]
    dcfg[("SSM: deploy-config")]
    eip["Elastic IP"]
    s3[("S3: weights")]
    sg["Security group<br/>:port CIDR + gateway SG + control-plane SG;<br/>daemon port: control-plane SG"]
    sched["EventBridge<br/>rate(5 min)"]
  end

  inst["EC2 g6e (L40S)<br/>runner + weights"]

  subgraph gateway["Gateway stack (cloud-vm-llm-gateway)"]
    gfn["GatewayFn<br/>(the fleet gateway)"]
    gurl["Function URL<br/>RESPONSE_STREAM"]
    gfn --> gurl
  end

  spinloop -->|SigV4 start, status| start
  spinloop -->|SigV4 stop / pause| stop
  spinloop -->|SigV4 deploy| deploy
  deploy -->|write| dcfg
  start -->|read at wake| dcfg
  start -->|RunInstances<br/>+ associate| eip
   start -.->|launch newest AMI by tag| ami
   inst -->|sync at boot| s3
   eip --- inst
   agent -->|http + api key| inst
   sched --> stop
   stop -->|HTTP status scrape;<br/>stop, then terminate| inst
   start -->|StartInstances (re-wake)| inst
   start -->|HTTP health| inst
  gfn -->|invoke| start
  gfn -->|invoke| stats
  gfn -->|http + api key<br/>private IP| inst
  gurl -->|serve| agent
```

The lifecycle Lambdas live **inside the VPC**, in the private subnets routed
through the NAT gateway — a Lambda in a public subnet gets no internet access,
and these functions' whole job is AWS API calls plus a call to the daemon.
They reach the instance over **direct HTTP** to the on-instance **spinloop
daemon**'s control API (`0.0.0.0:4242`, bearer-token authenticated) at the
instance's VPC-private IP, which supervises the engine and collects its
metrics — the daemon binds every interface, so the environment's security
group admits the control plane's own security group on that port (plus the
engine port alongside the deploying CIDR and the gateway's SG), and nothing
beyond the vLLM port is exposed. A stable **Elastic IP** is re-associated on
each launch so the base URL never changes. The **gateway** is the other Lambda
that lives inside the VPC: it runs VPC-attached to the same private subnets,
so it can reach deployed cloud nodes at their VPC-private IP.

## The deploy-config control plane

The seam between "what infra exists" (CDK's job, provisioned once) and "what to
serve" (per deployment). `spinloop cloud deploy` reads a Spinloop file and POSTs a
DeployConfig to the deploy Lambda; the Lambda validates it and writes the
`/cloud-vm-llm/deploy-config` SSM parameter. The next wake reads it.

```mermaid
flowchart LR
  spinloopfile["Spinloop file<br/>(runner, MODEL, CONTEXT, preset)"]
  spinloop["spinloop cloud deploy"]
  deploy["DeployFn<br/>(validate)"]
  param[("deploy-config<br/>SSM param")]
  seed["seed instance<br/>(if weights missing)"]
  start["StartFn (next wake)"]

  spinloopfile --> spinloop -->|SigV4 POST| deploy
  deploy -->|PutParameter| param
  deploy -.->|RunInstances, returns seedId| seed --> s3[("S3 weights")]
  start -->|read| param
  start -->|render daemon deploy-config| unit["spinloop daemon"]
```

The DeployConfig contract (`lambda/shared/deploy-config.ts`):

```
{ runner: "vllm" | "llamacpp",   // required; no default
  modelId, quant, contextSize, servedModelName,
  serveArgs: string[] }          // runner-specific flags, pre-tokenised
```

`weightsPrefix` is **not** part of the wire contract — the Lambda derives it as
`models/<runner>/<modelId>[/<quant>]/` and stores it in the parameter, so callers
never encode the S3 layout (and a prefix sent in the body is ignored). If those
weights are not in the bucket, the Lambda launches a seed itself and replies
`{seeding: true, seedId}`; a wake before it finishes would sync an incomplete
prefix, so wait for it. The id is stable (derived from the weights), unlike the
instance it replaced, so it is what `spinloop cloud seed status` takes.

The environment's engine API key is the same shape: a property of the *request*,
not of what the environment serves. `spinloop cloud deploy --api-key-env VAR`
resolves the variable and sends the value beside the deploy body; the Lambda
stores it in the environment's Secrets Manager secret (the one the start Lambda
fetches into the daemon) and never writes it into the SSM parameter. A supplied
key is a rotation — `create` when the secret is absent, `PutSecretValue` (which
invalidates the old value) when it exists — and the reply carries only the
action (`apiKeyAction: "created" | "rotated"`), never the value. A deploy that
sends no key leaves the secret alone: first creation generates one, and an
existing value is never regenerated.

The environment's daemon token is the same pattern, minus the rotation: the
deploy Lambda creates `cloud-vm-llm/<env>/daemon-token` on first deploy
(generated once, never regenerated) and reports only the
action (`daemonTokenAction: "created" | "unchanged"`), never the value. The
boot fetches it and writes a root-only token file the daemon reads; the
control-plane Lambdas fetch it at call time. It is a separate secret from the
engine API key — the token gates the daemon's control API, the key gates the
engine's OpenAI-compatible API — and it is deleted on undeploy alongside the
key.

## Seeding

A seed is a supervised job, not a fire-and-forget script.

```mermaid
flowchart TB
  cli["spinloop cloud seed<br/>start | status | ls | stop"]
  seedfn["SeedFn (Function URL)"]
  deployfn["DeployFn<br/>(auto-seed on missing weights)"]
  inst["c7g.large, stock AL2023<br/>no bake"]
  hf[("Hugging Face")]
  s3[("S3 weights + _seed.json")]
  cw[("CloudWatch<br/>/cloud-vm-llm/seed")]
  sweep["StopFn seed pass<br/>rate(5 min)"]

  cli -->|SigV4| seedfn
  deployfn -->|shared module| inst
  seedfn -->|RunInstances, deterministic ClientToken| inst
  inst -->|ranged parts ──▶ S3 multipart| s3
  hf --> inst
  inst -->|EMF records| cw
  seedfn -->|status: records ⋈ EC2| cw
  sweep -->|reap stalled / over-age| inst
```

The pieces that matter:

- **Identity is derived, not supplied.** `seedIdFor(runner, modelId, quant)` is a
  slug of the same inputs that determine the weights prefix
  (`vllm--Qwen-Qwen3-32B`), so the same model always converges on the same seed
  and different models get their own.
- **Convergence is EC2's.** `RunInstances` deduplicates a repeated `ClientToken`
  within 24 hours, so two simultaneous starts collapse to one instance with no
  lock. The same window would also swallow a legitimate later retry, so the
  launch path checks the state of whatever instance comes back and escapes a
  dead one with a fresh generation.
- **Transfer is streaming with a floor.** 64 MiB ranged `GET`s feed an S3
  multipart upload, eight in flight; a failed part is retried alone. A part that
  exhausts its retries drops that one file to disk staging, so no model needs
  disk proportional to its size and streaming can never wedge.
- **Status is a join.** Records say what the seed managed to report; EC2 says
  whether it still exists. A gone instance whose last record was mid-transfer is
  `failed`, never "41% for ever".
- **Three termination layers**: the seeder's exit handling, `shutdown -h +60`
  armed as the boot script's first command, and the sweep's seed pass — which
  judges liveness from `DescribeLogStreams`'s `lastEventTimestamp`, *not* the
  daemon scrape used for inference instances (a seed runs no daemon).

At boot, `buildInferenceUserData()` renders it into the on-instance spinloop
daemon's own deploy config — the model as the synced local path, the bind
address and per-runner key delivery resolved into the serve args — and the
daemon builds the engine command from there (`vllm serve …` or
`llama-server …`). There is **no default runner**: an unset or invalid config
fails the wake loudly rather than guessing.

The parameter is **spinloop/manual-owned**. CDK creates it with a constant
`unconfigured` placeholder — deliberately *not* the cfg-derived config — so a
later `cdk deploy` can never clobber what `spinloop cloud deploy` (or a manual
edit) put there. `pnpm run deploy`'s seed step (`scripts/seed-deploy-config.mjs`)
writes a cfg-derived initial config over the placeholder *only* while it is still
unconfigured, and only when CDK knows the full serve config (vLLM); llama.cpp's
serve args come from a Spinloop, so its config is left for `spinloop cloud deploy`
to set.

## Wake lifecycle

`spinloop cloud start` (or any POST to the start Function URL) blocks until the
server is answering, so the caller gets one "ready" with the base URL + key.

```mermaid
sequenceDiagram
  participant O as spinloop cloud start
  participant S as StartFn
  participant P as deploy-config (SSM)
  participant E as EC2
  participant I as instance
  O->>S: POST (SigV4)
  S->>P: read deploy-config
  alt unconfigured
    S-->>O: 503 "run spinloop cloud deploy"
  end
  S->>E: RunInstances (try each g6e AZ until capacity)
  S->>E: associate Elastic IP
  loop until healthy or deadline
    S->>I: HTTP GET /health (private IP)
  end
  Note over I: boot → swap → S3 sync weights → serve
  S-->>O: 200 ready {base_url, api_key}
```

Boot user-data (built by the start Lambda from the deploy-config): log
`nvidia-smi`, add a swapfile, `aws s3 sync` the weights, fetch the API key and
the daemon token, then write the daemon's deploy config, start `spinloop daemon`
(bound to `0.0.0.0:4242`, authenticated by the token file), and request the
engine's first start over its control API. The health check hits `/health` on
the engine port — portable across runners.

## Idle / stop

Engine activity is judged **on the instance**, not here. The daemon samples its
engine's counters every 15 seconds and reports `idleSeconds` on `/v1/engines/{instanceId}`;
the Lambda reads that number and applies the policy only it knows — retention,
the hard cap, the grace period.

The shutdown is **tiered**: an idle running instance is *stopped* (its boot
disk and the weights synced onto it survive, so a start re-wakes it in seconds
rather than re-launching from the AMI), and a stopped instance is *terminated*
once it has slept longer than `stopRetentionMinutes` — no volume is billed
forever. The stop Lambda marks its own stops with a `Stopped-At` instance tag
(EC2 has no stop time to read), and the start Lambda records a `Started-At`
tag on each re-wake so the max-runtime cap and grace period measure the current
session, not first boot.

```mermaid
flowchart TB
  tick["EventBridge tick<br/>(every 5 min)"] --> state{"instance<br/>state?"}
  state -->|stopped| sret{"stopped longer than<br/>stopRetentionMinutes?"}
  sret -->|yes| term["TerminateInstances"]
  sret -->|no| wait4["wait"]
  state -->|running| retain{"Retain-Until<br/>in the future?"}
  retain -->|yes| wait1["wait"]
  retain -->|no| cap{"past max runtime?"}
  cap -->|yes| stopit["StopInstances<br/>+ Stopped-At tag"]
  cap -->|no| grace{"within grace<br/>of session start?"}
  grace -->|yes| wait2["wait"]
  grace -->|no| scrape["HTTP: scrape /v1/engines/{instanceId}"]
  scrape --> idle{"daemon idleSeconds<br/>> threshold?"}
  idle -->|yes| stopit
  idle -->|no| wait3["wait"]
```

That split is what fixed the sampling blip: one scrape every five minutes could
land in a lull between requests and read a busy endpoint as idle, whereas the
daemon has taken ~60 readings in that window. It also means the control plane
keeps no activity history — there is no `idle-state` parameter and no wake
timestamp, because the daemon counts an engine start as activity itself.

A daemon that cannot be reached, or that answers without a last-active time,
counts as "no activity", so a wedged box is still stopped at the threshold
rather than burning GPU-hours. There is deliberately **no fallback** to reading
counters: an instance whose daemon predates this behaviour (booted before it
shipped and never re-woken) reports no last-active time and is treated as
idle. Boot installs the daemon — the deploy config's pin, or the latest
release — so a fresh boot always reports it. A stopped instance with no
`Stopped-At` tag
(stopped outside the control plane, or a crash between the stop and its tag) is
self-healed: the next sweep records the stop time and gives it the full
retention. A `Retain-Until` instance tag (UTC ISO-8601) overrides both the idle
timer and the max-runtime cap (and, on a stopped instance, its termination);
`spinloop cloud pause` stops an instance on purpose, and a manual
`spinloop cloud stop` still terminates it immediately.

## Gateway stack

`cloud-vm-llm-gateway` hosts the spinloop **fleet gateway** on AWS Lambda: the
same `internal/gateway` handler the foreground `spinloop gateway` serves,
compiled into a custom-runtime binary and run as a `provided.al2` Lambda behind
a Lambda Function URL. It holds one function and nothing else — no instances,
no environments, no EIP:

- **Function URL, `authType: NONE`, `RESPONSE_STREAM`.** The gateway's own
  bearer token is the only caller gate; the URL's own auth is off, exactly as
  the foreground gateway serves on a public address. `RESPONSE_STREAM` is
  required — a buffered response would break the gateway's streamed-reply
  contract.
- **The fleet file is baked into the ZIP**, beside the Spinloop sources it
  names (`/var/task/config/fleet.yaml`), resolved the way the foreground gateway
  resolves it — `Dir` is `/var/task/config`, so the adjacent-`.env` lookup and
  node Spinloop resolution work unchanged. A node whose source is an alias (the
  alias registry is machine-local) cannot resolve in the function and fails the
  startup the way the foreground gateway reports it.
- **The caller token is a function env var** (`SPINLOOP_GATEWAY_API_TOKEN`), set at
  deploy time — never in the ZIP, never in outputs. Node and engine tokens
  resolve from the function's environment at invocation time, never from the
  ZIP.
- **The role is scoped to the two control-plane calls the gateway makes**:
  `lambda:InvokeFunctionUrl` + `lambda:InvokeFunction` on the start and stats
  functions (the start function for a wake, the stats function for status and
  metrics). The control plane's endpoints are stated outright in the
  function's environment — `SPINLOOP_CLOUD_START_URL`, `SPINLOOP_CLOUD_STOP_URL`
  and `SPINLOOP_CLOUD_STATS_URL` — which is a complete set of endpoint
  variables, a plane in its own right, so no CloudFormation read happens at
  runtime and the role carries no CloudFormation permission.
- **The function is VPC-attached to the control plane's own VPC, in the
  private subnets routed through a NAT gateway** (one per AZ, beside the
  engines' public subnets) — with the gateway's own security group (outbound
  only, no ingress). The lifecycle Lambdas run in the same private subnets,
  with their own control-plane security group. A Lambda has no address of its own, so the engines'
  per-environment ingress cannot admit it by IP, so the environment's security
  group admits the gateway's security group and the control plane's instead —
  an SG-to-SG rule, alongside the deploying machine's CIDR. The stacks record
  the security group ids in the SSM parameters
  `/cloud-vm-llm/gateway/security-group-id` and
  `/cloud-vm-llm/control-plane/security-group-id` (each destroyed with its
  stack); the deploy Lambda reconciles the environment's ingress — whenever
  the deploy supplies an allowed CIDR — to admit all three sources on the
  engine port, and to admit the control plane's group alone on the daemon
  port, so the gateway and the control plane reach every deployed cloud node
  regardless of the deploying machine's address. The engines'
  ingress is never widened to `0.0.0.0/0`. The gateway reaches the
  control-plane functions over the internet through the NAT gateway and a
  deployed cloud node at that node's VPC-private IP — the instance's private
  address, carried in the start Lambda's status reply as `private_ip` — not
  at the public EIP. The control plane's lifecycle Lambdas reach the same
  nodes at the same private IP, over the same SG-to-SG admission.

`spinloop gateway deploy --fleet <path>` stages the ZIP and drives the
deploy through the same version-matched-sources machinery as bootstrap;
`spinloop gateway destroy` removes the stack. The Function URL is the
address the fleet file's gateway section names.

## Image stack

`cloud-vm-llm-image` defines an **Image Builder pipeline**, not an image — so
`cdk deploy` is instant and a bad bake can never fail the stack. `pnpm bake`
triggers a build out-of-band; each successful bake tags its AMI (role, and — as
the second runner lands — runner), and the start Lambda launches the **newest
AMI matching the tags**. A slim AMI carries only the driver + the runner
(vLLM as a `uv` venv; llama.cpp as a prebuilt CUDA `llama-server`) — no
Docker, and no spinloop: each instance's boot installs the daemon (the deploy
config's pin, or the latest release), so the AMI never carries a release of it.

## Key files

| Concern | File |
|---|---|
| Config + validation | `lib/config.ts` |
| Runtime stack (lambdas, EIP, S3, params) | `lib/llm-stack.ts` |
| Gateway stack (Lambda + Function URL) | `lib/gateway-stack.ts` |
| Image Builder pipeline | `lib/image-stack.ts` |
| Deploy-config contract | `lambda/shared/deploy-config.ts` |
| Runner registry (one spec per runner: boot, file selection) | `lambda/runners/` |
| The on-instance daemon's API (direct HTTP client, status + metrics types) | `lambda/shared/daemon.ts` |
| Wake / launch / user-data (`buildInferenceUserData`) | `lambda/start/index.ts` |
| Idle / manual stop | `lambda/stop/index.ts`, `lambda/shared/idle.ts` |
| Set the deploy-config | `lambda/deploy/index.ts` |
| Shared AWS helpers (SSM for the boot-failure marker only) | `lambda/shared/aws.ts` |
| Seed control surface (start/status/list/stop) | `lambda/seed/index.ts` |
| Seed contract shared with the seeder (job, records, manifest) | `lambda/shared/seed/contract.ts` |
| Seed identity + idempotency token | `lambda/shared/seed/identity.ts` |
| Seed launch + boot script | `lambda/shared/seed/launch.ts` |
| Seed state (records ⋈ instance) | `lambda/shared/seed/status.ts` |
| Seed reaping decision (layer three) | `lambda/shared/seed/reap.ts` |
| The seeder itself (runs on the instance) | `seeder/src/` |
| Whether weights are already seeded (deploy's pre-check) | `lambda/shared/seed.ts` |
| Seed the initial deploy-config (once, over the placeholder) | `scripts/seed-deploy-config.mjs` |
